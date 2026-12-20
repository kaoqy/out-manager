package web

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"egressmgr/internal/core"
	"egressmgr/internal/mapping"
)

//go:embed static/*
var assets embed.FS

const managerVersion = "0.1.1"

type Server struct {
	store         *core.Store
	mappings      *mapping.Manager
	publicURL     string
	mappingHost   string
	internalIP    string
	port          string
	agentPaths    map[string]string
	mu            sync.Mutex
	sessions      map[string]time.Time
	loginAttempts map[string][]time.Time
}

func New(store *core.Store) *Server {
	internalIP := strings.Trim(strings.TrimSpace(os.Getenv("EGRESS_INTERNAL_IP")), "[]")
	if internalIP == "" {
		internalIP = detectInternalIP()
	}
	port := strings.TrimSpace(os.Getenv("EGRESS_PORT"))
	if port == "" {
		port = "8080"
	}
	s := &Server{
		store:         store,
		publicURL:     strings.TrimRight(os.Getenv("EGRESS_PUBLIC_URL"), "/"),
		mappingHost:   strings.Trim(strings.TrimSpace(os.Getenv("EGRESS_MAPPING_HOST")), "[]"),
		internalIP:    internalIP,
		port:          port,
		agentPaths:    map[string]string{"amd64": os.Getenv("EGRESS_AGENT_AMD64"), "arm64": os.Getenv("EGRESS_AGENT_ARM64")},
		sessions:      make(map[string]time.Time),
		loginAttempts: make(map[string][]time.Time),
	}
	bindHost := strings.Trim(strings.TrimSpace(os.Getenv("EGRESS_MAP_BIND")), "[]")
	if bindHost == "" {
		bindHost = internalIP // 映射端口默认只监听内网地址
	}
	s.mappings = mapping.NewManager(store, bindHost)
	s.mappings.Sync()
	return s
}

// detectInternalIP returns the first private IPv4 address of this host.
func detectInternalIP() string {
	ifaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				ipnet, ok := a.(*net.IPNet)
				if !ok {
					continue
				}
				ip := ipnet.IP.To4()
				if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
					continue
				}
				if ip.IsPrivate() {
					return ip.String()
				}
			}
		}
	}
	return ""
}

func (s *Server) Close() { s.mappings.Close() }

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "service": "egress-manager", "version": managerVersion})
	})
	mux.HandleFunc("/api/login", s.login)
	mux.HandleFunc("/api/logout", s.logout)
	mux.HandleFunc("/api/admin/summary", s.admin(s.summary))
	mux.HandleFunc("/api/admin/nodes", s.admin(s.nodes))
	mux.HandleFunc("/api/admin/nodes/test", s.admin(s.testNode))
	mux.HandleFunc("/api/admin/mappings", s.admin(s.mappingsHandler))
	mux.HandleFunc("/api/admin/token", s.admin(s.token))
	mux.HandleFunc("/api/admin/clients", s.admin(s.clients))
	mux.HandleFunc("/api/admin/mappings/default", s.admin(s.setDefaultMapping))
	mux.HandleFunc("/api/client/register", s.registerClient)
	mux.HandleFunc("/api/client/mappings", s.clientMappings)
	mux.HandleFunc("/download/egress-agent-linux-amd64", s.downloadAgent("amd64"))
	mux.HandleFunc("/download/egress-agent-linux-arm64", s.downloadAgent("arm64"))
	mux.HandleFunc("/install-agent.sh", s.installScript)
	staticFS, err := fs.Sub(assets, "static")
	if err == nil {
		mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.FS(staticFS))))
	}
	mux.HandleFunc("/", s.index)
	return securityHeaders(mux)
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	b, err := assets.ReadFile("static/index.html")
	if err != nil {
		http.Error(w, "UI unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", http.StatusForbidden)
		return
	}
	ip := clientIP(r)
	s.mu.Lock()
	now := time.Now()
	kept := s.loginAttempts[ip][:0]
	for _, t := range s.loginAttempts[ip] {
		if now.Sub(t) < time.Minute {
			kept = append(kept, t)
		}
	}
	s.loginAttempts[ip] = kept
	if len(kept) >= 10 {
		s.mu.Unlock()
		http.Error(w, "too many login attempts; retry in a minute", http.StatusTooManyRequests)
		return
	}
	s.loginAttempts[ip] = append(kept, now)
	s.mu.Unlock()

	var input struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &input); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if !s.store.VerifyAdmin(input.Username, input.Password) {
		time.Sleep(250 * time.Millisecond)
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	token, err := newSession()
	if err != nil {
		http.Error(w, "could not create session", http.StatusInternalServerError)
		return
	}
	s.mu.Lock()
	s.sessions[token] = time.Now().Add(12 * time.Hour)
	s.mu.Unlock()
	secure := strings.HasPrefix(s.expectedBase(r), "https://")
	http.SetCookie(w, &http.Cookie{
		Name: "egress_session", Value: token, Path: "/", HttpOnly: true,
		Secure: secure, SameSite: http.SameSiteStrictMode, MaxAge: 12 * 60 * 60,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin rejected", http.StatusForbidden)
		return
	}
	if c, err := r.Cookie("egress_session"); err == nil {
		s.mu.Lock()
		delete(s.sessions, c.Value)
		s.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: "egress_session", Path: "/", HttpOnly: true, Secure: s.expectedBase(r) != "" && strings.HasPrefix(s.expectedBase(r), "https://"), SameSite: http.SameSiteStrictMode, MaxAge: -1})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) admin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.validSession(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet && !s.sameOrigin(r) {
			http.Error(w, "origin rejected", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

func (s *Server) validSession(r *http.Request) bool {
	c, err := r.Cookie("egress_session")
	if err != nil || c.Value == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	until, ok := s.sessions[c.Value]
	if !ok {
		return false
	}
	if time.Now().After(until) {
		delete(s.sessions, c.Value)
		return false
	}
	return true
}

func safeNodes(nodes []core.Node) []core.Node {
	out := make([]core.Node, len(nodes))
	for i, n := range nodes {
		n.Username = ""
		n.Password = ""
		out[i] = n
	}
	return out
}

func (s *Server) summary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	d := s.store.Snapshot()
	healthy := 0
	for _, n := range d.Nodes {
		if n.Enabled && n.LastErr == "" && n.ExitIP != "" {
			healthy++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"node_count":      len(d.Nodes),
		"healthy_nodes":   healthy,
		"mapping_count":   len(d.Mappings),
		"client_count":    len(d.Clients),
		"nodes":           safeNodes(d.Nodes),
		"mappings":        d.Mappings,
		"clients":         append([]core.Client(nil), d.Clients...),
		"default_mapping": d.DefaultMapping,
		"version":         managerVersion,
	})
}

func (s *Server) nodes(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, safeNodes(s.store.Snapshot().Nodes))
	case http.MethodPost:
		var n core.Node
		if err := decodeJSON(r, &n); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if err := core.ValidateNodeInput(n); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		created, err := s.store.AddNode(n)
		if err != nil {
			http.Error(w, "could not save node", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusCreated, safeNodes([]core.Node{created})[0])
	case http.MethodPatch:
		var in struct {
			ID      string `json:"id"`
			Enabled bool   `json:"enabled"`
		}
		if err := decodeJSON(r, &in); err != nil || in.ID == "" {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if err := s.store.SetNodeEnabled(in.ID, in.Enabled); err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		if id == "" {
			http.Error(w, "id required", http.StatusBadRequest)
			return
		}
		if err := s.store.DeleteNode(id); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) testNode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "id required", http.StatusBadRequest)
		return
	}
	var node *core.Node
	for _, n := range s.store.Snapshot().Nodes {
		if n.ID == id {
			copy := n
			node = &copy
			break
		}
	}
	if node == nil {
		http.Error(w, "node not found", http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	ip, latency, mbps, speedErr, err := core.TestNode(ctx, *node)
	if saveErr := s.store.UpdateNodeCheck(id, ip, latency, mbps, speedErr, err); saveErr != nil {
		log.Printf("save node check: %v", saveErr)
	}
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error(), "latency_ms": latency})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "exit_ip": ip, "latency_ms": latency, "mbps": mbps, "speed_error": speedErr})
}

func (s *Server) mappingsHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.store.Snapshot().Mappings)
	case http.MethodPost:
		var in struct {
			Name    string   `json:"name"`
			Port    int      `json:"port"`
			NodeIDs []string `json:"node_ids"`
		}
		if err := decodeJSON(r, &in); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		mp, err := s.store.AddMapping(in.Name, in.Port, in.NodeIDs)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := s.mappings.Start(mp); err != nil {
			_ = s.store.DeleteMapping(mp.ID)
			http.Error(w, fmt.Sprintf("port %d is unavailable: %v", mp.Port, err), http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusCreated, mp)
	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		if id == "" {
			http.Error(w, "id required", http.StatusBadRequest)
			return
		}
		found := false
		for _, mp := range s.store.Snapshot().Mappings {
			if mp.ID == id {
				found = true
				break
			}
		}
		if !found {
			http.Error(w, "mapping not found", http.StatusNotFound)
			return
		}
		s.mappings.Stop(id)
		if err := s.store.DeleteMapping(id); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := ""
	if r.Method == http.MethodPost {
		var err error
		token, err = s.store.SetAgentToken()
		if err != nil {
			http.Error(w, "could not rotate token", http.StatusInternalServerError)
			return
		}
	} else {
		token = s.store.Snapshot().AgentToken
	}
	base := s.installBase(r)
	insecure := !strings.HasPrefix(base, "https://")
	if insecure && os.Getenv("EGRESS_ALLOW_INSECURE") != "1" {
		writeJSON(w, http.StatusOK, map[string]string{
			"token":           token,
			"install_command": "",
			"warning":         "未配置 HTTPS 地址：请设置 EGRESS_PUBLIC_URL=https://你的面板域名 后重新部署，或仅在测试环境设置 EGRESS_ALLOW_INSECURE=1。",
		})
		return
	}
	command := fmt.Sprintf("curl -fsSL %q | sudo bash -s -- --server %q --token %q", base+"/install-agent.sh", base, token)
	if insecure {
		command += " --allow-insecure"
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"token":           token,
		"install_command": command,
		"warning":         "安装命令包含客户端授权令牌，请勿公开。令牌轮换后现有客户端需要重新配置。",
	})
}

func (s *Server) mappingEndpointHost(r *http.Request) string {
	if s.mappingHost != "" {
		return s.mappingHost
	}
	if s.internalIP != "" {
		return s.internalIP
	}
	if s.publicURL != "" {
		if u, err := url.Parse(s.publicURL); err == nil && u.Hostname() != "" {
			return u.Hostname()
		}
	}
	if host, _, err := net.SplitHostPort(r.Host); err == nil {
		return strings.Trim(host, "[]")
	}
	return strings.Trim(r.Host, "[]")
}

func (s *Server) clientMappings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.authorizedAgent(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	host := s.mappingEndpointHost(r)
	snap := s.store.Snapshot()
	items := snap.Mappings
	safe := make([]map[string]any, 0, len(items))
	for _, m := range items {
		if !m.Enabled {
			continue
		}
		count := 0
		if nodes, err := s.store.NodesForMapping(m.ID); err == nil {
			count = len(nodes)
		}
		safe = append(safe, map[string]any{
			"id": m.ID, "name": m.Name, "host": host, "port": m.Port,
			"username": m.Username, "password": m.Password, "node_count": count,
			"default": m.ID == snap.DefaultMapping,
		})
	}
	writeJSON(w, http.StatusOK, safe)
}

func (s *Server) authorizedAgent(r *http.Request) bool {
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") {
		return false
	}
	return s.store.CheckAgentToken(strings.TrimSpace(strings.TrimPrefix(auth, "Bearer ")))
}

func (s *Server) downloadAgent(arch string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !s.authorizedAgent(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		path := s.agentPaths[arch]
		if path == "" {
			http.Error(w, "client binary not installed; set EGRESS_AGENT_"+strings.ToUpper(arch), http.StatusServiceUnavailable)
			return
		}
		f, err := os.Open(path)
		if err != nil {
			http.Error(w, "client binary unavailable", http.StatusServiceUnavailable)
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			http.Error(w, "client binary unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", "attachment; filename=egress-agent-linux-"+arch)
		http.ServeContent(w, r, "egress-agent-linux-"+arch, info.ModTime(), f)
	}
}

func (s *Server) installScript(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	b, err := assets.ReadFile("static/install-agent.sh")
	if err != nil {
		http.Error(w, "installer unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=install-egress-agent.sh")
	_, _ = w.Write(b)
}

func decodeJSON(r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 1<<20)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	var extra any
	if err := d.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("trailing JSON")
		}
		return err
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func newSession() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (s *Server) expectedBase(r *http.Request) string {
	if s.publicURL != "" {
		return s.publicURL
	}
	return s.requestBase(r)
}

func (s *Server) requestBase(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// installBase is the base URL handed to clients: configured public URL,
// otherwise the auto-detected LAN address (http://<internal-ip>:<port>).
func (s *Server) installBase(r *http.Request) string {
	if s.publicURL != "" {
		return s.publicURL
	}
	if s.internalIP != "" {
		return "http://" + net.JoinHostPort(s.internalIP, s.port)
	}
	return s.requestBase(r)
}

func (s *Server) sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	o, err := url.Parse(origin)
	if err != nil || o.Host == "" {
		return false
	}
	candidates := []string{s.expectedBase(r), s.installBase(r), s.requestBase(r)}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		base, err := url.Parse(c)
		if err != nil || base.Host == "" {
			continue
		}
		if strings.EqualFold(o.Scheme, base.Scheme) && canonicalAuthority(o.Host, o.Scheme) == canonicalAuthority(base.Host, base.Scheme) {
			return true
		}
	}
	return false
}

func (s *Server) registerClient(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.authorizedAgent(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var in struct {
		Name      string `json:"name"`
		Arch      string `json:"arch"`
		Mode      string `json:"mode"`
		MappingID string `json:"mapping_id"`
		Version   string `json:"version"`
	}
	if err := decodeJSON(r, &in); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 128 {
		http.Error(w, "name is required (max 128 characters)", http.StatusBadRequest)
		return
	}
	addr, _, splitErr := net.SplitHostPort(r.RemoteAddr)
	if splitErr != nil {
		addr = r.RemoteAddr
	}
	c, err := s.store.RegisterClient(core.Client{
		Name: in.Name, Address: addr, Arch: in.Arch, Mode: in.Mode,
		MappingID: in.MappingID, Version: in.Version,
	})
	if err != nil {
		http.Error(w, "could not register client", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "client": c})
}

func (s *Server) clients(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.store.Snapshot().Clients)
	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		if id == "" {
			http.Error(w, "id required", http.StatusBadRequest)
			return
		}
		if err := s.store.DeleteClient(id); err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) setDefaultMapping(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var in struct {
		ID string `json:"id"`
	}
	if err := decodeJSON(r, &in); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if err := s.store.SetDefaultMapping(in.ID); err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "default_mapping": in.ID})
}

// canonicalAuthority normalizes case and strips default ports so a base URL
// like https://panel.example.com:443 accepts a browser Origin without :443.
func canonicalAuthority(host, scheme string) string {
	h, p, err := net.SplitHostPort(host)
	if err != nil {
		return strings.ToLower(strings.Trim(host, "[]"))
	}
	if p == "" {
		return strings.ToLower(strings.Trim(h, "[]"))
	}
	if (strings.EqualFold(scheme, "http") && p == "80") || (strings.EqualFold(scheme, "https") && p == "443") {
		return strings.ToLower(strings.Trim(h, "[]"))
	}
	return strings.ToLower(net.JoinHostPort(strings.Trim(h, "[]"), p))
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/download/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}
