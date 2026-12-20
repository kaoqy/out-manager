package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"egressmgr/internal/core"
)

const agentVersion = "0.1.1"

type mappingInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	Username  string `json:"username"`
	Password  string `json:"password"`
	NodeCount int    `json:"node_count"`
	Default   bool   `json:"default"`
}

type config struct {
	Server  string      `json:"server"`
	Token   string      `json:"token"`
	Mapping mappingInfo `json:"mapping"`
}

func main() {
	defaultMode := os.Getenv("EGRESS_MODE")
	if defaultMode == "" {
		defaultMode = "transparent"
	}
	defaultSelect := os.Getenv("EGRESS_MAPPING_ID")
	defaultMappingHost := os.Getenv("EGRESS_MAPPING_HOST")

	serverFlag := flag.String("server", "", "Manager URL, e.g. https://control.example.com")
	tokenFlag := flag.String("token", "", "Enrollment bearer token")
	configPath := flag.String("config", "/etc/egress-agent/config.json", "Config file path")
	modeFlag := flag.String("mode", defaultMode, "Client mode: transparent or proxy")
	listenFlag := flag.String("listen", "127.0.0.1:18080", "Loopback address for explicit proxy mode")
	configureOnly := flag.Bool("configure-only", false, "Fetch mappings, select one, save config and exit")
	selectFlag := flag.String("select", defaultSelect, "Mapping ID to select without a menu")
	mappingHostFlag := flag.String("mapping-host", defaultMappingHost, "Override mapping host returned by the manager")
	cleanupFlag := flag.Bool("cleanup", false, "Remove only the egress_agent nftables table and exit")
	listFlag := flag.Bool("list", false, "List available exits (for ck list)")
	useFlag := flag.String("use", "", "Switch to a mapping id/name/default (for ck use)")
	rollbackFlag := flag.Bool("rollback", false, "Stop the agent and return to direct egress (for ck rollback)")
	statusFlag := flag.Bool("status", false, "Show agent status (for ck status)")
	menuFlag := flag.Bool("menu", false, "Interactive exit switcher (for ck)")
	flag.Parse()

	if *cleanupFlag {
		if err := cleanupFirewall(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *listFlag {
		cmdList(*configPath)
		return
	}
	if *useFlag != "" {
		cmdUse(*configPath, *useFlag)
		return
	}
	if *rollbackFlag {
		cmdRollback()
		return
	}
	if *statusFlag {
		cmdStatus(*configPath)
		return
	}
	if *menuFlag {
		cmdMenu(*configPath)
		return
	}
	if *modeFlag != "transparent" && *modeFlag != "proxy" {
		log.Fatal("--mode must be transparent or proxy")
	}

	cfg, err := loadConfig(*configPath)
	if err != nil {
		log.Fatal(err)
	}
	if *serverFlag != "" {
		cfg.Server = strings.TrimRight(strings.TrimSpace(*serverFlag), "/")
	}
	if *tokenFlag != "" {
		cfg.Token = strings.TrimSpace(*tokenFlag)
	}
	if *mappingHostFlag != "" {
		cfg.Mapping.Host = strings.Trim(strings.TrimSpace(*mappingHostFlag), "[]")
	}
	if cfg.Server == "" || cfg.Token == "" {
		log.Fatal("missing manager URL or token; use --server and --token")
	}
	if _, err := parseHTTPURL(cfg.Server); err != nil {
		log.Fatal(err)
	}
	if *configureOnly || cfg.Mapping.ID == "" || cfg.Mapping.Port == 0 {
		items, err := fetchMappings(cfg.Server, cfg.Token)
		if err != nil {
			log.Fatalf("fetch mappings: %v", err)
		}
		selected, err := chooseMapping(items, *selectFlag)
		if err != nil {
			log.Fatal(err)
		}
		if *mappingHostFlag != "" {
			selected.Host = strings.Trim(strings.TrimSpace(*mappingHostFlag), "[]")
		}
		if err := validateMappingInfo(selected); err != nil {
			log.Fatalf("manager returned an unusable mapping: %v", err)
		}
		cfg.Mapping = selected
	}
	if err := validateMappingInfo(cfg.Mapping); err != nil {
		log.Fatalf("incomplete mapping config; rerun --configure-only: %v", err)
	}
	if err := saveConfig(*configPath, cfg); err != nil {
		log.Fatalf("save config: %v", err)
	}
	if *configureOnly {
		registerClient(cfg, *modeFlag)
		fmt.Printf("已保存映射 %s（%s），服务端 %s:%d。\n", cfg.Mapping.ID, cfg.Mapping.Name, cfg.Mapping.Host, cfg.Mapping.Port)
		return
	}
	registerClient(cfg, *modeFlag)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	switch *modeFlag {
	case "transparent":
		if err := runTransparent(ctx, cfg); err != nil {
			log.Fatalf("transparent mode: %v", err)
		}
	case "proxy":
		if err := runProxy(ctx, cfg, *listenFlag); err != nil {
			log.Fatalf("proxy mode: %v", err)
		}
	}
}

func validateMappingInfo(m mappingInfo) error {
	if m.ID == "" || m.Host == "" {
		return errors.New("mapping id or host is empty")
	}
	if m.Port < 1 || m.Port > 65535 {
		return errors.New("mapping port is invalid")
	}
	if m.Username == "" || m.Password == "" {
		return errors.New("mapping credentials are missing")
	}
	return nil
}

func parseHTTPURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("manager URL must use http or https")
	}
	if u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("manager URL must not contain credentials, path, query or fragment")
	}
	return u, nil
}

func loadConfig(path string) (config, error) {
	var c config
	b, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(b, &c); err != nil {
			return c, fmt.Errorf("parse config: %w", err)
		}
		return c, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	return c, err
}

func saveConfig(path string, c config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func fetchMappings(server, token string) ([]mappingInfo, error) {
	req, err := http.NewRequest(http.MethodGet, server+"/api/client/mappings", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("manager returned %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	var items []mappingInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&items); err != nil {
		return nil, err
	}
	return items, nil
}

func findDefault(items []mappingInfo) int {
	for i, m := range items {
		if m.Default {
			return i
		}
	}
	return -1
}

func chooseMapping(items []mappingInfo, selectID string) (mappingInfo, error) {
	if len(items) == 0 {
		return mappingInfo{}, errors.New("服务端没有可用出口映射，请先在管理面板创建映射")
	}
	defaultIdx := findDefault(items)
	if selectID != "" {
		for _, m := range items {
			if m.ID == selectID || m.Name == selectID {
				return m, nil
			}
		}
		if selectID == "default" && defaultIdx >= 0 {
			return items[defaultIdx], nil
		}
		return mappingInfo{}, fmt.Errorf("映射 %q 不存在或不可用", selectID)
	}
	in, out, closeTTY, err := openTTY()
	if err != nil {
		if defaultIdx >= 0 {
			return items[defaultIdx], nil
		}
		return mappingInfo{}, fmt.Errorf("无法打开终端选择映射（非交互环境请用 --select 映射ID 或 EGRESS_MAPPING_ID）: %w", err)
	}
	defer closeTTY()
	fmt.Fprintln(out, "可用出口映射：")
	for i, m := range items {
		mark := ""
		if m.Default {
			mark = "  [默认]"
		}
		fmt.Fprintf(out, "  %d) %s（%s）— %d 个启用节点 — %s:%d [%s]%s\n", i+1, m.Name, m.ID, m.NodeCount, m.Host, m.Port, m.ID, mark)
	}
	reader := bufio.NewReader(in)
	for attempts := 0; attempts < 5; attempts++ {
		if defaultIdx >= 0 {
			fmt.Fprintf(out, "请选择映射编号（回车使用默认 %s）: ", items[defaultIdx].Name)
		} else {
			fmt.Fprint(out, "请选择映射编号: ")
		}
		line, err := reader.ReadString('\n')
		if err != nil && !(errors.Is(err, io.EOF) && strings.TrimSpace(line) != "") {
			if defaultIdx >= 0 {
				return items[defaultIdx], nil
			}
			return mappingInfo{}, errors.New("未读取到映射选择")
		}
		text := strings.TrimSpace(line)
		if text == "" && defaultIdx >= 0 {
			return items[defaultIdx], nil
		}
		pick, err := strconv.Atoi(text)
		if err == nil && pick >= 1 && pick <= len(items) {
			return items[pick-1], nil
		}
		fmt.Fprintln(out, "编号无效，请重新输入。")
	}
	return mappingInfo{}, errors.New("映射选择无效")
}

func openTTY() (io.Reader, io.Writer, func(), error) {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, nil, nil, err
	}
	return f, f, func() { _ = f.Close() }, nil
}

func mappingAddress(m mappingInfo) string {
	return net.JoinHostPort(strings.Trim(strings.TrimSpace(m.Host), "[]"), strconv.Itoa(m.Port))
}

func dialMapping(ctx context.Context, m mappingInfo, target string) (net.Conn, error) {
	return core.DialSOCKS5(ctx, mappingAddress(m), m.Username, m.Password, target)
}

// dialMappingIP connects to the mapping through a startup-resolved IP. The
// transparent firewall bypasses exactly these resolved IPs, so routing the
// agent's own tunnel to them cannot loop even if DNS later changes.
func dialMappingIP(ctx context.Context, ip netip.Addr, m mappingInfo, target string) (net.Conn, error) {
	addr := net.JoinHostPort(ip.String(), strconv.Itoa(m.Port))
	return core.DialSOCKS5(ctx, addr, m.Username, m.Password, target)
}

type targetDialer func(ctx context.Context, target string) (net.Conn, error)

func resolveHostIPs(host string) ([]netip.Addr, error) {
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if ip, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{ip.Unmap()}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, errors.New("no addresses returned")
	}
	out := make([]netip.Addr, 0, len(ips))
	for _, ip := range ips {
		out = append(out, ip.Unmap())
	}
	return out, nil
}

// runTransparent captures locally generated new TCP connections and forwards
// them through the selected mapping's SOCKS5 endpoint. Inbound sessions are not
// redirected: only conntrack NEW output packets match the redirect rules.
func runTransparent(ctx context.Context, cfg config) error {
	// Clear a stale table from an unclean previous exit before probing: a stale
	// redirect could otherwise send our mapping probe back to a dead listener.
	if err := cleanupFirewall(); err != nil {
		log.Printf("warning: pre-clean nftables table: %v", err)
	}
	mappingIPs, err := resolveHostIPs(cfg.Mapping.Host)
	if err != nil {
		return fmt.Errorf("resolve mapping host %q: %w", cfg.Mapping.Host, err)
	}
	bypass := append([]netip.Addr(nil), mappingIPs...)
	if u, err := parseHTTPURL(cfg.Server); err == nil {
		if serverIPs, lookupErr := resolveHostIPs(u.Hostname()); lookupErr == nil {
			bypass = append(bypass, serverIPs...)
		} else {
			log.Printf("warning: resolve manager host for bypass list: %v", lookupErr)
		}
	}

	// Probe the resolved mapping IPs before changing firewall rules. Choosing a
	// concrete reachable IP here keeps the bypass list and data-path destination
	// identical, preventing redirect loops if DNS changes later.
	var mappingIP netip.Addr
	var probeErr error
	for _, ip := range mappingIPs {
		addr := net.JoinHostPort(ip.String(), strconv.Itoa(cfg.Mapping.Port))
		probe, err := net.DialTimeout("tcp", addr, 4*time.Second)
		if err == nil {
			_ = probe.Close()
			mappingIP = ip
			break
		}
		probeErr = err
	}
	if !mappingIP.IsValid() {
		return fmt.Errorf("mapping endpoint %s unreachable via resolved IPs %v: %w", mappingAddress(cfg.Mapping), mappingIPs, probeErr)
	}
	dial := func(dialCtx context.Context, target string) (net.Conn, error) {
		return dialMappingIP(dialCtx, mappingIP, cfg.Mapping, target)
	}

	l4, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("local IPv4 listener: %w", err)
	}
	defer l4.Close()
	v4Port := l4.Addr().(*net.TCPAddr).Port

	var l6 net.Listener
	v6Port := 0
	if listener, err6 := net.Listen("tcp6", "[::1]:0"); err6 == nil {
		l6 = listener
		defer l6.Close()
		v6Port = l6.Addr().(*net.TCPAddr).Port
	} else {
		log.Printf("IPv6 transparent listener unavailable; IPv6 TCP egress will NOT be redirected through the mapping: %v", err6)
	}

	go serveTransparent(l4, cfg, dial)
	if l6 != nil {
		go serveTransparent(l6, cfg, dial)
	}

	backupNetworkConfig(cfg)
	if err := installFirewall(v4Port, v6Port, bypass); err != nil {
		return err
	}
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			if err := cleanupFirewall(); err != nil {
				log.Printf("remove nftables table: %v", err)
			}
		})
	}
	defer cleanup()

	log.Printf("transparent TCP egress active: mapping=%s (%s) endpoint=%s via %s; bypassed hosts=%v; listeners=127.0.0.1:%d / [::1]:%d", cfg.Mapping.ID, cfg.Mapping.Name, mappingAddress(cfg.Mapping), mappingIP, bypass, v4Port, v6Port)
	<-ctx.Done()
	// Remove redirection before closing listeners so shutdown does not blackhole
	// new outbound connections.
	cleanup()
	_ = l4.Close()
	if l6 != nil {
		_ = l6.Close()
	}
	return nil
}

func serveTransparent(ln net.Listener, cfg config, dial targetDialer) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			log.Printf("transparent accept: %v", err)
			return
		}
		go handleTransparent(conn, cfg, dial)
	}
}

func handleTransparent(conn net.Conn, cfg config, dial targetDialer) {
	defer conn.Close()
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		return
	}
	_ = tcp.SetDeadline(time.Now().Add(15 * time.Second))
	target, err := originalDestination(tcp)
	if err != nil {
		log.Printf("read original destination: %v", err)
		return
	}
	addr := target.Addr().Unmap()
	if target.Port() == 0 || core.IsBlockedIP(addr) {
		log.Printf("drop non-public transparent target %s", target)
		return
	}
	target = netip.AddrPortFrom(addr, target.Port())
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	upstream, err := dial(ctx, target.String())
	cancel()
	if err != nil {
		log.Printf("mapping %s -> %s failed: %v", cfg.Mapping.ID, target, err)
		return
	}
	defer upstream.Close()
	_ = tcp.SetDeadline(time.Time{})
	core.RelayDuplex(conn, upstream)
}

func validateLoopbackListen(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New("listen address must be host:port")
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return errors.New("explicit proxy must bind to a loopback address (e.g. 127.0.0.1:18080)")
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 {
		return errors.New("invalid listen port")
	}
	return nil
}

type mappingDialer func(ctx context.Context, m mappingInfo, target string) (net.Conn, error)

func newProxyHandler(cfg config, dial mappingDialer) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "HTTP CONNECT required", http.StatusMethodNotAllowed)
			return
		}
		authority := r.Host
		if authority == "" {
			authority = r.URL.Host
		}
		target, err := core.ResolvePublicTarget(authority)
		if err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		upstream, err := dial(r.Context(), cfg.Mapping, target)
		if err != nil {
			log.Printf("proxy mapping %s -> %s failed: %v", cfg.Mapping.ID, authority, err)
			http.Error(w, "egress mapping unavailable", http.StatusBadGateway)
			return
		}
		defer upstream.Close()
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "hijacking unsupported", http.StatusInternalServerError)
			return
		}
		client, buf, err := hj.Hijack()
		if err != nil {
			return
		}
		defer client.Close()
		if _, err := buf.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		if err := buf.Flush(); err != nil {
			return
		}
		core.RelayDuplex(core.BufferedConn(client, buf.Reader), upstream)
	})
}

func runProxy(ctx context.Context, cfg config, listenAddr string) error {
	if err := validateLoopbackListen(listenAddr); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: newProxyHandler(cfg, dialMapping), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("local proxy server: %v", err)
		}
	}()
	log.Printf("explicit proxy active: mapping=%s (%s) listening on http://%s (set as HTTP/HTTPS proxy)", cfg.Mapping.ID, cfg.Mapping.Name, ln.Addr())
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdown)
	return nil
}


/* ---------- client registration / ck commands / network backup ---------- */

const backupDir = "/var/lib/egress-agent/backup"

func registerClient(cfg config, mode string) {
	host, _ := os.Hostname()
	payload, _ := json.Marshal(map[string]string{
		"name": host, "arch": runtime.GOARCH, "mode": mode,
		"mapping_id": cfg.Mapping.ID, "version": agentVersion,
	})
	req, err := http.NewRequest(http.MethodPost, cfg.Server+"/api/client/register", bytes.NewReader(payload))
	if err != nil {
		log.Printf("register client: %v", err)
		return
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		log.Printf("register client: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		log.Printf("register client: %s %s", resp.Status, strings.TrimSpace(string(body)))
	}
}

// backupNetworkConfig records the pre-egress network configuration once so the
// operator can inspect what was replaced before transparent rules were added.
func backupNetworkConfig(cfg config) string {
	meta := filepath.Join(backupDir, "original.json")
	if _, err := os.Stat(meta); err == nil {
		return backupDir
	}
	if err := os.MkdirAll(backupDir, 0700); err != nil {
		log.Printf("warning: create network backup dir: %v", err)
		return ""
	}
	run := func(args ...string) string {
		out, err := exec.Command(args[0], args[1:]...).Output()
		if err != nil {
			return ""
		}
		return string(out)
	}
	resolv := run("cat", "/etc/resolv.conf")
	record := map[string]any{
		"captured_at": time.Now().UTC().Format(time.RFC3339),
		"mapping_id":  cfg.Mapping.ID,
		"mapping":     cfg.Mapping.Name,
		"ip_route":    run("ip", "route", "show"),
		"ip6_route":   run("ip", "-6", "route", "show"),
		"ip_rule":     run("ip", "rule", "show"),
		"ip_addr":     run("ip", "-o", "addr", "show"),
		"nft":         run("nft", "list", "ruleset"),
	}
	b, _ := json.MarshalIndent(record, "", "  ")
	if err := os.WriteFile(meta, b, 0600); err != nil {
		log.Printf("warning: write network backup: %v", err)
		return ""
	}
	if resolv != "" {
		_ = os.WriteFile(filepath.Join(backupDir, "resolv.conf"), []byte(resolv), 0600)
	}
	return backupDir
}

func cmdList(cfgPath string) {
	cfg, err := loadConfig(cfgPath)
	if err != nil {
		log.Fatal(err)
	}
	if cfg.Server == "" || cfg.Token == "" {
		log.Fatal("尚未配置服务端地址/令牌，请先运行安装脚本")
	}
	items, err := fetchMappings(cfg.Server, cfg.Token)
	if err != nil {
		log.Fatalf("拉取出口失败: %v", err)
	}
	if len(items) == 0 {
		fmt.Println("服务端没有可用出口，请先在管理面板创建映射")
		return
	}
	fmt.Println("可用出口：")
	for _, m := range items {
		cur := "  "
		if cfg.Mapping.ID == m.ID {
			cur = "* "
		}
		tag := ""
		if m.Default {
			tag = "  [默认]"
		}
		fmt.Printf("%s%-8s %-18s %s:%d%s\n", cur, m.ID, m.Name, m.Host, m.Port, tag)
	}
	fmt.Println("\n* = 当前使用；用 ck use <ID|名称|default> 切换")
}

func cmdUse(cfgPath, sel string) {
	cfg, err := loadConfig(cfgPath)
	if err != nil {
		log.Fatal(err)
	}
	if cfg.Server == "" || cfg.Token == "" {
		log.Fatal("尚未配置服务端地址/令牌，请先运行安装脚本")
	}
	items, err := fetchMappings(cfg.Server, cfg.Token)
	if err != nil {
		log.Fatalf("拉取出口失败: %v", err)
	}
	if len(items) == 0 {
		log.Fatal("服务端没有可用出口")
	}
	var pick *mappingInfo
	if sel == "default" || sel == "" {
		if i := findDefault(items); i >= 0 {
			pick = &items[i]
		} else {
			log.Fatal("服务端没有设置默认出口（可在面板「出口映射」里设为默认）")
		}
	} else {
		for i := range items {
			if items[i].ID == sel || items[i].Name == sel {
				pick = &items[i]
				break
			}
		}
		if pick == nil {
			log.Fatalf("找不到出口 %q（用 ck list 查看）", sel)
		}
	}
	cfg.Mapping = *pick
	if err := saveConfig(cfgPath, cfg); err != nil {
		log.Fatal(err)
	}
	_ = exec.Command("systemctl", "enable", "egress-agent.service").Run()
	if out, err := exec.Command("systemctl", "restart", "egress-agent.service").CombinedOutput(); err != nil {
		log.Fatalf("重启 egress-agent 失败: %v %s", err, strings.TrimSpace(string(out)))
	}
	fmt.Printf("已切换到出口 %s（%s），egress-agent 已重启。\n", pick.ID, pick.Name)
}

func cmdRollback() {
	// Stopping the service makes systemd run ExecStopPost (--cleanup), which
	// removes the egress_agent nftables table and restores direct egress.
	if out, err := exec.Command("systemctl", "disable", "--now", "egress-agent.service").CombinedOutput(); err != nil {
		log.Printf("systemctl disable --now: %v %s", err, strings.TrimSpace(string(out)))
	}
	if err := cleanupFirewall(); err != nil {
		log.Printf("清理 nftables: %v", err)
	}
	fmt.Println("已回滚：egress-agent 已停止并禁用，出站恢复直连（nft 规则已清理）。")
	if _, err := os.Stat(filepath.Join(backupDir, "original.json")); err == nil {
		fmt.Printf("回滚前的网络配置备份：%s\n", backupDir)
	}
	fmt.Println("重新启用：ck use <出口>；查看状态：ck status")
}

func cmdStatus(cfgPath string) {
	cfg, err := loadConfig(cfgPath)
	if err != nil {
		log.Fatal(err)
	}
	active := "unknown"
	if out, err := exec.Command("systemctl", "is-active", "egress-agent.service").Output(); err == nil || out != nil {
		active = strings.TrimSpace(string(out))
	}
	fmt.Printf("egress-agent 状态: %s\n", active)
	if cfg.Server != "" {
		fmt.Printf("服务端: %s\n", cfg.Server)
	}
	if cfg.Mapping.ID != "" {
		fmt.Printf("当前出口: %s（%s） %s:%d\n", cfg.Mapping.ID, cfg.Mapping.Name, cfg.Mapping.Host, cfg.Mapping.Port)
	}
	if _, err := os.Stat(filepath.Join(backupDir, "original.json")); err == nil {
		fmt.Printf("网络配置备份: %s/original.json\n", backupDir)
	}
}


func cmdMenu(cfgPath string) {
	cfg, err := loadConfig(cfgPath)
	if err != nil {
		log.Fatal(err)
	}
	if cfg.Server == "" || cfg.Token == "" {
		log.Fatal("尚未配置服务端地址/令牌，请先运行安装脚本")
	}
	items, err := fetchMappings(cfg.Server, cfg.Token)
	if err != nil {
		log.Fatalf("拉取出口失败: %v", err)
	}
	if len(items) == 0 {
		log.Fatal("服务端没有可用出口，请先在管理面板创建映射")
	}
	in, out, closeTTY, err := openTTY()
	if err != nil {
		log.Fatal("需要交互终端才能打开菜单；也可以用 ck list / ck use <ID> / ck rollback")
	}
	defer closeTTY()
	reader := bufio.NewReader(in)
	for {
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "出口切换：")
		for i, m := range items {
			tag := ""
			if m.ID == cfg.Mapping.ID {
				tag += "  ← 当前"
			}
			if m.Default {
				tag += "  [默认]"
			}
			fmt.Fprintf(out, "  %d) %-18s %s:%d%s\n", i+1, m.Name+"（"+m.ID+"）", m.Host, m.Port, tag)
		}
		fmt.Fprintln(out, "  0) 回滚到直连（停止并禁用 egress-agent）")
		fmt.Fprint(out, "请输入编号: ")
		line, err := reader.ReadString('\n')
		if err != nil && !(errors.Is(err, io.EOF) && strings.TrimSpace(line) != "") {
			return
		}
		text := strings.TrimSpace(line)
		if text == "" {
			continue
		}
		pick, err := strconv.Atoi(text)
		if err != nil {
			fmt.Fprintln(out, "请输入数字编号。")
			continue
		}
		if pick == 0 {
			cmdRollback()
			return
		}
		if pick < 1 || pick > len(items) {
			fmt.Fprintln(out, "编号无效，请重新输入。")
			continue
		}
		selected := items[pick-1]
		cfg.Mapping = selected
		if err := saveConfig(cfgPath, cfg); err != nil {
			fmt.Fprintln(out, "保存配置失败:", err)
			return
		}
		_ = exec.Command("systemctl", "enable", "egress-agent.service").Run()
		if out2, err := exec.Command("systemctl", "restart", "egress-agent.service").CombinedOutput(); err != nil {
			fmt.Fprintln(out, "重启 egress-agent 失败:", err, strings.TrimSpace(string(out2)))
			return
		}
		fmt.Fprintf(out, "已切换到出口 %s（%s），egress-agent 已重启。\n", selected.ID, selected.Name)
		return
	}
}
