package core

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const passwordRounds = 120_000

// Node is an upstream HTTP CONNECT or SOCKS5 proxy used as an exit.
type Node struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Type      string    `json:"type"`
	Address   string    `json:"address"`
	Username  string    `json:"username,omitempty"`
	Password  string    `json:"password,omitempty"`
	Enabled   bool      `json:"enabled"`
	ExitIP    string    `json:"exit_ip,omitempty"`
	LatencyMS int64     `json:"latency_ms,omitempty"`
	Mbps      float64   `json:"mbps,omitempty"`
	SpeedErr  string    `json:"speed_error,omitempty"`
	CheckedAt time.Time `json:"checked_at,omitempty"`
	LastErr   string    `json:"last_error,omitempty"`
}

// Mapping is a local mixed SOCKS5/HTTP proxy listener on the manager host.
// Every connection through it is forwarded through one of NodeIDs.
type Mapping struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Port      int       `json:"port"`
	Username  string    `json:"username"`
	Password  string    `json:"password"`
	NodeIDs   []string  `json:"node_ids"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"created_at"`
}

// Client is an egress-agent instance that registered itself with the manager.
type Client struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Address      string    `json:"address,omitempty"`
	Arch         string    `json:"arch,omitempty"`
	Mode         string    `json:"mode,omitempty"`
	MappingID    string    `json:"mapping_id,omitempty"`
	Version      string    `json:"version,omitempty"`
	RegisteredAt time.Time `json:"registered_at"`
	LastSeen     time.Time `json:"last_seen"`
}

type State struct {
	AdminUser      string    `json:"admin_user"`
	AdminSalt      string    `json:"admin_salt"`
	AdminHash      string    `json:"admin_hash"`
	AgentToken     string    `json:"agent_token"`
	Nodes          []Node    `json:"nodes"`
	Mappings       []Mapping `json:"mappings"`
	Clients        []Client  `json:"clients"`
	DefaultMapping string    `json:"default_mapping,omitempty"`
	NextNode       uint64    `json:"next_node"`
	NextMapping    uint64    `json:"next_mapping"`
	NextClient     uint64    `json:"next_client"`
}

type Store struct {
	mu   sync.RWMutex
	path string
	data State
}

func OpenStore(path, user, password string) (*Store, error) {
	s := &Store{path: path}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &s.data); err != nil {
			return nil, fmt.Errorf("read state: %w", err)
		}
		if s.data.AdminHash == "" || s.data.AdminUser == "" {
			return nil, errors.New("stored admin credentials are missing")
		}
		if s.data.Nodes == nil {
			s.data.Nodes = []Node{}
		}
		if s.data.Mappings == nil {
			s.data.Mappings = []Mapping{}
		}
		if s.data.Clients == nil {
			s.data.Clients = []Client{}
		}
		return s, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if user == "" || password == "" {
		return nil, errors.New("EGRESS_ADMIN_USER and EGRESS_ADMIN_PASSWORD_B64 must be set on first start")
	}
	if len(password) < 12 {
		return nil, errors.New("admin password must be at least 12 characters on first start")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	token, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	s.data = State{
		AdminUser:  user,
		AdminSalt:  base64.RawStdEncoding.EncodeToString(salt),
		AdminHash:  derivePassword(password, salt),
		AgentToken: token,
		Nodes:      []Node{},
		Mappings:   []Mapping{},
		Clients:    []Client{},
	}
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) VerifyAdmin(user, password string) bool {
	// Use a fixed salt for unknown users so both branches do comparable work.
	s.mu.RLock()
	salt, err := base64.RawStdEncoding.DecodeString(s.data.AdminSalt)
	expected := s.data.AdminHash
	storedUser := s.data.AdminUser
	s.mu.RUnlock()
	if err != nil {
		return false
	}
	got := derivePassword(password, salt)
	userOK := hmac.Equal([]byte(user), []byte(storedUser))
	passOK := subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
	return userOK && passOK
}

// derivePassword implements PBKDF2-HMAC-SHA256 with a single 32-byte block.
func derivePassword(password string, salt []byte) string {
	mac := hmac.New(sha256.New, []byte(password))
	first := make([]byte, len(salt)+4)
	copy(first, salt)
	first[len(salt)+3] = 1
	_, _ = mac.Write(first)
	u := mac.Sum(nil)
	out := append([]byte(nil), u...)
	for i := 1; i < passwordRounds; i++ {
		mac.Reset()
		_, _ = mac.Write(u)
		u = mac.Sum(nil)
		for j := range out {
			out[j] ^= u[j]
		}
	}
	return base64.RawStdEncoding.EncodeToString(out)
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (s *Store) Snapshot() State {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v := s.data
	v.Nodes = append([]Node(nil), s.data.Nodes...)
	v.Mappings = cloneMappings(s.data.Mappings)
	v.Clients = append([]Client(nil), s.data.Clients...)
	return v
}

func cloneMappings(in []Mapping) []Mapping {
	out := make([]Mapping, len(in))
	for i, m := range in {
		out[i] = m
		out[i].NodeIDs = append([]string(nil), m.NodeIDs...)
	}
	return out
}

func (s *Store) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func ValidateNodeInput(n Node) error {
	if strings.TrimSpace(n.Name) == "" || len(n.Name) > 80 {
		return errors.New("name is required (max 80 characters)")
	}
	if n.Type != "http" && n.Type != "socks5" {
		return errors.New("type must be http or socks5")
	}
	if strings.Contains(n.Address, "://") || strings.ContainsAny(n.Address, " /\\") {
		return errors.New("address must be host:port without scheme or path")
	}
	host, port, err := net.SplitHostPort(n.Address)
	if err != nil || host == "" {
		return errors.New("address must be a valid host:port (IPv6 must use brackets)")
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 {
		return errors.New("port must be between 1 and 65535")
	}
	if strings.ContainsAny(n.Username+n.Password, "\r\n") {
		return errors.New("credentials may not contain line breaks")
	}
	if len(n.Username) > 255 || len(n.Password) > 255 {
		return errors.New("credentials may not exceed 255 bytes")
	}
	return nil
}

func ValidateMappingInput(name string, port int) error {
	if strings.TrimSpace(name) == "" || len(name) > 80 {
		return errors.New("name is required (max 80 characters)")
	}
	if port != 0 && (port < 1024 || port > 65535) {
		return errors.New("mapping port must be between 1024 and 65535 (or 0 to auto-assign)")
	}
	return nil
}

func (s *Store) AddNode(n Node) (Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data.NextNode++
	n.ID = fmt.Sprintf("node-%d", s.data.NextNode)
	n.Enabled = true
	n.ExitIP, n.LatencyMS, n.Mbps, n.SpeedErr, n.CheckedAt, n.LastErr = "", 0, 0, "", time.Time{}, ""
	s.data.Nodes = append(s.data.Nodes, n)
	if err := s.saveLocked(); err != nil {
		s.data.Nodes = s.data.Nodes[:len(s.data.Nodes)-1]
		s.data.NextNode--
		return Node{}, err
	}
	return n, nil
}

func (s *Store) DeleteNode(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.data.Mappings {
		for _, nodeID := range m.NodeIDs {
			if nodeID == id {
				return fmt.Errorf("node is used by mapping %q", m.Name)
			}
		}
	}
	for i := range s.data.Nodes {
		if s.data.Nodes[i].ID == id {
			s.data.Nodes = append(s.data.Nodes[:i], s.data.Nodes[i+1:]...)
			return s.saveLocked()
		}
	}
	return errors.New("node not found")
}

func (s *Store) SetNodeEnabled(id string, enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Nodes {
		if s.data.Nodes[i].ID == id {
			old := s.data.Nodes[i].Enabled
			s.data.Nodes[i].Enabled = enabled
			if err := s.saveLocked(); err != nil {
				s.data.Nodes[i].Enabled = old
				return err
			}
			return nil
		}
	}
	return errors.New("node not found")
}

func (s *Store) UpdateNodeCheck(id, ip string, latencyMS int64, mbps float64, speedErr string, checkErr error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Nodes {
		if s.data.Nodes[i].ID != id {
			continue
		}
		n := &s.data.Nodes[i]
		n.CheckedAt = time.Now().UTC()
		n.ExitIP, n.LatencyMS, n.Mbps = ip, latencyMS, mbps
		n.SpeedErr = speedErr
		n.LastErr = ""
		if checkErr != nil {
			n.LastErr = checkErr.Error()
			n.ExitIP, n.LatencyMS, n.Mbps, n.SpeedErr = "", 0, 0, ""
		}
		return s.saveLocked()
	}
	return errors.New("node not found")
}

func (s *Store) AddMapping(name string, port int, nodeIDs []string) (Mapping, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateMappingInput(name, port); err != nil {
		return Mapping{}, err
	}
	if len(nodeIDs) == 0 {
		return Mapping{}, errors.New("select at least one node")
	}
	seen := map[string]bool{}
	for _, id := range nodeIDs {
		found := false
		for _, n := range s.data.Nodes {
			if n.ID == id && n.Enabled {
				found = true
				break
			}
		}
		if !found {
			return Mapping{}, fmt.Errorf("node %q not found or disabled", id)
		}
		if seen[id] {
			return Mapping{}, errors.New("duplicate node in mapping")
		}
		seen[id] = true
	}
	if port == 0 {
		for candidate := 20000; candidate <= 29999; candidate++ {
			used := false
			for _, m := range s.data.Mappings {
				if m.Port == candidate {
					used = true
					break
				}
			}
			if !used {
				port = candidate
				break
			}
		}
		if port == 0 {
			return Mapping{}, errors.New("no free mapping port between 20000 and 29999")
		}
	}
	for _, m := range s.data.Mappings {
		if m.Port == port {
			return Mapping{}, fmt.Errorf("mapping port %d is already used by %q", port, m.Name)
		}
	}
	password, err := randomToken(18)
	if err != nil {
		return Mapping{}, err
	}
	s.data.NextMapping++
	m := Mapping{
		ID:        fmt.Sprintf("map-%d", s.data.NextMapping),
		Name:      strings.TrimSpace(name),
		Port:      port,
		Username:  fmt.Sprintf("egress-%d", s.data.NextMapping),
		Password:  password,
		NodeIDs:   append([]string(nil), nodeIDs...),
		Enabled:   true,
		CreatedAt: time.Now().UTC(),
	}
	s.data.Mappings = append(s.data.Mappings, m)
	if err := s.saveLocked(); err != nil {
		s.data.Mappings = s.data.Mappings[:len(s.data.Mappings)-1]
		s.data.NextMapping--
		return Mapping{}, err
	}
	return cloneMappings([]Mapping{m})[0], nil
}

func (s *Store) DeleteMapping(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Mappings {
		if s.data.Mappings[i].ID == id {
			s.data.Mappings = append(s.data.Mappings[:i], s.data.Mappings[i+1:]...)
			if s.data.DefaultMapping == id {
				s.data.DefaultMapping = ""
			}
			return s.saveLocked()
		}
	}
	return errors.New("mapping not found")
}

// SetDefaultMapping marks a mapping as the default exit; "" clears the default.
func (s *Store) SetDefaultMapping(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != "" {
		found := false
		for _, m := range s.data.Mappings {
			if m.ID == id {
				found = true
				break
			}
		}
		if !found {
			return errors.New("mapping not found")
		}
	}
	old := s.data.DefaultMapping
	s.data.DefaultMapping = id
	if err := s.saveLocked(); err != nil {
		s.data.DefaultMapping = old
		return err
	}
	return nil
}

// RegisterClient inserts or updates a client identified by its hostname.
func (s *Store) RegisterClient(c Client) (Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	if strings.TrimSpace(c.Name) == "" {
		return Client{}, errors.New("client name is required")
	}
	for i := range s.data.Clients {
		if s.data.Clients[i].Name == c.Name {
			cur := &s.data.Clients[i]
			cur.Address, cur.Arch, cur.Mode, cur.MappingID, cur.Version = c.Address, c.Arch, c.Mode, c.MappingID, c.Version
			cur.LastSeen = now
			if err := s.saveLocked(); err != nil {
				return Client{}, err
			}
			return *cur, nil
		}
	}
	s.data.NextClient++
	c.ID = fmt.Sprintf("client-%d", s.data.NextClient)
	c.RegisteredAt = now
	c.LastSeen = now
	s.data.Clients = append(s.data.Clients, c)
	if err := s.saveLocked(); err != nil {
		s.data.Clients = s.data.Clients[:len(s.data.Clients)-1]
		s.data.NextClient--
		return Client{}, err
	}
	return c, nil
}

func (s *Store) DeleteClient(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Clients {
		if s.data.Clients[i].ID == id {
			s.data.Clients = append(s.data.Clients[:i], s.data.Clients[i+1:]...)
			return s.saveLocked()
		}
	}
	return errors.New("client not found")
}

func (s *Store) SetAgentToken() (string, error) {
	t, err := randomToken(32)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.data.AgentToken
	s.data.AgentToken = t
	if err := s.saveLocked(); err != nil {
		s.data.AgentToken = old
		return "", err
	}
	return t, nil
}

func (s *Store) CheckAgentToken(token string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(s.data.AgentToken)) == 1
}

func (s *Store) ClientMappings() []Mapping {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Mapping, 0, len(s.data.Mappings))
	for _, m := range s.data.Mappings {
		if m.Enabled {
			out = append(out, m)
		}
	}
	return cloneMappings(out)
}

func (s *Store) NodesForMapping(id string) ([]Node, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var mapping *Mapping
	for i := range s.data.Mappings {
		if s.data.Mappings[i].ID == id && s.data.Mappings[i].Enabled {
			mapping = &s.data.Mappings[i]
			break
		}
	}
	if mapping == nil {
		return nil, errors.New("mapping not found or disabled")
	}
	out := make([]Node, 0, len(mapping.NodeIDs))
	for _, id := range mapping.NodeIDs {
		for _, n := range s.data.Nodes {
			if n.ID == id && n.Enabled {
				out = append(out, n)
				break
			}
		}
	}
	if len(out) == 0 {
		return nil, errors.New("mapping has no enabled nodes")
	}
	return out, nil
}

var blockedRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/128"), netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("fc00::/7"), netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("ff00::/8"),
}

// ResolvePublicTarget validates host and returns a pinned public IP:port string.
func ResolvePublicTarget(hostport string) (string, error) {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return "", errors.New("target must be host:port")
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 {
		return "", errors.New("invalid target port")
	}
	if strings.ContainsAny(host, "\r\n /\\") {
		return "", errors.New("invalid target host")
	}
	var chosen netip.Addr
	if ip, parseErr := netip.ParseAddr(strings.Trim(host, "[]")); parseErr == nil {
		chosen = ip.Unmap()
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		ips, lookupErr := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if lookupErr != nil || len(ips) == 0 {
			return "", errors.New("target host could not be resolved")
		}
		for _, ip := range ips {
			if IsBlockedIP(ip) {
				return "", errors.New("private or reserved destinations are blocked")
			}
		}
		chosen = ips[0].Unmap()
	}
	if IsBlockedIP(chosen) {
		return "", errors.New("private or reserved destinations are blocked")
	}
	return net.JoinHostPort(chosen.String(), port), nil
}

func IsBlockedIP(ip netip.Addr) bool {
	if ip.Is4In6() {
		ip = ip.Unmap()
	}
	for _, p := range blockedRanges {
		if p.Contains(ip) {
			return true
		}
	}
	return !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast()
}
