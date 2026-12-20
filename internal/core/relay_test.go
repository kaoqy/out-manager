package core

import (
	"bufio"
	"encoding/base64"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func pipeDeadline(t *testing.T, c net.Conn) {
	t.Helper()
	if err := c.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
}

func TestHandshakeSOCKS5WithAuth(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	pipeDeadline(t, client)
	pipeDeadline(t, server)
	go func() {
		r := bufio.NewReader(server)
		head := make([]byte, 2)
		_, _ = io.ReadFull(r, head)
		methods := make([]byte, int(head[1]))
		_, _ = io.ReadFull(r, methods)
		if head[0] != 5 || head[1] != 2 || string(methods) != string([]byte{0, 2}) {
			t.Errorf("greeting=%v methods=%v", head, methods)
			return
		}
		_, _ = server.Write([]byte{5, 2})
		var ah [2]byte
		_, _ = io.ReadFull(r, ah[:])
		u := make([]byte, int(ah[1]))
		_, _ = io.ReadFull(r, u)
		var pl [1]byte
		_, _ = io.ReadFull(r, pl[:])
		p := make([]byte, int(pl[0]))
		_, _ = io.ReadFull(r, p)
		if string(u) != "alice" || string(p) != "s3cret" {
			t.Errorf("auth=%q/%q", u, p)
		}
		_, _ = server.Write([]byte{1, 0})
		req := make([]byte, 5)
		_, _ = io.ReadFull(r, req)
		host := make([]byte, int(req[4]))
		_, _ = io.ReadFull(r, host)
		var port [2]byte
		_, _ = io.ReadFull(r, port[:])
		if req[0] != 5 || req[1] != 1 || req[3] != 3 || string(host) != "example.com" || port != [2]byte{0x01, 0xbb} {
			t.Errorf("request=%v host=%q port=%v", req, host, port)
		}
		_, _ = server.Write([]byte{5, 0, 0, 1, 10, 0, 0, 1, 0, 80})
		buf := make([]byte, 4)
		_, _ = io.ReadFull(r, buf)
		_, _ = server.Write(buf)
		_ = server.Close()
	}()
	conn, err := handshakeSOCKS5(client, "alice", "s3cret", "example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo=%q err=%v", buf, err)
	}
}

func TestHandshakeSOCKS5Failures(t *testing.T) {
	tests := []struct {
		name     string
		username string
		password string
		play     func(net.Conn)
		want     string
	}{
		{"no acceptable method", "", "", func(c net.Conn) { _, _ = c.Write([]byte{5, 0xff}) }, "no acceptable authentication method"},
		{"auth rejected", "alice", "wrong", func(c net.Conn) {
			_, _ = c.Write([]byte{5, 2})
			buf := make([]byte, 64)
			_, _ = c.Read(buf)
			_, _ = c.Write([]byte{1, 1})
		}, "authentication failed"},
		{"connect refused", "", "", func(c net.Conn) {
			_, _ = c.Write([]byte{5, 0})
			buf := make([]byte, 64)
			_, _ = c.Read(buf)
			_, _ = c.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
		}, "code 5"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client, server := net.Pipe()
			defer client.Close()
			defer server.Close()
			pipeDeadline(t, client)
			pipeDeadline(t, server)
			go func() {
				// Drain the greeting first, then run the server script.
				head := make([]byte, 2)
				_, _ = io.ReadFull(server, head)
				methods := make([]byte, int(head[1]))
				_, _ = io.ReadFull(server, methods)
				tc.play(server)
				_ = server.Close()
			}()
			_, err := handshakeSOCKS5(client, tc.username, tc.password, "example.com:443")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v want substring %q", err, tc.want)
			}
		})
	}
}

func TestHandshakeHTTPConnectWithBufferedEarlyData(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	pipeDeadline(t, client)
	pipeDeadline(t, server)
	go func() {
		r := bufio.NewReader(server)
		line, _ := r.ReadString('\n')
		if !strings.HasPrefix(line, "CONNECT example.com:443 HTTP/1.1") {
			t.Errorf("request line=%q", line)
			return
		}
		authOK := false
		for {
			h, err := r.ReadString('\n')
			if err != nil || h == "\r\n" {
				break
			}
			if strings.HasPrefix(strings.ToLower(h), "proxy-authorization: basic ") {
				want := base64.StdEncoding.EncodeToString([]byte("alice:s3cret"))
				authOK = strings.Contains(h, want)
			}
		}
		if !authOK {
			t.Error("missing basic proxy auth")
		}
		// Send early tunnel bytes in the same write as the 200 response.
		_, _ = server.Write([]byte("HTTP/1.1 200 Connection Established\r\nX-Test: yes\r\n\r\nearly"))
		buf := make([]byte, 4)
		_, _ = io.ReadFull(r, buf)
		_, _ = server.Write(buf)
		_ = server.Close()
	}()
	conn, err := handshakeHTTPConnect(client, "alice", "s3cret", "example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	early := make([]byte, 5)
	if _, err := io.ReadFull(conn, early); err != nil || string(early) != "early" {
		t.Fatalf("early=%q err=%v", early, err)
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo=%q err=%v", buf, err)
	}
}

func TestHandshakeHTTPConnectRejected(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	pipeDeadline(t, client)
	pipeDeadline(t, server)
	go func() {
		r := bufio.NewReader(server)
		for {
			line, err := r.ReadString('\n')
			if err != nil || line == "\r\n" {
				break
			}
		}
		_, _ = server.Write([]byte("HTTP/1.1 407 Proxy Authentication Required\r\nProxy-Authenticate: Basic realm=\"x\"\r\nContent-Length: 0\r\n\r\n"))
		_ = server.Close()
	}()
	if _, err := handshakeHTTPConnect(client, "user", "wrong", "example.com:443"); err == nil || !strings.Contains(err.Error(), "407") {
		t.Fatalf("err=%v", err)
	}
}

func TestHandshakeSOCKS5RejectsBadServerVersion(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	pipeDeadline(t, client)
	pipeDeadline(t, server)
	go func() {
		buf := make([]byte, 8)
		_, _ = server.Read(buf)
		_, _ = server.Write([]byte{4, 0})
		_ = server.Close()
	}()
	if _, err := handshakeSOCKS5(client, "", "", "example.com:443"); err == nil || !strings.Contains(err.Error(), "invalid SOCKS5 method response") {
		t.Fatalf("err=%v", err)
	}
}
