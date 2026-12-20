package mapping

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"egressmgr/internal/core"
)

func TestParseBasicAndAuth(t *testing.T) {
	header := "Basic " + base64.StdEncoding.EncodeToString([]byte("alice:s3cret"))
	user, pass, ok := parseBasic(header)
	if !ok || user != "alice" || pass != "s3cret" {
		t.Fatalf("parseBasic = %q %q %v", user, pass, ok)
	}
	if _, _, ok := parseBasic("Bearer abc"); ok {
		t.Fatal("accepted non-basic auth")
	}
	if _, _, ok := parseBasic("Basic !!!!"); ok {
		t.Fatal("accepted invalid base64")
	}
	if !authMatches("alice", "s3cret", "alice", "s3cret") {
		t.Fatal("auth should match")
	}
	if authMatches("alice", "wrong", "alice", "s3cret") || authMatches("bob", "s3cret", "alice", "s3cret") {
		t.Fatal("auth matched wrong credentials")
	}
}

func testListener() *mappingListener {
	return &mappingListener{mapping: core.Mapping{ID: "map-1", Name: "pool", Username: "egress-1", Password: "secret-pass"}}
}

func TestHTTPMappingRequiresAuth(t *testing.T) {
	l := testListener()
	client, server := net.Pipe()
	defer client.Close()
	go l.handle(nil, server)
	_ = client.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.WriteString(client, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(client), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusProxyAuthRequired {
		t.Fatalf("status=%d want 407", resp.StatusCode)
	}
	_ = resp.Body.Close()
}

func TestHTTPMappingRejectsNonConnect(t *testing.T) {
	l := testListener()
	client, server := net.Pipe()
	defer client.Close()
	go l.handle(nil, server)
	_ = client.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.WriteString(client, "GET http://example.com/ HTTP/1.1\r\nHost: example.com\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	line := make([]byte, 0, 64)
	buf := make([]byte, 1)
	for {
		if _, err := client.Read(buf); err != nil {
			t.Fatal(err)
		}
		if buf[0] == '\n' {
			break
		}
		line = append(line, buf[0])
	}
	if string(line) != "HTTP/1.1 405 Method Not Allowed\r" {
		t.Fatalf("status line=%q", line)
	}
}

func TestSOCKS5MappingRequiresUserPassMethod(t *testing.T) {
	l := testListener()
	client, server := net.Pipe()
	defer client.Close()
	go l.handle(nil, server)
	_ = client.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := client.Write([]byte{5, 1, 0}); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, 2)
	if _, err := io.ReadFull(client, reply); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(reply, []byte{5, 0xff}) {
		t.Fatalf("reply=%v", reply)
	}
}

func TestSOCKS5MappingRejectsWrongPassword(t *testing.T) {
	l := testListener()
	client, server := net.Pipe()
	defer client.Close()
	go l.handle(nil, server)
	_ = client.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = client.Write([]byte{5, 1, 2})
	method := make([]byte, 2)
	if _, err := io.ReadFull(client, method); err != nil || !bytes.Equal(method, []byte{5, 2}) {
		t.Fatalf("method=%v err=%v", method, err)
	}
	_, _ = client.Write([]byte{1, 5, 'e', 'g', 'r', 'e', 's', 's', 7, 'w', 'r', 'o', 'n', 'g', 'p', 'w'})
	auth := make([]byte, 2)
	if _, err := io.ReadFull(client, auth); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(auth, []byte{1, 1}) {
		t.Fatalf("auth reply=%v", auth)
	}
}

func TestSOCKS5MappingRejectsUnsupportedCommandAndPrivateTarget(t *testing.T) {
	cases := []struct {
		name    string
		request []byte
		code    byte
	}{
		{"bind command", []byte{5, 2, 0, 1, 8, 8, 8, 8, 0, 80}, 7},
		{"private target", []byte{5, 1, 0, 1, 127, 0, 0, 1, 0, 80}, 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := testListener()
			client, server := net.Pipe()
			defer client.Close()
			go l.handle(nil, server)
			_ = client.SetDeadline(time.Now().Add(3 * time.Second))
			_, _ = client.Write([]byte{5, 1, 2})
			method := make([]byte, 2)
			if _, err := io.ReadFull(client, method); err != nil {
				t.Fatal(err)
			}
			_, _ = client.Write([]byte{1, 8, 'e', 'g', 'r', 'e', 's', 's', '-', '1', 11, 's', 'e', 'c', 'r', 'e', 't', '-', 'p', 'a', 's', 's'})
			auth := make([]byte, 2)
			if _, err := io.ReadFull(client, auth); err != nil || !bytes.Equal(auth, []byte{1, 0}) {
				t.Fatalf("auth=%v err=%v", auth, err)
			}
			if _, err := client.Write(tc.request); err != nil {
				t.Fatal(err)
			}
			reply := make([]byte, 10)
			if _, err := io.ReadFull(client, reply); err != nil {
				t.Fatal(err)
			}
			if reply[1] != tc.code {
				t.Fatalf("reply code=%d want %d", reply[1], tc.code)
			}
		})
	}
}

type fakeListener struct {
	closed chan struct{}
	once   sync.Once
}

func (f *fakeListener) Accept() (net.Conn, error) { <-f.closed; return nil, net.ErrClosed }
func (f *fakeListener) Close() error              { f.once.Do(func() { close(f.closed) }); return nil }
func (f *fakeListener) Addr() net.Addr            { return &net.TCPAddr{} }

func TestListenerCloseTerminatesActiveConnections(t *testing.T) {
	fl := &fakeListener{closed: make(chan struct{})}
	l := &mappingListener{mapping: core.Mapping{ID: "map-1"}, ln: fl, conns: make(map[net.Conn]struct{})}
	client, server := net.Pipe()
	defer client.Close()
	if !l.track(server) {
		t.Fatal("track should succeed before close")
	}
	l.close()
	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := client.Read(make([]byte, 1)); err == nil {
		t.Fatal("active connection should be closed with the mapping")
	}
	if l.track(server) {
		t.Fatal("new connection should be rejected after close")
	}
}
