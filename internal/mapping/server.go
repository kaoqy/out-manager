// Package mapping runs the local mixed SOCKS5 / HTTP CONNECT endpoints on the
// manager host. Each mapping listens on its own port and forwards connections
// through one of its upstream nodes.
package mapping

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"egressmgr/internal/core"
)

type Manager struct {
	store     *core.Store
	bindHost  string
	mu        sync.Mutex
	listeners map[string]*mappingListener
}

type mappingListener struct {
	mapping core.Mapping
	ln      net.Listener
	counter atomic.Uint64
	mu      sync.Mutex
	conns   map[net.Conn]struct{}
	closed  bool
}

func NewManager(store *core.Store, bindHost string) *Manager {
	return &Manager{store: store, bindHost: bindHost, listeners: make(map[string]*mappingListener)}
}

// Sync starts all enabled mappings that do not yet have a listener. Errors are
// logged per mapping so one bad port does not prevent others from serving.
func (m *Manager) Sync() {
	for _, mp := range m.store.Snapshot().Mappings {
		if !mp.Enabled {
			continue
		}
		if err := m.Start(mp); err != nil {
			log.Printf("mapping %s (%s) failed to listen on port %d: %v", mp.ID, mp.Name, mp.Port, err)
		}
	}
}

func (m *Manager) Start(mp core.Mapping) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.listeners[mp.ID]; ok {
		return nil
	}
	addr := net.JoinHostPort(m.bindHost, strconv.Itoa(mp.Port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	l := &mappingListener{mapping: mp, ln: ln, conns: make(map[net.Conn]struct{})}
	m.listeners[mp.ID] = l
	log.Printf("mapping %s (%s) listening on %s", mp.ID, mp.Name, ln.Addr())
	go l.serve(m.store)
	return nil
}

func (m *Manager) Stop(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if l, ok := m.listeners[id]; ok {
		l.close()
		delete(m.listeners, id)
	}
}

// close stops accepting new connections and closes established ones so deleting
// or stopping a mapping immediately revokes access through it.
func (l *mappingListener) close() {
	l.mu.Lock()
	l.closed = true
	active := make([]net.Conn, 0, len(l.conns))
	for c := range l.conns {
		active = append(active, c)
	}
	l.mu.Unlock()
	_ = l.ln.Close()
	for _, c := range active {
		_ = c.Close()
	}
}

func (l *mappingListener) track(c net.Conn) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return false
	}
	l.conns[c] = struct{}{}
	return true
}

func (l *mappingListener) untrack(c net.Conn) {
	l.mu.Lock()
	delete(l.conns, c)
	l.mu.Unlock()
}

func (m *Manager) Close() {
	m.mu.Lock()
	ids := make([]string, 0, len(m.listeners))
	for id := range m.listeners {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.Stop(id)
	}
}

func (l *mappingListener) serve(store *core.Store) {
	for {
		conn, err := l.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			log.Printf("mapping %s accept error: %v", l.mapping.ID, err)
			return
		}
		// Mappings only accept internal (loopback / private) clients.
		if !allowedRemote(conn.RemoteAddr()) {
			_ = conn.Close()
			continue
		}
		if !l.track(conn) {
			_ = conn.Close()
			continue
		}
		go func() {
			defer l.untrack(conn)
			l.handle(store, conn)
		}()
	}
}

// allowedRemote reports whether a mapping listener may serve this peer:
// loopback and private (LAN) addresses only.
func allowedRemote(addr net.Addr) bool {
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate()
}

func (l *mappingListener) handle(store *core.Store, conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	br := bufio.NewReader(conn)
	first, err := br.Peek(1)
	if err != nil {
		return
	}
	if first[0] == 5 {
		l.serveSOCKS5(store, conn, br)
	} else {
		l.serveHTTP(store, conn, br)
	}
}

func (l *mappingListener) openUpstream(store *core.Store, target string) (net.Conn, error) {
	pinned, err := core.ResolvePublicTarget(target)
	if err != nil {
		return nil, err
	}
	nodes, err := store.NodesForMapping(l.mapping.ID)
	if err != nil {
		return nil, err
	}
	start := int(l.counter.Add(1)-1) % len(nodes)
	var lastErr error
	for i := range nodes {
		n := nodes[(start+i)%len(nodes)]
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		upstream, err := core.DialNode(ctx, n, pinned)
		cancel()
		if err == nil {
			return upstream, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("all mapped exits failed: %w", lastErr)
}

func authMatches(gotUser, gotPass, wantUser, wantPass string) bool {
	userOK := subtle.ConstantTimeCompare([]byte(gotUser), []byte(wantUser)) == 1
	passOK := subtle.ConstantTimeCompare([]byte(gotPass), []byte(wantPass)) == 1
	return userOK && passOK
}

// serveHTTP handles HTTP CONNECT requests with Basic proxy authentication.
func (l *mappingListener) serveHTTP(store *core.Store, conn net.Conn, br *bufio.Reader) {
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	if req.Body != nil {
		_ = req.Body.Close()
	}
	if req.Method != http.MethodConnect {
		_, _ = io.WriteString(conn, "HTTP/1.1 405 Method Not Allowed\r\nAllow: CONNECT\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		return
	}
	user, pass, ok := parseBasic(req.Header.Get("Proxy-Authorization"))
	if !ok || !authMatches(user, pass, l.mapping.Username, l.mapping.Password) {
		_, _ = io.WriteString(conn, "HTTP/1.1 407 Proxy Authentication Required\r\nProxy-Authenticate: Basic realm=\"egress-mapping\"\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		return
	}
	target := req.Host
	upstream, err := l.openUpstream(store, target)
	if err != nil {
		log.Printf("mapping %s http %s: %v", l.mapping.ID, target, err)
		_, _ = io.WriteString(conn, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		return
	}
	defer upstream.Close()
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})
	client := core.BufferedConn(conn, br)
	core.RelayDuplex(client, upstream)
}

func parseBasic(header string) (user, pass string, ok bool) {
	const prefix = "Basic "
	if len(header) <= len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return "", "", false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(header[len(prefix):]))
	if err != nil {
		return "", "", false
	}
	user, pass, ok = strings.Cut(string(raw), ":")
	return user, pass, ok
}

func writeSOCKSReply(conn net.Conn, code byte) {
	_, _ = conn.Write([]byte{5, code, 0, 1, 0, 0, 0, 0, 0, 0})
}

// serveSOCKS5 handles SOCKS5 CONNECT with RFC 1929 username/password auth.
func (l *mappingListener) serveSOCKS5(store *core.Store, conn net.Conn, br *bufio.Reader) {
	var greeting [2]byte
	if _, err := io.ReadFull(br, greeting[:]); err != nil || greeting[0] != 5 {
		return
	}
	methods := make([]byte, int(greeting[1]))
	if _, err := io.ReadFull(br, methods); err != nil {
		return
	}
	hasUserPass := false
	for _, m := range methods {
		if m == 2 {
			hasUserPass = true
		}
	}
	if !hasUserPass {
		_, _ = conn.Write([]byte{5, 0xff})
		return
	}
	if _, err := conn.Write([]byte{5, 2}); err != nil {
		return
	}

	var authHead [2]byte
	if _, err := io.ReadFull(br, authHead[:]); err != nil || authHead[0] != 1 {
		return
	}
	userRaw := make([]byte, int(authHead[1]))
	if _, err := io.ReadFull(br, userRaw); err != nil {
		return
	}
	var passLen [1]byte
	if _, err := io.ReadFull(br, passLen[:]); err != nil {
		return
	}
	passRaw := make([]byte, int(passLen[0]))
	if _, err := io.ReadFull(br, passRaw); err != nil {
		return
	}
	if !authMatches(string(userRaw), string(passRaw), l.mapping.Username, l.mapping.Password) {
		_, _ = conn.Write([]byte{1, 1})
		return
	}
	if _, err := conn.Write([]byte{1, 0}); err != nil {
		return
	}

	var req [4]byte
	if _, err := io.ReadFull(br, req[:]); err != nil || req[0] != 5 {
		return
	}
	if req[1] != 1 {
		writeSOCKSReply(conn, 7)
		return
	}
	var host string
	switch req[3] {
	case 1:
		var raw [4]byte
		if _, err := io.ReadFull(br, raw[:]); err != nil {
			return
		}
		host = netip.AddrFrom4(raw).String()
	case 4:
		var raw [16]byte
		if _, err := io.ReadFull(br, raw[:]); err != nil {
			return
		}
		host = netip.AddrFrom16(raw).String()
	case 3:
		var l [1]byte
		if _, err := io.ReadFull(br, l[:]); err != nil {
			return
		}
		raw := make([]byte, int(l[0]))
		if _, err := io.ReadFull(br, raw); err != nil {
			return
		}
		host = string(raw)
	default:
		writeSOCKSReply(conn, 8)
		return
	}
	var portRaw [2]byte
	if _, err := io.ReadFull(br, portRaw[:]); err != nil {
		return
	}
	port := int(portRaw[0])<<8 | int(portRaw[1])
	target := net.JoinHostPort(host, strconv.Itoa(port))
	upstream, err := l.openUpstream(store, target)
	if err != nil {
		log.Printf("mapping %s socks5 %s: %v", l.mapping.ID, target, err)
		writeSOCKSReply(conn, 5)
		return
	}
	defer upstream.Close()
	writeSOCKSReply(conn, 0)
	_ = conn.SetDeadline(time.Time{})
	client := core.BufferedConn(conn, br)
	core.RelayDuplex(client, upstream)
}
