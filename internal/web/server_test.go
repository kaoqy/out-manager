package web

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"egressmgr/internal/core"
)

func newTestServer(t *testing.T) (*Server, *core.Store) {
	t.Helper()
	t.Setenv("EGRESS_PUBLIC_URL", "")
	t.Setenv("EGRESS_MAPPING_HOST", "")
	t.Setenv("EGRESS_MAP_BIND", "127.0.0.1")
	t.Setenv("EGRESS_ALLOW_INSECURE", "")
	t.Setenv("EGRESS_AGENT_AMD64", "")
	t.Setenv("EGRESS_AGENT_ARM64", "")
	store, err := core.OpenStore(filepath.Join(t.TempDir(), "state.json"), "admin", "long-test-password")
	if err != nil {
		t.Fatal(err)
	}
	s := New(store)
	s.internalIP = ""
	t.Cleanup(s.Close)
	return s, store
}

func doRequest(t *testing.T, s *Server, method, path, body string, cookie *http.Cookie, origin bool) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, "http://internal:8080"+path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if origin {
		base := s.expectedBase(req)
		req.Header.Set("Origin", base)
	}
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, req)
	return rr
}

func login(t *testing.T, s *Server) *http.Cookie {
	t.Helper()
	rr := doRequest(t, s, http.MethodPost, "/api/login", `{"username":"admin","password":"long-test-password"}`, nil, true)
	if rr.Code != http.StatusOK {
		t.Fatalf("login status=%d body=%s", rr.Code, rr.Body.String())
	}
	cookies := rr.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Name != "egress_session" || !cookies[0].HttpOnly {
		t.Fatalf("expected HttpOnly session cookie, got %+v", cookies)
	}
	return cookies[0]
}

func TestAdminRouteRequiresSession(t *testing.T) {
	s, _ := newTestServer(t)
	rr := doRequest(t, s, http.MethodGet, "/api/admin/summary", "", nil, false)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d", rr.Code)
	}
}

func TestLoginRequiresSameOrigin(t *testing.T) {
	s, _ := newTestServer(t)
	rr := doRequest(t, s, http.MethodPost, "/api/login", `{"username":"admin","password":"long-test-password"}`, nil, false)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status=%d", rr.Code)
	}
}

func TestLoginBehindHTTPSProxyAndCredentialHiding(t *testing.T) {
	s, store := newTestServer(t)
	s.publicURL = "https://panel.example.com"
	if _, err := store.AddNode(core.Node{Name: "node", Type: "socks5", Address: "proxy.example:1080", Username: "secret-user", Password: "secret-pass"}); err != nil {
		t.Fatal(err)
	}
	rr := doRequest(t, s, http.MethodPost, "/api/login", `{"username":"admin","password":"wrong-password"}`, nil, true)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password status=%d", rr.Code)
	}
	cookie := login(t, s)
	if !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie not secure/strict: %+v", cookie)
	}
	rr = doRequest(t, s, http.MethodGet, "/api/admin/summary", "", cookie, false)
	if rr.Code != http.StatusOK {
		t.Fatalf("summary status=%d", rr.Code)
	}
	if strings.Contains(rr.Body.String(), "secret-user") || strings.Contains(rr.Body.String(), "secret-pass") {
		t.Fatal("upstream credentials leaked in summary")
	}
	rr = doRequest(t, s, http.MethodGet, "/api/admin/nodes", "", cookie, false)
	if strings.Contains(rr.Body.String(), "secret-pass") || strings.Contains(rr.Body.String(), "secret-user") {
		t.Fatal("upstream credentials leaked in node list")
	}
}

func TestSameOriginCanonicalDefaultPorts(t *testing.T) {
	s, _ := newTestServer(t)
	s.publicURL = "https://panel.example.com:443"
	req := httptest.NewRequest(http.MethodPost, "http://internal:8080/api/login", strings.NewReader("{}"))
	req.Header.Set("Origin", "https://panel.example.com")
	if !s.sameOrigin(req) {
		t.Fatal("default HTTPS port should match browser Origin")
	}
	req.Header.Set("Origin", "https://panel.example.com:8443")
	if s.sameOrigin(req) {
		t.Fatal("different port should not match")
	}
	s.publicURL = "http://panel.example.com:80"
	req.Header.Set("Origin", "http://panel.example.com")
	if !s.sameOrigin(req) {
		t.Fatal("default HTTP port should match browser Origin")
	}
	req.Header.Set("Origin", "http://panel.example.com:8080")
	if s.sameOrigin(req) {
		t.Fatal("different HTTP port should not match")
	}
}

func TestNodeAdminWritesRequireOrigin(t *testing.T) {
	s, _ := newTestServer(t)
	s.publicURL = "https://panel.example.com"
	cookie := login(t, s)
	rr := doRequest(t, s, http.MethodPost, "/api/admin/nodes", `{"name":"n","type":"http","address":"proxy.example:8080"}`, cookie, false)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("missing origin status=%d", rr.Code)
	}
	rr = doRequest(t, s, http.MethodPost, "/api/admin/nodes", `{"name":"n","type":"http","address":"proxy.example:8080"}`, cookie, true)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create node status=%d body=%s", rr.Code, rr.Body.String())
	}
	rr = doRequest(t, s, http.MethodPost, "/api/admin/nodes", `{"name":"bad","type":"http","address":"proxy.example:8080","unknown":true}`, cookie, true)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("unknown JSON field status=%d", rr.Code)
	}
}

func TestMappingLifecycle(t *testing.T) {
	s, _ := newTestServer(t)
	s.publicURL = "https://panel.example.com"
	cookie := login(t, s)

	rr := doRequest(t, s, http.MethodPost, "/api/admin/nodes", `{"name":"exit-1","type":"http","address":"proxy.example:8080"}`, cookie, true)
	if rr.Code != http.StatusCreated {
		t.Fatalf("add node status=%d body=%s", rr.Code, rr.Body.String())
	}
	var node core.Node
	if err := json.Unmarshal(rr.Body.Bytes(), &node); err != nil {
		t.Fatal(err)
	}

	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()
	body := fmt.Sprintf(`{"name":"pool","port":%d,"node_ids":[%q]}`, port, node.ID)
	rr = doRequest(t, s, http.MethodPost, "/api/admin/mappings", body, cookie, true)
	if rr.Code != http.StatusCreated {
		t.Fatalf("add mapping status=%d body=%s", rr.Code, rr.Body.String())
	}
	var mp core.Mapping
	if err := json.Unmarshal(rr.Body.Bytes(), &mp); err != nil {
		t.Fatal(err)
	}
	if mp.ID == "" || mp.Username == "" || mp.Password == "" {
		t.Fatalf("mapping missing generated values: %+v", mp)
	}

	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		t.Fatalf("mapping listener not reachable: %v", err)
	}
	_ = conn.Close()

	// Node used by a mapping cannot be deleted.
	rr = doRequest(t, s, http.MethodDelete, "/api/admin/nodes?id="+node.ID, "", cookie, true)
	if rr.Code != http.StatusConflict {
		t.Fatalf("delete referenced node status=%d", rr.Code)
	}

	// Client mapping discovery requires the bearer token and returns the endpoint + per-mapping auth.
	rr = doRequest(t, s, http.MethodGet, "/api/client/mappings", "", nil, false)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauth client mappings status=%d", rr.Code)
	}
	token := s.store.Snapshot().AgentToken
	req := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/client/mappings", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rr = httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("client mappings status=%d body=%s", rr.Code, rr.Body.String())
	}
	var clientMaps []map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &clientMaps); err != nil {
		t.Fatal(err)
	}
	if len(clientMaps) != 1 || clientMaps[0]["port"].(float64) != float64(port) || clientMaps[0]["host"] != "panel.example.com" || clientMaps[0]["password"] != mp.Password {
		t.Fatalf("unexpected client mappings: %+v", clientMaps)
	}

	rr = doRequest(t, s, http.MethodDelete, "/api/admin/mappings?id="+mp.ID, "", cookie, true)
	if rr.Code != http.StatusOK {
		t.Fatalf("delete mapping status=%d body=%s", rr.Code, rr.Body.String())
	}
	rr = doRequest(t, s, http.MethodDelete, "/api/admin/nodes?id="+node.ID, "", cookie, true)
	if rr.Code != http.StatusOK {
		t.Fatalf("delete node after mapping status=%d body=%s", rr.Code, rr.Body.String())
	}
}

func TestTokenCommandAndInsecureOptIn(t *testing.T) {
	s, _ := newTestServer(t)
	s.publicURL = "https://panel.example.com"
	cookie := login(t, s)
	rr := doRequest(t, s, http.MethodGet, "/api/admin/token", "", cookie, false)
	if rr.Code != http.StatusOK {
		t.Fatalf("token status=%d", rr.Code)
	}
	var result map[string]string
	if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result["install_command"], "https://panel.example.com/install-agent.sh") || !strings.Contains(result["install_command"], "--token") {
		t.Fatalf("unexpected command: %q", result["install_command"])
	}
	if strings.Contains(result["install_command"], "--allow-insecure") {
		t.Fatalf("https command should not allow insecure: %q", result["install_command"])
	}

	// Without a configured public HTTPS URL, plain HTTP is refused unless opted in.
	s.publicURL = ""
	t.Setenv("EGRESS_ALLOW_INSECURE", "")
	rr = doRequest(t, s, http.MethodGet, "/api/admin/token", "", cookie, false)
	if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["install_command"] != "" {
		t.Fatalf("plain HTTP command generated without opt-in: %q", result["install_command"])
	}
	t.Setenv("EGRESS_ALLOW_INSECURE", "1")
	rr = doRequest(t, s, http.MethodGet, "/api/admin/token", "", cookie, false)
	if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result["install_command"], "--allow-insecure") || !strings.Contains(result["install_command"], "http://internal:8080/install-agent.sh") {
		t.Fatalf("insecure opt-in command wrong: %q", result["install_command"])
	}
}

func TestAgentDownloadRequiresBearer(t *testing.T) {
	s, store := newTestServer(t)
	path := filepath.Join(t.TempDir(), "agent")
	if err := os.WriteFile(path, []byte("fake binary"), 0700); err != nil {
		t.Fatal(err)
	}
	s.agentPaths["amd64"] = path
	token := store.Snapshot().AgentToken

	rr := doRequest(t, s, http.MethodGet, "/download/egress-agent-linux-amd64", "", nil, false)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauth download status=%d", rr.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "http://internal:8080/download/egress-agent-linux-amd64", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rr = httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || rr.Body.String() != "fake binary" {
		t.Fatalf("download status=%d body=%q", rr.Code, rr.Body.String())
	}
}

func TestIndexAndSecurityHeaders(t *testing.T) {
	s, _ := newTestServer(t)
	rr := doRequest(t, s, http.MethodGet, "/", "", nil, false)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "出口控制台") {
		t.Fatalf("index status=%d", rr.Code)
	}
	if !strings.Contains(rr.Header().Get("Content-Security-Policy"), "default-src 'self'") {
		t.Fatalf("missing CSP: %q", rr.Header().Get("Content-Security-Policy"))
	}
	if rr.Header().Get("X-Frame-Options") != "DENY" || rr.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("missing security headers")
	}
	rr = doRequest(t, s, http.MethodGet, "/static/app.js", "", nil, false)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "api/admin/summary") {
		t.Fatalf("static app.js status=%d", rr.Code)
	}
	rr = doRequest(t, s, http.MethodGet, "/install-agent.sh", "", nil, false)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "--allow-insecure") {
		t.Fatalf("installer status=%d", rr.Code)
	}
}
