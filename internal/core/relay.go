package core

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type Dialer interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }
func (c *bufferedConn) CloseWrite() error {
	if t, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return t.CloseWrite()
	}
	return nil
}

// BufferedConn wraps a connection whose unread bytes are already in r.
func BufferedConn(c net.Conn, r io.Reader) net.Conn {
	if br, ok := r.(*bufio.Reader); ok {
		return &bufferedConn{Conn: c, reader: br}
	}
	return &bufferedConn{Conn: c, reader: bufio.NewReader(r)}
}

// DialNode connects to target through an upstream HTTP CONNECT or SOCKS5 node.
func DialNode(ctx context.Context, n Node, target string) (net.Conn, error) {
	switch n.Type {
	case "http":
		return DialHTTPConnect(ctx, n.Address, n.Username, n.Password, target)
	case "socks5":
		return DialSOCKS5(ctx, n.Address, n.Username, n.Password, target)
	default:
		return nil, errors.New("unsupported node type")
	}
}

func dialProxyTCP(ctx context.Context, address string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}
	return d.DialContext(ctx, "tcp", address)
}

// DialHTTPConnect opens an HTTP CONNECT tunnel through an upstream proxy.
func DialHTTPConnect(ctx context.Context, address, username, password, target string) (net.Conn, error) {
	c, err := dialProxyTCP(ctx, address)
	if err != nil {
		return nil, err
	}
	return handshakeHTTPConnect(c, username, password, target)
}

func handshakeHTTPConnect(c net.Conn, username, password, target string) (net.Conn, error) {
	fail := func(e error) (net.Conn, error) {
		_ = c.Close()
		return nil, e
	}
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n", target, target); err != nil {
		return fail(err)
	}
	if username != "" {
		auth := base64.StdEncoding.EncodeToString([]byte(username + ":" + password))
		if _, err := fmt.Fprintf(c, "Proxy-Authorization: Basic %s\r\n", auth); err != nil {
			return fail(err)
		}
	}
	if _, err := io.WriteString(c, "Proxy-Connection: Keep-Alive\r\n\r\n"); err != nil {
		return fail(err)
	}
	reader := bufio.NewReader(c)
	tp := textproto.NewReader(reader)
	line, err := tp.ReadLine()
	if err != nil {
		return fail(err)
	}
	parts := strings.SplitN(line, " ", 3)
	if len(parts) < 2 || !strings.HasPrefix(parts[0], "HTTP/") {
		return fail(fmt.Errorf("invalid proxy response %q", line))
	}
	code, err := strconv.Atoi(parts[1])
	if err != nil {
		return fail(fmt.Errorf("invalid proxy status %q", line))
	}
	header, err := tp.ReadMIMEHeader()
	if err != nil {
		return fail(err)
	}
	if code < 200 || code > 299 {
		reason := ""
		if len(parts) == 3 {
			reason = parts[2]
		}
		return fail(fmt.Errorf("HTTP proxy returned %d %s (auth header present: %t)", code, reason, header.Get("Proxy-Authenticate") != ""))
	}
	_ = c.SetDeadline(time.Time{})
	return &bufferedConn{Conn: c, reader: reader}, nil
}

// DialSOCKS5 opens a SOCKS5 CONNECT tunnel with optional RFC 1929 auth.
func DialSOCKS5(ctx context.Context, address, username, password, target string) (net.Conn, error) {
	c, err := dialProxyTCP(ctx, address)
	if err != nil {
		return nil, err
	}
	return handshakeSOCKS5(c, username, password, target)
}

func handshakeSOCKS5(c net.Conn, username, password, target string) (net.Conn, error) {
	fail := func(e error) (net.Conn, error) {
		_ = c.Close()
		return nil, e
	}
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))

	methods := []byte{5, 1, 0}
	if username != "" {
		methods = []byte{5, 2, 0, 2}
	}
	if _, err := c.Write(methods); err != nil {
		return fail(err)
	}
	var reply [2]byte
	if _, err := io.ReadFull(c, reply[:]); err != nil {
		return fail(err)
	}
	if reply[0] != 5 {
		return fail(errors.New("invalid SOCKS5 method response"))
	}
	switch reply[1] {
	case 0:
	case 2:
		if username == "" || len(username) > 255 || len(password) > 255 {
			return fail(errors.New("SOCKS5 credentials are missing or exceed 255 bytes"))
		}
		msg := []byte{1, byte(len(username))}
		msg = append(msg, username...)
		msg = append(msg, byte(len(password)))
		msg = append(msg, password...)
		if _, err := c.Write(msg); err != nil {
			return fail(err)
		}
		var auth [2]byte
		if _, err := io.ReadFull(c, auth[:]); err != nil {
			return fail(err)
		}
		if auth[0] != 1 || auth[1] != 0 {
			return fail(errors.New("SOCKS5 authentication failed"))
		}
	default:
		return fail(errors.New("SOCKS5 proxy has no acceptable authentication method"))
	}

	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return fail(errors.New("invalid target address"))
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 {
		return fail(errors.New("invalid target port"))
	}
	req := []byte{5, 1, 0}
	host = strings.Trim(host, "[]")
	if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
		ip = ip.Unmap()
		if ip.Is4() {
			req = append(req, 1)
			a := ip.As4()
			req = append(req, a[:]...)
		} else {
			req = append(req, 4)
			a := ip.As16()
			req = append(req, a[:]...)
		}
	} else {
		if len(host) > 255 {
			return fail(errors.New("target hostname exceeds 255 bytes"))
		}
		req = append(req, 3, byte(len(host)))
		req = append(req, host...)
	}
	req = append(req, byte(p>>8), byte(p))
	if _, err := c.Write(req); err != nil {
		return fail(err)
	}
	var head [4]byte
	if _, err := io.ReadFull(c, head[:]); err != nil {
		return fail(err)
	}
	if head[0] != 5 {
		return fail(errors.New("invalid SOCKS5 connect response"))
	}
	if head[1] != 0 {
		return fail(fmt.Errorf("SOCKS5 connect failed (code %d)", head[1]))
	}
	var addrLen int
	switch head[3] {
	case 1:
		addrLen = 4
	case 4:
		addrLen = 16
	case 3:
		var l [1]byte
		if _, err := io.ReadFull(c, l[:]); err != nil {
			return fail(err)
		}
		addrLen = int(l[0])
	default:
		return fail(errors.New("invalid SOCKS5 bind address type"))
	}
	if _, err := io.CopyN(io.Discard, c, int64(addrLen+2)); err != nil {
		return fail(err)
	}
	_ = c.SetDeadline(time.Time{})
	return c, nil
}

// RelayDuplex copies data in both directions, propagating half-closes.
func RelayDuplex(a, b net.Conn) {
	done := make(chan struct{}, 2)
	copyHalf := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		done <- struct{}{}
	}
	go copyHalf(b, a)
	go copyHalf(a, b)
	<-done
	<-done
}

// TestNode checks the observed exit IP, TCP/TLS latency and a bounded download speed.
func TestNode(ctx context.Context, n Node) (ip string, latencyMS int64, mbps float64, speedErr string, err error) {
	if err = ValidateNodeInput(n); err != nil {
		return
	}
	transport := &http.Transport{
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		ResponseHeaderTimeout: 10 * time.Second,
		IdleConnTimeout:       5 * time.Second,
	}
	if n.Type == "http" {
		proxyURL, parseErr := url.Parse("http://" + n.Address)
		if parseErr != nil {
			err = parseErr
			return
		}
		if n.Username != "" {
			proxyURL.User = url.UserPassword(n.Username, n.Password)
		}
		transport.Proxy = http.ProxyURL(proxyURL)
	} else {
		transport.DialContext = func(dialCtx context.Context, network, addr string) (net.Conn, error) {
			return DialSOCKS5(dialCtx, n.Address, n.Username, n.Password, addr)
		}
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 12 * time.Second}

	started := time.Now()
	ip, err = fetchText(ctx, client, "https://api.ipify.org", 128)
	if err != nil {
		return "", 0, 0, "", err
	}
	if parsed, parseErr := netip.ParseAddr(ip); parseErr != nil || !parsed.IsValid() {
		err = errors.New("IP check service returned an invalid address")
		return
	}
	latencyMS = time.Since(started).Milliseconds()

	speedCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	speedClient := &http.Client{Transport: transport, Timeout: 20 * time.Second}
	speedStart := time.Now()
	req, reqErr := http.NewRequestWithContext(speedCtx, http.MethodGet, "https://speed.cloudflare.com/__down?bytes=1048576", nil)
	if reqErr != nil {
		speedErr = reqErr.Error()
		return
	}
	resp, getErr := speedClient.Do(req)
	if getErr != nil {
		speedErr = getErr.Error()
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		speedErr = fmt.Sprintf("speed test returned HTTP %d", resp.StatusCode)
		return
	}
	nbytes, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		speedErr = readErr.Error()
		return
	}
	seconds := time.Since(speedStart).Seconds()
	if seconds > 0 && nbytes > 0 {
		mbps = float64(nbytes) * 8 / seconds / 1_000_000
	}
	return ip, latencyMS, mbps, "", nil
}

func fetchText(ctx context.Context, client *http.Client, target string, limit int64) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("upstream check returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}
