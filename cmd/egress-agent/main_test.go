package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseHTTPURL(t *testing.T) {
	for _, s := range []string{"http://control.test:8080", "https://control.test"} {
		if _, err := parseHTTPURL(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for _, s := range []string{"ftp://control.test", "https://user:pass@control.test", "https://control.test/?x=1", "https://control.test/path", "not a url"} {
		if _, err := parseHTTPURL(s); err == nil {
			t.Errorf("accepted invalid URL %q", s)
		}
	}
}

func TestValidateLoopbackListen(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:18080", "[::1]:18080", "127.0.0.2:18080"} {
		if err := validateLoopbackListen(addr); err != nil {
			t.Errorf("%s rejected: %v", addr, err)
		}
	}
	for _, addr := range []string{"0.0.0.0:18080", ":18080", "192.168.1.2:18080", "127.0.0.1:0", "127.0.0.1:99999", "bad"} {
		if err := validateLoopbackListen(addr); err == nil {
			t.Errorf("accepted non-loopback/invalid listen address %s", addr)
		}
	}
}

func TestConfigRoundTripWithPrivatePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.json")
	want := config{Server: "https://control.test", Token: "tok", Mapping: mappingInfo{ID: "map-1", Name: "pool", Host: "10.0.0.2", Port: 20000, Username: "u", Password: "p"}}
	if err := saveConfig(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Server != want.Server || got.Token != want.Token || got.Mapping.Port != 20000 || got.Mapping.Host != "10.0.0.2" {
		t.Fatalf("got %+v", got)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("mode=%v err=%v", info, err)
	}
}

func TestValidateMappingInfo(t *testing.T) {
	good := mappingInfo{ID: "map-1", Host: "10.0.0.2", Port: 20000, Username: "u", Password: "p"}
	if err := validateMappingInfo(good); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*mappingInfo){
		func(m *mappingInfo) { m.ID = "" },
		func(m *mappingInfo) { m.Host = "" },
		func(m *mappingInfo) { m.Port = 0 },
		func(m *mappingInfo) { m.Password = "" },
	} {
		m := good
		mutate(&m)
		if err := validateMappingInfo(m); err == nil {
			t.Errorf("accepted invalid mapping %+v", m)
		}
	}
}

func TestFetchMappingsAndSelect(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/client/mappings" || r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode([]mappingInfo{{ID: "map-1", Name: "A", Host: "10.0.0.2", Port: 20000, Username: "u", Password: "p", NodeCount: 2}})
	}))
	defer server.Close()
	items, err := fetchMappings(server.URL, "test-token")
	if err != nil || len(items) != 1 {
		t.Fatalf("items=%+v err=%v", items, err)
	}
	selected, err := chooseMapping(items, "map-1")
	if err != nil || selected.ID != "map-1" {
		t.Fatalf("selected=%+v err=%v", selected, err)
	}
	if _, err := chooseMapping(items, "missing"); err == nil {
		t.Fatal("unknown mapping selected")
	}
	if _, err := fetchMappings(server.URL, "wrong"); err == nil {
		t.Fatal("bad token accepted")
	}
}

func TestProxyModeForwardsThroughMappingAndBlocksPrivate(t *testing.T) {
	mappingAddr, mappingUser, mappingPass, targetSeen := startFakeSOCKS5Mapping(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listenAddr := probe.Addr().String()
	_ = probe.Close()
	done := make(chan error, 1)
	cfg := config{Mapping: mappingInfo{ID: "map-1", Name: "pool", Host: "127.0.0.1", Port: portOf(t, mappingAddr), Username: mappingUser, Password: mappingPass}}
	go func() { done <- runProxy(ctx, cfg, listenAddr) }()

	var conn net.Conn
	for i := 0; i < 50; i++ {
		conn, err = net.DialTimeout("tcp", listenAddr, 100*time.Millisecond)
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("proxy did not start: %v", err)
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, "CONNECT 8.8.8.8:443 HTTP/1.1\r\nHost: 8.8.8.8:443\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	if err != nil || !strings.Contains(line, "200") {
		t.Fatalf("status line=%q err=%v", line, err)
	}
	for {
		h, err := br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if h == "\r\n" {
			break
		}
	}
	if _, err := conn.Write([]byte("ping-egress")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len("ping-egress"))
	if _, err := io.ReadFull(br, buf); err != nil || string(buf) != "ping-egress" {
		t.Fatalf("echo=%q err=%v", buf, err)
	}
	_ = conn.Close()
	if got := <-targetSeen; got != "8.8.8.8:443" {
		t.Fatalf("mapping saw target %q", got)
	}

	// A private destination must be rejected before the mapping is dialed.
	conn, err = net.DialTimeout("tcp", listenAddr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = io.WriteString(conn, "CONNECT 127.0.0.1:80 HTTP/1.1\r\nHost: 127.0.0.1:80\r\n\r\n")
	respLine, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.Contains(respLine, "403") {
		t.Fatalf("private target status=%q err=%v", respLine, err)
	}
	_ = conn.Close()

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runProxy returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runProxy did not stop")
	}
}

// startFakeSOCKS5Mapping accepts one SOCKS5 CONNECT and echoes bytes.
func startFakeSOCKS5Mapping(t *testing.T) (addr, user, pass string, targetSeen <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	seen := make(chan string, 1)
	user, pass = "u1", "p1"
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				head := make([]byte, 2)
				if _, err := io.ReadFull(r, head); err != nil {
					return
				}
				methods := make([]byte, int(head[1]))
				if _, err := io.ReadFull(r, methods); err != nil {
					return
				}
				_, _ = c.Write([]byte{5, 2})
				var authHead [2]byte
				if _, err := io.ReadFull(r, authHead[:]); err != nil || authHead[0] != 1 {
					return
				}
				u := make([]byte, int(authHead[1]))
				_, _ = io.ReadFull(r, u)
				var pl [1]byte
				_, _ = io.ReadFull(r, pl[:])
				p := make([]byte, int(pl[0]))
				_, _ = io.ReadFull(r, p)
				if string(u) != user || string(p) != pass {
					_, _ = c.Write([]byte{1, 1})
					return
				}
				_, _ = c.Write([]byte{1, 0})
				var req [4]byte
				if _, err := io.ReadFull(r, req[:]); err != nil {
					return
				}
				var host string
				switch req[3] {
				case 1:
					var a [4]byte
					_, _ = io.ReadFull(r, a[:])
					host = net.IP(a[:]).String()
				case 4:
					var a [16]byte
					_, _ = io.ReadFull(r, a[:])
					host = net.IP(a[:]).String()
				case 3:
					var l [1]byte
					_, _ = io.ReadFull(r, l[:])
					d := make([]byte, int(l[0]))
					_, _ = io.ReadFull(r, d)
					host = string(d)
				}
				var port [2]byte
				_, _ = io.ReadFull(r, port[:])
				seen <- net.JoinHostPort(host, fmt.Sprintf("%d", int(port[0])<<8|int(port[1])))
				_, _ = c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
				_, _ = io.Copy(c, r)
			}(c)
		}
	}()
	return ln.Addr().String(), user, pass, seen
}

func portOf(t *testing.T, addr string) int {
	t.Helper()
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	var p int
	if _, err := fmt.Sscanf(port, "%d", &p); err != nil {
		t.Fatal(err)
	}
	return p
}

type hijackRW struct {
	header http.Header
	conn   net.Conn
	rw     *bufio.ReadWriter
	status int
}

func (h *hijackRW) Header() http.Header         { return h.header }
func (h *hijackRW) WriteHeader(status int)      { h.status = status }
func (h *hijackRW) Write(p []byte) (int, error) { return h.conn.Write(p) }
func (h *hijackRW) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return h.conn, h.rw, nil
}

// TestProxyHandlerInMemory exercises CONNECT validation, mapping dial, 200
// response, and bidirectional relay without requiring real TCP listeners.
func TestProxyHandlerInMemory(t *testing.T) {
	dialed := make(chan string, 2)
	dial := func(ctx context.Context, m mappingInfo, target string) (net.Conn, error) {
		dialed <- target
		upstream, peer := net.Pipe()
		go func() {
			defer peer.Close()
			buf := make([]byte, 4)
			if _, err := io.ReadFull(peer, buf); err == nil {
				_, _ = peer.Write(buf)
			}
		}()
		return upstream, nil
	}
	handler := newProxyHandler(config{Mapping: mappingInfo{ID: "map-1"}}, dial)

	client, server := net.Pipe()
	defer client.Close()
	rw := bufio.NewReadWriter(bufio.NewReader(server), bufio.NewWriter(server))
	hj := &hijackRW{header: make(http.Header), conn: server, rw: rw}
	req := httptest.NewRequest(http.MethodConnect, "http://127.0.0.1:18080", nil)
	req.Host = "8.8.8.8:443"
	done := make(chan struct{})
	go func() {
		handler.ServeHTTP(hj, req)
		close(done)
	}()
	_ = client.SetDeadline(time.Now().Add(4 * time.Second))
	br := bufio.NewReader(client)
	line, err := br.ReadString('\n')
	if err != nil || !strings.Contains(line, "200") {
		t.Fatalf("status line=%q err=%v", line, err)
	}
	for {
		h, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read header: %v", err)
		}
		if h == "\r\n" {
			break
		}
	}
	if target := <-dialed; target != "8.8.8.8:443" {
		t.Fatalf("dialed target=%q", target)
	}
	if _, err := client.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	echo := make([]byte, 4)
	if _, err := io.ReadFull(br, echo); err != nil || string(echo) != "ping" {
		t.Fatalf("echo=%q err=%v", echo, err)
	}
	_ = client.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not finish after client close")
	}

	// Private target must be rejected before any mapping dial.
	rec := httptest.NewRecorder()
	blockedReq := httptest.NewRequest(http.MethodConnect, "http://127.0.0.1:18080", nil)
	blockedReq.Host = "127.0.0.1:80"
	handler.ServeHTTP(rec, blockedReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("blocked target status=%d body=%s", rec.Code, rec.Body.String())
	}
	select {
	case target := <-dialed:
		t.Fatalf("blocked target was dialed: %s", target)
	default:
	}
}
