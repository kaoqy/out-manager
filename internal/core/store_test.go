package core

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestValidateNodeInput(t *testing.T) {
	tests := []struct {
		name    string
		node    Node
		wantErr bool
	}{
		{"valid socks", Node{Name: "edge", Type: "socks5", Address: "proxy.example:1080"}, false},
		{"valid http ipv6", Node{Name: "edge", Type: "http", Address: "[2001:db8::1]:8080"}, false},
		{"missing name", Node{Type: "http", Address: "proxy.example:80"}, true},
		{"unknown protocol", Node{Name: "a", Type: "ftp", Address: "x:80"}, true},
		{"no port", Node{Name: "a", Type: "http", Address: "example.com"}, true},
		{"scheme", Node{Name: "a", Type: "http", Address: "http://example.com:80"}, true},
		{"path", Node{Name: "a", Type: "http", Address: "example.com:80/path"}, true},
		{"port zero", Node{Name: "a", Type: "http", Address: "example.com:0"}, true},
		{"credential newline", Node{Name: "a", Type: "http", Address: "example.com:80", Username: "u\n"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateNodeInput(tt.node)
			if (err != nil) != tt.wantErr {
				t.Fatalf("error=%v wantErr=%v", err, tt.wantErr)
			}
		})
	}
}

func TestValidateMappingInput(t *testing.T) {
	if err := ValidateMappingInput("pool", 0); err != nil {
		t.Fatalf("auto port rejected: %v", err)
	}
	if err := ValidateMappingInput("pool", 20000); err != nil {
		t.Fatalf("valid port rejected: %v", err)
	}
	for _, port := range []int{1, 1023, 65536, -1} {
		if err := ValidateMappingInput("pool", port); err == nil {
			t.Errorf("invalid port %d accepted", port)
		}
	}
	if err := ValidateMappingInput(" ", 20000); err == nil {
		t.Fatal("empty name accepted")
	}
}

func TestResolvePublicTarget(t *testing.T) {
	got, err := ResolvePublicTarget("8.8.8.8:443")
	if err != nil || got != "8.8.8.8:443" {
		t.Fatalf("got %q err=%v", got, err)
	}
	got, err = ResolvePublicTarget("[2606:4700:4700::1111]:443")
	if err != nil || got != "[2606:4700:4700::1111]:443" {
		t.Fatalf("ipv6 got %q err=%v", got, err)
	}
	for _, addr := range []string{"127.0.0.1:80", "10.1.2.3:443", "169.254.169.254:80", "[::1]:443", "[fd00::1]:80", "100.64.0.1:80"} {
		if _, err := ResolvePublicTarget(addr); err == nil {
			t.Errorf("expected blocked: %s", addr)
		}
	}
	for _, addr := range []string{"example.com", "8.8.8.8", "8.8.8.8:0", "8.8.8.8:70000"} {
		if _, err := ResolvePublicTarget(addr); err == nil {
			t.Errorf("expected invalid target: %s", addr)
		}
	}
}

func TestBlockedMappedIPv4(t *testing.T) {
	if !IsBlockedIP(netipMust("::ffff:127.0.0.1")) {
		t.Fatal("mapped loopback should be blocked")
	}
	if IsBlockedIP(netipMust("8.8.8.8")) {
		t.Fatal("public IPv4 should not be blocked")
	}
}

func TestStorePersistsSecureStateAndMappingLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "state.json")
	s, err := OpenStore(path, "admin", "test-password-123")
	if err != nil {
		t.Fatal(err)
	}
	if !s.VerifyAdmin("admin", "test-password-123") || s.VerifyAdmin("admin", "wrong") || s.VerifyAdmin("other", "test-password-123") {
		t.Fatal("admin verification mismatch")
	}
	n1, err := s.AddNode(Node{Name: "n1", Type: "socks5", Address: "proxy.example:1080", Username: "u", Password: "p"})
	if err != nil {
		t.Fatal(err)
	}
	n2, err := s.AddNode(Node{Name: "n2", Type: "http", Address: "proxy.example:8080"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddMapping("bad", 20000, []string{"missing"}); err == nil {
		t.Fatal("mapping with unknown node accepted")
	}
	m, err := s.AddMapping("pool", 0, []string{n1.ID, n2.ID})
	if err != nil {
		t.Fatal(err)
	}
	if m.Port < 20000 || m.Port > 29999 || m.Username == "" || m.Password == "" || m.ID != "map-1" {
		t.Fatalf("unexpected mapping: %+v", m)
	}
	if _, err := s.AddMapping("dup port", m.Port, []string{n1.ID}); err == nil {
		t.Fatal("duplicate mapping port accepted")
	}
	if _, err := s.AddMapping("dup node", 25000, []string{n1.ID, n1.ID}); err == nil {
		t.Fatal("duplicate mapping node accepted")
	}
	if err := s.DeleteNode(n1.ID); err == nil {
		t.Fatal("node referenced by mapping was deleted")
	}
	nodes, err := s.NodesForMapping(m.ID)
	if err != nil || len(nodes) != 2 || nodes[0].Username != "u" {
		t.Fatalf("nodes=%+v err=%v", nodes, err)
	}
	if err := s.SetNodeEnabled(n1.ID, false); err != nil {
		t.Fatal(err)
	}
	nodes, err = s.NodesForMapping(m.ID)
	if err != nil || len(nodes) != 1 || nodes[0].ID != n2.ID {
		t.Fatalf("disabled node still selected: %+v err=%v", nodes, err)
	}
	if err := s.UpdateNodeCheck(n2.ID, "", 0, 0, "speed failed", context.DeadlineExceeded); err != nil {
		t.Fatal(err)
	}
	snap := s.Snapshot()
	if !strings.Contains(snap.Nodes[1].LastErr, "deadline") || snap.Nodes[1].ExitIP != "" {
		t.Fatalf("failed check not recorded: %+v", snap.Nodes[1])
	}
	if err := s.UpdateNodeCheck(n2.ID, "1.1.1.1", 23, 42.5, "", nil); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("state mode %o, want 0600", info.Mode().Perm())
	}
	reloaded, err := OpenStore(path, "other", "ignored-password")
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.VerifyAdmin("admin", "test-password-123") || reloaded.VerifyAdmin("other", "ignored-password") {
		t.Fatal("reload changed admin credentials")
	}
	if snap := reloaded.Snapshot(); len(snap.Nodes) != 2 || len(snap.Mappings) != 1 || snap.Nodes[1].ExitIP != "1.1.1.1" {
		t.Fatalf("state did not persist: %+v", snap)
	}
	if err := reloaded.DeleteMapping(m.ID); err != nil {
		t.Fatal(err)
	}
	if err := reloaded.DeleteNode(n1.ID); err != nil {
		t.Fatal(err)
	}
}

func TestStoreRejectsMissingOrShortFirstPassword(t *testing.T) {
	if _, err := OpenStore(filepath.Join(t.TempDir(), "state.json"), "admin", ""); err == nil {
		t.Fatal("expected missing password error")
	}
	if _, err := OpenStore(filepath.Join(t.TempDir(), "state.json"), "admin", "too-short"); err == nil {
		t.Fatal("expected short password error")
	}
}

func TestAgentTokenRotation(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "state.json"), "admin", "test-password-123")
	if err != nil {
		t.Fatal(err)
	}
	token := s.Snapshot().AgentToken
	if token == "" || !s.CheckAgentToken(token) || s.CheckAgentToken(token+"x") || s.CheckAgentToken("") {
		t.Fatal("token comparison failed")
	}
	next, err := s.SetAgentToken()
	if err != nil || next == token {
		t.Fatalf("rotate failed: %v", err)
	}
	if s.CheckAgentToken(token) || !s.CheckAgentToken(next) {
		t.Fatal("token rotation did not invalidate old token")
	}
}

func TestWriteFailureKeepsOriginalState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	s, err := OpenStore(path, "admin", "test-password-123")
	if err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(dir, "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	s.path = filepath.Join(blocker, "state.json")
	if _, err := s.AddNode(Node{Name: "x", Type: "http", Address: "localhost:80"}); err == nil {
		t.Fatal("expected write error")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("original state should remain: %v", err)
	}
}

func TestDialSOCKS5(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			done <- err
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		greet := make([]byte, 3)
		if _, err := io.ReadFull(r, greet); err != nil {
			done <- err
			return
		}
		if greet[0] != 5 || greet[2] != 0 {
			done <- io.ErrUnexpectedEOF
			return
		}
		_, _ = c.Write([]byte{5, 0})
		head := make([]byte, 4)
		if _, err := io.ReadFull(r, head); err != nil {
			done <- err
			return
		}
		if head[0] != 5 || head[1] != 1 || head[3] != 3 {
			done <- io.ErrUnexpectedEOF
			return
		}
		l := make([]byte, 1)
		_, _ = io.ReadFull(r, l)
		host := make([]byte, int(l[0]))
		_, _ = io.ReadFull(r, host)
		var port [2]byte
		_, _ = io.ReadFull(r, port[:])
		if string(host) != "example.com" || port != [2]byte{0x01, 0xbb} {
			done <- io.ErrUnexpectedEOF
			return
		}
		_, _ = c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
		buf := make([]byte, 4)
		if _, err := io.ReadFull(r, buf); err != nil {
			done <- err
			return
		}
		_, _ = c.Write(buf)
		done <- nil
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := DialSOCKS5(ctx, ln.Addr().String(), "", "", "example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo=%q err=%v", buf, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestDialHTTPConnect(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		line, _ := r.ReadString('\n')
		if !strings.HasPrefix(line, "CONNECT example.com:443 HTTP/1.1") {
			return
		}
		authOK := false
		for {
			h, err := r.ReadString('\n')
			if err != nil || h == "\r\n" {
				break
			}
			if strings.HasPrefix(strings.ToLower(h), "proxy-authorization: basic ") {
				authOK = strings.Contains(h, "dXNlcjpwYXNz")
			}
		}
		if !authOK {
			_, _ = io.WriteString(c, "HTTP/1.1 407 Proxy Authentication Required\r\nContent-Length: 0\r\n\r\n")
			return
		}
		_, _ = io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n")
		_, _ = io.Copy(c, r)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := DialHTTPConnect(ctx, ln.Addr().String(), "user", "pass", "example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte("test")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "test" {
		t.Fatalf("echo=%q err=%v", buf, err)
	}
}

func netipMust(s string) (a netip.Addr) {
	a, _ = netip.ParseAddr(s)
	return a
}
