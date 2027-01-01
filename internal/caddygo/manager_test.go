package caddygo

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/libdns/alidns"
	"github.com/libdns/cloudflare"
	"github.com/libdns/libdns"
)

func testManager(t *testing.T) *manager {
	t.Helper()
	t.Setenv("CADDYGO_SKIP_CADDY", "1")
	t.Setenv("CADDYGO_LEGACY_DATA", "")
	t.Setenv("CADDYGO_CERT_STORAGE", "")
	t.Setenv("CADDYGO_SETUP_TOKEN", "")
	t.Setenv("CADDYGO_SECURE_COOKIE", "0")
	m, err := newManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.db.Close() })
	return m
}
func requestTest(t *testing.T, m *manager, method, path, payload string, cookie *http.Cookie, origin string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(payload))
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		r.AddCookie(cookie)
	}
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	m.handler().ServeHTTP(w, r)
	return w
}
func TestPanelAssets(t *testing.T) {
	m := testManager(t)
	page := requestTest(t, m, "GET", "/", "", nil, "")
	app := requestTest(t, m, "GET", "/app.js", "", nil, "")
	if page.Code != http.StatusOK || app.Code != http.StatusOK ||
		!strings.Contains(page.Body.String(), `src="/app.js" defer`) || app.Body.Len() == 0 {
		t.Fatal("the panel or its script is missing")
	}
	policy := page.Header().Get("Content-Security-Policy")
	if !strings.Contains(policy, "default-src 'self'") || strings.Contains(policy, "'unsafe-inline'") ||
		strings.Contains(policy, "'unsafe-eval'") || strings.Contains(policy, "'sha256-") {
		t.Fatalf("unexpected panel CSP: %s", policy)
	}
	if w := requestTest(t, m, "GET", "/liquid-glass/glass.js", "", nil, ""); w.Code != http.StatusNotFound {
		t.Fatalf("removed renderer is still served: HTTP %d", w.Code)
	}
}

func TestOccupiedPanelPortReturnsFailure(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	t.Setenv("CADDYGO_HOST", "127.0.0.1")
	t.Setenv("CADDYGO_PORT", fmt.Sprint(listener.Addr().(*net.TCPAddr).Port))
	if err := Run("0.0.1"); err == nil || !strings.Contains(err.Error(), "管理面板监听失败") {
		t.Fatalf("occupied port must fail: %v", err)
	}
}

func TestTrustedClientIPConfiguration(t *testing.T) {
	for _, invalid := range []string{"0.0.0.0/0", "::/0", "garbage", "::ffff:192.0.2.1"} {
		if _, err := parseTrustedProxies(invalid); err == nil {
			t.Fatalf("accepted %s", invalid)
		}
	}
	t.Setenv("CADDYGO_TRUSTED_PROXIES", "192.0.2.4, 2001:db8::1/32")
	m := testManager(t)
	s := site{ID: "trusted-test", Domain: "test.example.net", Upstream: "127.0.0.1:8000", Protocol: "http", Enabled: true, ListenPort: 8899, ListenScheme: "http", AccessPolicyID: "test"}
	m.accessPolicies = []accessPolicy{{ID: "test", Name: "test", Mode: "deny", Networks: []string{"203.0.113.1"}}}
	config := m.config([]site{s})
	if !strings.Contains(config, "trusted_proxies static 192.0.2.4/32 2001:db8::/32") || !strings.Contains(config, "trusted_proxies_strict") || !strings.Contains(config, "client_ip 203.0.113.1") {
		t.Fatalf("trusted client IP configuration missing: %s", config)
	}
	if _, err := adaptEmbedded([]byte(config)); err != nil {
		t.Fatal(err)
	}
}

func TestCaddyGoConfigurationCompatibility(t *testing.T) {
	t.Setenv("CADDY_MANAGER_HOST", "192.0.2.10")
	t.Setenv("CADDYGO_HOST", "")
	if value := env("HOST", "127.0.0.1"); value != "127.0.0.1" {
		t.Fatalf("explicit new setting not respected: %s", value)
	}
	if err := os.Unsetenv("CADDYGO_HOST"); err != nil {
		t.Fatal(err)
	}
	if value := env("HOST", "127.0.0.1"); value != "192.0.2.10" {
		t.Fatalf("legacy setting lost: %s", value)
	}
	t.Setenv("CADDYGO_HOST", "192.0.2.20")
	if value := env("HOST", "127.0.0.1"); value != "192.0.2.20" {
		t.Fatalf("new setting not preferred: %s", value)
	}
}

func TestAuthStatusVersion(t *testing.T) {
	m := testManager(t)
	m.version = "0.0.1"
	status := requestTest(t, m, "GET", "/api/auth/status", "", nil, "")
	var state struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(status.Body.Bytes(), &state); err != nil || state.Version != m.version {
		t.Fatalf("unexpected application version: %s", status.Body)
	}
}

func TestRemoteSetupWithOptionalToken(t *testing.T) {
	for _, required := range []string{"", "test-only-setup-token"} {
		t.Run(fmt.Sprintf("token_required_%t", required != ""), func(t *testing.T) {
			m := testManager(t)
			t.Setenv("CADDYGO_SETUP_TOKEN", required)
			status := requestTest(t, m, "GET", "/api/auth/status", "", nil, "")
			var state struct {
				SetupRequired      bool `json:"setupRequired"`
				SetupTokenRequired bool `json:"setupTokenRequired"`
			}
			if err := json.Unmarshal(status.Body.Bytes(), &state); err != nil || !state.SetupRequired || state.SetupTokenRequired != (required != "") {
				t.Fatalf("unexpected setup status: %s", status.Body)
			}
			setup := func(token string) int {
				payload, err := json.Marshal(loginInput{Username: "admin", Password: "test-only-password", Confirm: "test-only-password", SetupToken: token})
				if err != nil {
					t.Fatal(err)
				}
				r := httptest.NewRequest("POST", "http://192.0.2.10/api/auth/setup", strings.NewReader(string(payload)))
				r.RemoteAddr = "192.0.2.20:54321"
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Origin", "http://192.0.2.10")
				w := httptest.NewRecorder()
				m.handler().ServeHTTP(w, r)
				return w.Code
			}
			if required != "" && setup("") != http.StatusForbidden {
				t.Fatal("setup accepted without required token")
			}
			if code := setup(required); code != http.StatusCreated {
				t.Fatalf("remote setup failed: HTTP %d", code)
			}
			if code := setup(required); code != http.StatusConflict {
				t.Fatalf("repeated setup: HTTP %d", code)
			}
		})
	}
}

func TestAdministratorAccountChange(t *testing.T) {
	m := testManager(t)
	setup := requestTest(t, m, "POST", "/api/auth/setup", `{"username":"testadmin","password":"original-test-password","confirmPassword":"original-test-password"}`, nil, "")
	if setup.Code != 201 {
		t.Fatalf("setup: %d %s", setup.Code, setup.Body)
	}
	cookie := setup.Result().Cookies()[0]
	other := requestTest(t, m, "POST", "/api/auth/login", `{"username":"testadmin","password":"original-test-password"}`, nil, "")
	if other.Code != 200 {
		t.Fatalf("second login: %d", other.Code)
	}
	otherCookie := other.Result().Cookies()[0]
	payload := `{"username":"renamed","currentPassword":"original-test-password","newPassword":"new-test-password","confirmPassword":"new-test-password"}`
	if w := requestTest(t, m, "PUT", "/api/account", payload, nil, ""); w.Code != 401 {
		t.Fatalf("unauthenticated: %d", w.Code)
	}
	if w := requestTest(t, m, "PUT", "/api/account", payload, cookie, "http://evil.example"); w.Code != 403 {
		t.Fatalf("cross origin: %d", w.Code)
	}
	if w := requestTest(t, m, "PUT", "/api/account", `{"username":"renamed","currentPassword":"wrong"}`, cookie, ""); w.Code != 403 {
		t.Fatalf("wrong password: %d", w.Code)
	}
	if w := requestTest(t, m, "PUT", "/api/account", `{"username":"renamed","currentPassword":"original-test-password","newPassword":"short","confirmPassword":"short"}`, cookie, ""); w.Code != 400 {
		t.Fatalf("bad new password: %d", w.Code)
	}
	changed := requestTest(t, m, "PUT", "/api/account", payload, cookie, "http://localhost")
	if changed.Code != 200 {
		t.Fatalf("change: %d %s", changed.Code, changed.Body)
	}
	newCookie := changed.Result().Cookies()[0]
	for _, expired := range []*http.Cookie{cookie, otherCookie} {
		if w := requestTest(t, m, "GET", "/api/sites", "", expired, ""); w.Code != 401 {
			t.Fatalf("old session: %d", w.Code)
		}
	}
	if w := requestTest(t, m, "GET", "/api/sites", "", newCookie, ""); w.Code != 200 {
		t.Fatalf("new session: %d", w.Code)
	}
	if w := requestTest(t, m, "POST", "/api/auth/login", `{"username":"testadmin","password":"original-test-password"}`, nil, ""); w.Code != 401 {
		t.Fatalf("old credentials: %d", w.Code)
	}
	if w := requestTest(t, m, "PUT", "/api/account", `{"username":"anotheradmin","currentPassword":"new-test-password"}`, newCookie, ""); w.Code != 200 {
		t.Fatalf("username-only change: %d %s", w.Code, w.Body)
	}
	reopened, err := newManager(m.data)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.db.Close()
	if w := requestTest(t, reopened, "POST", "/api/auth/login", `{"username":"anotheradmin","password":"new-test-password"}`, nil, ""); w.Code != 200 {
		t.Fatalf("persisted credentials: %d %s", w.Code, w.Body)
	}
}

func TestManagerAPI(t *testing.T) {
	m := testManager(t)
	setup := requestTest(t, m, "POST", "/api/auth/setup", `{"username":"admin","password":"test-only-password","confirmPassword":"test-only-password"}`, nil, "http://localhost")
	if setup.Code != 201 {
		t.Fatalf("setup: %d %s", setup.Code, setup.Body)
	}
	cookie := setup.Result().Cookies()[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatal("invalid cookie policy")
	}
	if w := requestTest(t, m, "GET", "/api/sites", "", nil, ""); w.Code != 401 {
		t.Fatal("unauthenticated access")
	}
	payload := `{"domain":"*.example.net","upstream":"[::1]:8080","upstreamProtocol":"https","dnsProvider":"cloudflare","enabled":true,"note":"test"}`
	if w := requestTest(t, m, "POST", "/api/sites", payload, cookie, "http://evil.example"); w.Code != 403 {
		t.Fatal("cross-origin request accepted")
	}
	w := requestTest(t, m, "POST", "/api/sites", payload, cookie, "http://localhost")
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s site
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil || s.ID == "" || !s.Enabled || s.DNSProvider != "cloudflare" {
		t.Fatalf("invalid site: %+v %v", s, err)
	}
	if w = requestTest(t, m, "POST", "/api/sites", payload, cookie, ""); w.Code != 409 {
		t.Fatal("duplicate site accepted")
	}
	if w = requestTest(t, m, "POST", "/api/sites", `{"domain":"bad.example.net","upstream":"foo:80\n}","enabled":true}`, cookie, ""); w.Code != 400 {
		t.Fatal("injection accepted")
	}
	if w = requestTest(t, m, "POST", "/api/ddns", `{"provider":"alidns","zone":"example.net","domain":"home.example.net","type":"AAAA","enabled":true}`, cookie, ""); w.Code != 200 {
		t.Fatalf("DDNS create: %s", w.Body)
	}
	if w = requestTest(t, m, "GET", "/api/backup", "", cookie, ""); w.Code != 200 || !strings.Contains(w.Body.String(), "cloudflare") {
		t.Fatal("invalid export")
	}
	reopened, err := newManager(m.data)
	if err == nil {
		defer reopened.db.Close()
	}
	if err != nil || len(reopened.sites) != 1 || len(reopened.jobs) != 1 {
		t.Fatalf("persist failed: %v", err)
	}
	if w = requestTest(t, reopened, "POST", "/api/auth/login", `{"username":"admin","password":"test-only-password"}`, nil, ""); w.Code != 200 {
		t.Fatalf("login: %s", w.Body)
	}
	if w = requestTest(t, m, "PUT", "/api/sites/"+s.ID, `{"domain":"*.example.net","upstream":"127.0.0.1:8080","dnsProvider":"cloudflare","enabled":false}`, cookie, ""); w.Code != 200 || m.sites[0].Enabled {
		t.Fatalf("disable: %s", w.Body)
	}
	if w = requestTest(t, m, "DELETE", "/api/sites/"+s.ID, "", cookie, ""); w.Code != 200 || len(m.sites) != 0 {
		t.Fatalf("delete: %s", w.Body)
	}
	if w = requestTest(t, m, "POST", "/api/auth/logout", "", cookie, ""); w.Code != 200 {
		t.Fatal("logout failed")
	}
	if w = requestTest(t, m, "GET", "/api/sites", "", cookie, ""); w.Code != 401 {
		t.Fatal("logout did not invalidate session")
	}
}
func TestCorruptAuthFailsClosed(t *testing.T) {
	t.Setenv("CADDYGO_SKIP_CADDY", "1")
	t.Setenv("CADDYGO_LEGACY_DATA", "")
	t.Setenv("CADDYGO_CERT_STORAGE", "")
	data := t.TempDir()
	if err := os.WriteFile(filepath.Join(data, "auth.json"), []byte("null"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := newManager(data); err == nil {
		t.Fatal("corrupt legacy auth reopened setup")
	}
}
func TestJSONMigration(t *testing.T) {
	t.Setenv("CADDYGO_SKIP_CADDY", "1")
	t.Setenv("CADDYGO_LEGACY_DATA", "")
	t.Setenv("CADDYGO_CERT_STORAGE", "")
	data := t.TempDir()
	a := account{Username: "admin", Salt: "0123456789abcdef", Algorithm: "scrypt"}
	a.Hash = hex.EncodeToString(a.passwordHash("fixture-password"))
	for name, value := range map[string]any{
		"auth.json":  a,
		"sites.json": []site{{ID: "site-1", Domain: "one.example.net", Upstream: "localhost:8080", Protocol: "http", Enabled: true}},
		"ddns.json":  []ddnsJob{{ID: "job-1", Provider: "cloudflare", Zone: "example.net", Domain: "home.example.net", Type: "A", Enabled: true}},
	} {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(data, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	m, err := newManager(data)
	if err != nil {
		t.Fatal(err)
	}
	defer m.db.Close()
	if m.auth == nil || m.auth.Hash != a.Hash || len(m.sites) != 1 || m.sites[0].port() != 443 || len(m.jobs) != 1 {
		t.Fatal("legacy migration lost data")
	}
	if _, err := os.Stat(filepath.Join(data, "auth.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("legacy file was not archived")
	}
	var version int
	if err = m.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 8 {
		t.Fatal("schema version missing")
	}
	for _, table := range []string{"administrator", "sites", "ddns_jobs"} {
		var count int
		if err = m.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil || count != 1 {
			t.Fatalf("table %s: %v", table, err)
		}
	}
	reopen, err := newManager(data)
	if err != nil {
		t.Fatal(err)
	}
	defer reopen.db.Close()
	if reopen.auth == nil || len(reopen.sites) != 1 || len(reopen.jobs) != 1 {
		t.Fatal("reopen lost migrated data")
	}
}
func TestLegacyPasswords(t *testing.T) {
	for _, a := range []account{{Username: "admin", Salt: "0123456789abcdef", Algorithm: ""}, {Username: "admin", Salt: "0123456789abcdef", Algorithm: "pbkdf2-sha256"}} {
		if len(a.passwordHash("test-only")) != 64 {
			t.Fatal("wrong legacy hash")
		}
	}
}
func TestLoginRateLimit(t *testing.T) {
	m := testManager(t)
	requestTest(t, m, "POST", "/api/auth/setup", `{"username":"admin","password":"test-only-password","confirmPassword":"test-only-password"}`, nil, "")
	for i := 0; i < 8; i++ {
		w := requestTest(t, m, "POST", "/api/auth/login", `{"username":"admin","password":"wrong"}`, nil, "")
		if w.Code != 401 {
			t.Fatalf("attempt %d: %d", i, w.Code)
		}
	}
	if w := requestTest(t, m, "POST", "/api/auth/login", `{"username":"admin","password":"test-only-password"}`, nil, ""); w.Code != 429 {
		t.Fatal("rate limit absent")
	}
}
func TestCaddySyntaxAndRollback(t *testing.T) {
	m := testManager(t)
	m.skip = false
	t.Setenv("CF_API_TOKEN", strings.Repeat("x", 40))
	t.Setenv("ALIYUN_ACCESS_KEY_ID", "test-only")
	t.Setenv("ALIYUN_ACCESS_KEY_SECRET", "test-only")
	t.Setenv("TENCENTCLOUD_SECRET_ID", "test-only")
	t.Setenv("TENCENTCLOUD_SECRET_KEY", "test-only")
	m.loadEngine = func([]byte, bool) error { return errors.New("simulated engine failure") }
	sites := []site{
		{ID: "1", Domain: "*.example.net", Upstream: "localhost:80", Protocol: "http", DNSProvider: "cloudflare", Enabled: true},
		{ID: "2", Domain: "ali.example.org", Upstream: "localhost:80", Protocol: "http", DNSProvider: "alidns", Enabled: true},
		{ID: "3", Domain: "tx.example.com", Upstream: "localhost:80", Protocol: "http", DNSProvider: "tencentcloud", Enabled: true},
	}
	config := caddyConfig(sites, false)
	for _, secret := range []string{"{env.CF_API_TOKEN}", "{env.ALIYUN_ACCESS_KEY_SECRET}", "{env.TENCENTCLOUD_SECRET_KEY}"} {
		if !strings.Contains(config, secret) {
			t.Fatal("missing provider placeholder")
		}
	}
	if strings.Contains(config, "test-only") {
		t.Fatal("credential leaked into configuration")
	}
	if err := m.commitSites(sites); err == nil {
		t.Fatal("reload failure reported success")
	}
	var count int
	if err := m.db.QueryRow("SELECT COUNT(*) FROM sites").Scan(&count); err != nil || count != 0 {
		t.Fatal("failed engine update persisted")
	}
	if len(m.sites) != 0 {
		t.Fatal("failed config became saved")
	}
}

type fakeDNS struct {
	records []libdns.Record
	updates []libdns.Record
	err     error
}

func (p *fakeDNS) GetRecords(context.Context, string) ([]libdns.Record, error) {
	return p.records, p.err
}
func (p *fakeDNS) SetRecords(_ context.Context, _ string, rs []libdns.Record) ([]libdns.Record, error) {
	p.updates = append(p.updates, rs...)
	return rs, p.err
}
func TestDDNSUpdate(t *testing.T) {
	j := ddnsJob{Zone: "example.net", Domain: "home.example.net", Type: "A"}
	ip := netip.MustParseAddr("203.0.113.10")
	original := alidns.DomainRecord{ID: "record-id", Name: "home", Type: "A", Value: "203.0.113.9", TTL: 600}
	p := &fakeDNS{records: []libdns.Record{original}}
	changed, err := updateDNS(context.Background(), p, j, ip)
	if err != nil || !changed || len(p.updates) != 1 {
		t.Fatal("update failed")
	}
	got := p.updates[0].(alidns.DomainRecord)
	if got.ID != original.ID || got.Value != ip.String() || got.TTL != original.TTL {
		t.Fatal("record metadata lost")
	}
	p.records = p.updates
	p.updates = nil
	if changed, err = updateDNS(context.Background(), p, j, ip); changed || err != nil || len(p.updates) != 0 {
		t.Fatal("unchanged record written")
	}
	p.records = append(p.records, original)
	if _, err := updateDNS(context.Background(), p, j, ip); err == nil {
		t.Fatal("ambiguous record updated")
	}
	p.records = nil
	j.Type = "AAAA"
	if changed, err := updateDNS(context.Background(), p, j, netip.MustParseAddr("2001:db8::1")); !changed || err != nil || p.updates[0].RR().Type != "AAAA" || p.updates[0].RR().TTL != 600*time.Second {
		t.Fatal("AAAA creation failed")
	}
	p.err = errors.New("test provider failure")
	if _, err := updateDNS(context.Background(), p, j, ip); err == nil {
		t.Fatal("provider failure hidden")
	}
}

// An HTTP-level DNSPod mock verifies that list errors cannot be treated
// as an absent record and that modifications retain the exact record ID.
type dnsPodTransport func(*http.Request) (*http.Response, error)

func (f dnsPodTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTencentDDNS(t *testing.T) {
	originalTransport := http.DefaultTransport
	defer func() { http.DefaultTransport = originalTransport }()
	modifications := 0
	deny := false
	http.DefaultTransport = dnsPodTransport(func(r *http.Request) (*http.Response, error) {
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		var response string
		switch r.Header.Get("X-TC-Action") {
		case "DescribeRecordList":
			if payload["SubDomain"] != "home" || payload["ErrorOnEmpty"] != "no" || payload["RecordType"] != "AAAA" {
				t.Fatalf("query not targeted: %+v", payload)
			}
			if deny {
				response = `{"Response":{"Error":{"Code":"UnauthorizedOperation","Message":"denied"}}}`
			} else {
				response = `{"Response":{"RecordList":[{"RecordId":123,"Name":"home","Type":"AAAA","Value":"2001:db8::2","TTL":600}]}}`
			}
		case "ModifyRecord":
			if payload["RecordId"] != float64(123) || payload["Value"] != "2001:db8::3" || payload["TTL"] != float64(600) {
				t.Fatalf("invalid modification: %+v", payload)
			}
			modifications++
			response = `{"Response":{"RecordId":123}}`
		default:
			t.Fatalf("unexpected API action %s", r.Header.Get("X-TC-Action"))
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(response)), Header: http.Header{}}, nil
	})
	j := ddnsJob{Provider: "tencentcloud", Zone: "example.net", Domain: "home.example.net", Type: "AAAA"}
	p := &tencentDNS{job: j, secretID: "test-fixture", secretKey: "test-fixture"}
	ip := netip.MustParseAddr("2001:db8::3")
	changed, err := updateDNS(context.Background(), p, j, ip)
	if err != nil || !changed || modifications != 1 {
		t.Fatalf("update failed: %v", err)
	}
	deny = true
	if _, err := updateDNS(context.Background(), p, j, ip); err == nil || modifications != 1 {
		t.Fatal("list failure caused DNS mutation")
	}
}

func TestListenerGrouping(t *testing.T) {
	m := testManager(t)
	requestTest(t, m, "POST", "/api/auth/setup", `{"username":"admin","password":"test-only-password","confirmPassword":"test-only-password"}`, nil, "")
	login := requestTest(t, m, "POST", "/api/auth/login", `{"username":"admin","password":"test-only-password"}`, nil, "")
	cookie := login.Result().Cookies()[0]
	for _, payload := range []string{
		`{"domain":"one.example.net","listenScheme":"https","listenPort":8899,"upstream":"localhost:8080"}`,
		`{"domain":"two.example.net","listenScheme":"https","listenPort":8899,"upstream":"localhost:8081"}`,
		`{"domain":"one.example.net","listenScheme":"http","listenPort":8888,"upstream":"localhost:8082"}`,
	} {
		resp := requestTest(t, m, "POST", "/api/sites", payload, cookie, "")
		if resp.Code != 201 {
			t.Fatalf("create: %s", resp.Body)
		}
	}
	if x := requestTest(t, m, "POST", "/api/sites", `{"domain":"one.example.net","listenScheme":"http","listenPort":8899,"upstream":"localhost:8083"}`, cookie, ""); x.Code != 409 {
		t.Fatalf("duplicate route: %d", x.Code)
	}
	if x := requestTest(t, m, "POST", "/api/sites", `{"domain":"three.example.net","listenScheme":"http","listenPort":8899,"upstream":"localhost:8083"}`, cookie, ""); x.Code != 400 {
		t.Fatalf("mixed protocol: %d", x.Code)
	}
	w := requestTest(t, m, "PUT", "/api/listeners/8899", `{"port":9443}`, cookie, "")
	if w.Code != 200 || m.sites[0].port() != 9443 || m.sites[1].port() != 9443 || m.sites[2].port() != 8888 {
		t.Fatalf("listener migration: %s", w.Body)
	}
	w = requestTest(t, m, "PUT", "/api/listeners/9443", `{"enabled":false}`, cookie, "")
	if w.Code != 200 || !m.sites[0].Enabled || !m.sites[1].Enabled || !m.sites[2].Enabled || m.listenerEnabled(9443) || activeSites(m.sites, m.listeners)[0].Enabled {
		t.Fatalf("listener toggle: %s", w.Body)
	}
}

func TestEmbeddedConfig(t *testing.T) {
	m := testManager(t)
	m.preview = true
	sites := []site{
		{ID: "1", Domain: "one.localhost", Upstream: "localhost:18001", Protocol: "http", Enabled: true, ListenPort: 18443, ListenScheme: "https"},
		{ID: "2", Domain: "two.localhost", Upstream: "localhost:18002", Protocol: "http", Enabled: true, ListenPort: 18443, ListenScheme: "https"},
	}
	raw, err := adaptEmbedded([]byte(m.config(sites)))
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{`127.0.0.1:18443`, `http_redirect`, `one.localhost`, `two.localhost`, `localhost:18001`, `localhost:18002`} {
		if !strings.Contains(string(raw), fragment) {
			t.Fatalf("missing %s in %s", fragment, raw)
		}
	}
}

func TestExplicitHTTPSListenerPort(t *testing.T) {
	m := testManager(t)
	m.skip = false
	m.requests = []certificateRequest{{Domain: "*.example.net", Provider: "tencentcloud", Enabled: true}}
	s := site{ID: "proxy", Domain: "x1.example.net", ListenPort: 8888, ListenScheme: "https", Upstream: "127.0.0.1:7080", Protocol: "http", Enabled: true}
	calls := 0
	m.loadEngine = func(payload []byte, force bool) error {
		calls++
		for _, required := range []string{`"disable_redirects":true`, `"http_redirect"`, `":8888"`, `"skip_certificates":["x1.example.net"]`, `"automate":["*.example.net"]`} {
			if !strings.Contains(string(payload), required) {
				t.Fatalf("missing %s in first engine configuration", required)
			}
		}
		return nil
	}
	if err := m.commitSites([]site{s}); err != nil || calls != 1 || len(m.sites) != 1 {
		t.Fatalf("explicit HTTPS listener: %v, calls=%d", err, calls)
	}

	explicit := site{ID: "http", Domain: "other.example.net", ListenPort: 80, ListenScheme: "http", Upstream: "127.0.0.1:7080", Protocol: "http", Enabled: true}
	for _, tc := range []struct{ bind, message string }{
		{"listen tcp :80: bind: address already in use", "TCP 端口 80 已被占用"},
		{"listen tcp 127.0.0.1:8888: bind: permission denied", "无权监听 TCP 端口 8888"},
		{"listen udp [::]:8888: bind: address already in use", "UDP 端口 8888 已被占用"},
	} {
		calls = 0
		m.loadEngine = func([]byte, bool) error {
			calls++
			return errors.New(tc.bind)
		}
		err := m.commitSites([]site{s, explicit})
		if err == nil || !strings.Contains(err.Error(), tc.message) || calls != 1 || len(m.sites) != 1 {
			t.Fatalf("unexpected result for %s: %v, calls=%d", tc.bind, err, calls)
		}
	}
}

func TestIndependentCertificateAndAutoZone(t *testing.T) {
	m := testManager(t)
	t.Setenv("CF_API_TOKEN", "")
	setup := requestTest(t, m, "POST", "/api/auth/setup", `{"username":"admin","password":"test-only-password","confirmPassword":"test-only-password"}`, nil, "")
	cookie := setup.Result().Cookies()[0]
	cred := requestTest(t, m, "PUT", "/api/providers/cloudflare", `{"secret":"xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"}`, cookie, "")
	if cred.Code != 200 || strings.Contains(cred.Body.String(), "xxxxxxxx") {
		t.Fatalf("credential configuration failed: %s", cred.Body)
	}
	if !providerConfigured("cloudflare") {
		t.Fatal("credential not applied")
	}
	w := requestTest(t, m, "POST", "/api/certificates", `{"domain":"*.example.com","provider":"cloudflare","enabled":true,"includeRoot":true}`, cookie, "")
	if w.Code != 200 || len(m.requests) != 2 {
		t.Fatalf("certificate create: %s", w.Body)
	}
	raw, err := m.enginePayload([]site{{ID: "s", Domain: "*.example.com", Upstream: "127.0.0.1:8080", Protocol: "http", DNSProvider: "cloudflare", Enabled: true}}, m.requests)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err = json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"automate":["example.com","*.example.com"]`) || !strings.Contains(string(raw), "{env.CF_API_TOKEN}") || strings.Contains(string(raw), "xxxxxxxx") {
		t.Fatalf("invalid certificate management config: %s", raw)
	}
	w = requestTest(t, m, "POST", "/api/ddns", `{"domain":"home.example.com.cn","provider":"cloudflare","type":"A","enabled":true}`, cookie, "")
	if w.Code != 200 || len(m.jobs) != 1 || m.jobs[0].Zone != "example.com.cn" {
		t.Fatalf("auto-zone: %s", w.Body)
	}
	newManager, err := newManager(m.data)
	if err != nil {
		t.Fatal(err)
	}
	defer newManager.db.Close()
	if len(newManager.requests) != 2 || !newManager.credentialSources["cloudflare"] {
		t.Fatal("persisted certificate or credential lost")
	}
}

func TestCreateEmptyListenerAndChildRules(t *testing.T) {
	m := testManager(t)
	setup := requestTest(t, m, "POST", "/api/auth/setup", `{"username":"admin","password":"test-only-password","confirmPassword":"test-only-password"}`, nil, "")
	cookie := setup.Result().Cookies()[0]
	result := requestTest(t, m, "POST", "/api/listeners", `{"port":8899,"scheme":"https","name":"NAS"}`, cookie, "")
	if result.Code != 201 || len(m.listeners) != 1 || len(m.sites) != 0 {
		t.Fatalf("empty listener: %d %s", result.Code, result.Body)
	}
	result = requestTest(t, m, "GET", "/api/listeners", "", cookie, "")
	if result.Code != 200 || !strings.Contains(result.Body.String(), `"ruleCount":0`) {
		t.Fatalf("list empty listener: %s", result.Body)
	}
	for _, body := range []string{
		`{"domain":"one.example.net","listenScheme":"https","listenPort":8899,"upstream":"localhost:8080"}`,
		`{"domain":"two.example.net","listenScheme":"https","listenPort":8899,"upstream":"localhost:8081","enabled":false}`,
	} {
		if w := requestTest(t, m, "POST", "/api/sites", body, cookie, ""); w.Code != 201 {
			t.Fatalf("add child: %s", w.Body)
		}
	}
	if w := requestTest(t, m, "PUT", "/api/listeners/8899", `{"enabled":false}`, cookie, ""); w.Code != 200 {
		t.Fatalf("disable group: %s", w.Body)
	}
	if !m.sites[0].Enabled || m.sites[1].Enabled || activeSites(m.sites, m.listeners)[0].Enabled {
		t.Fatal("group switch modified child flags or failed to disable")
	}
	reopened, err := newManager(m.data)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.db.Close()
	if len(reopened.listeners) != 1 || reopened.listeners[0].Name != "NAS" || reopened.listeners[0].Enabled || len(reopened.sites) != 2 {
		t.Fatal("listener configuration was not persisted")
	}
	if w := requestTest(t, m, "PUT", "/api/listeners/8899", `{"enabled":true,"port":9443}`, cookie, ""); w.Code != 200 {
		t.Fatalf("move group: %s", w.Body)
	}
	if m.sites[0].port() != 9443 || m.sites[1].port() != 9443 || !activeSites(m.sites, m.listeners)[0].Enabled || activeSites(m.sites, m.listeners)[1].Enabled {
		t.Fatal("group move or rule enable state incorrect")
	}
	for _, s := range copySites(m.sites) {
		if w := requestTest(t, m, "DELETE", "/api/sites/"+s.ID, "", cookie, ""); w.Code != 200 {
			t.Fatalf("delete child: %s", w.Body)
		}
	}
	if len(m.listeners) != 1 || len(m.sites) != 0 {
		t.Fatal("removing last rule removed its independent listener")
	}
	if w := requestTest(t, m, "DELETE", "/api/listeners/9443", "", cookie, ""); w.Code != 200 || len(m.listeners) != 0 {
		t.Fatalf("delete port: %s", w.Body)
	}
}

func TestRedirectRules(t *testing.T) {
	m := testManager(t)
	setup := requestTest(t, m, "POST", "/api/auth/setup", `{"username":"admin","password":"test-only-password","confirmPassword":"test-only-password"}`, nil, "")
	cookie := setup.Result().Cookies()[0]
	proxy := `{"domain":"proxy.example.net","listenScheme":"http","listenPort":8899,"upstream":"localhost:8080"}`
	if w := requestTest(t, m, "POST", "/api/sites", proxy, cookie, ""); w.Code != 201 {
		t.Fatalf("proxy create: %s", w.Body)
	}
	redirect := `{"kind":"redirect","domain":"old.example.net","listenScheme":"http","listenPort":8899,"redirectUrl":"https://new.example.net/base/","redirectCode":308,"preserveUri":true}`
	w := requestTest(t, m, "POST", "/api/sites", redirect, cookie, "")
	if w.Code != 201 {
		t.Fatalf("redirect create: %s", w.Body)
	}
	var s site
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil || s.kind() != "redirect" || !s.PreserveURI || s.RedirectCode != 308 {
		t.Fatalf("redirect response: %+v %v", s, err)
	}
	for _, invalid := range []string{
		strings.Replace(redirect, "old.example.net", "proxy.example.net", 1),
		strings.Replace(redirect, "https://new.example.net/base/", "http://old.example.net:8899/", 1),
		strings.Replace(redirect, "https://new.example.net/base/", "https://new.example.net/{host}", 1),
		strings.Replace(redirect, "https://new.example.net/base/", "https://new.example.net/?a=1", 1),
		strings.Replace(redirect, "308", "303", 1),
	} {
		if w = requestTest(t, m, "POST", "/api/sites", invalid, cookie, ""); w.Code < 400 {
			t.Fatalf("invalid redirect accepted: %s", invalid)
		}
	}
	raw, err := adaptEmbedded([]byte(m.config(m.sites)))
	if err != nil || !strings.Contains(string(raw), "https://new.example.net/base{http.request.uri}") || !strings.Contains(string(raw), "localhost:8080") {
		t.Fatalf("redirect config: %v %s", err, raw)
	}
	reopened, err := newManager(m.data)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.db.Close()
	if len(reopened.sites) != 2 || reopened.sites[1] != s || len(reopened.listeners) != 1 {
		t.Fatalf("redirect lost on reopening: %+v", reopened.sites)
	}
	fixed := strings.Replace(redirect, "https://new.example.net/base/", "https://new.example.net/page?a=1", 1)
	fixed = strings.Replace(fixed, "true", "false", 1)
	if w = requestTest(t, m, "PUT", "/api/sites/"+s.ID, fixed, cookie, ""); w.Code != 200 || m.sites[1].PreserveURI {
		t.Fatalf("redirect update: %s", w.Body)
	}
}

func TestExternalPortCheckResults(t *testing.T) {
	ip := netip.MustParseAddr("203.0.113.10")
	polls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			var payload struct {
				Target             string `json:"target"`
				Limit              int    `json:"limit"`
				MeasurementOptions struct {
					Port      int             `json:"port"`
					Protocol  string          `json:"protocol"`
					IPVersion json.RawMessage `json:"ipVersion"`
				} `json:"measurementOptions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || r.Method != http.MethodPost || payload.Target != "203.0.113.10" || payload.Limit != 3 || payload.MeasurementOptions.Port != 8899 || payload.MeasurementOptions.Protocol != "TCP" || len(payload.MeasurementOptions.IPVersion) != 0 {
				t.Errorf("unexpected probe request: %+v %v", payload, err)
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"id":"abc123","probesCount":3}`)
		case "/abc123":
			polls++
			if polls == 1 {
				_, _ = io.WriteString(w, `{"status":"in-progress","results":[{"result":{"status":"finished","resolvedAddress":"203.0.113.10","stats":{"total":1,"rcv":1,"drop":0}}}]}`)
			} else {
				_, _ = io.WriteString(w, `{"status":"finished","results":[{"result":{"status":"finished","resolvedAddress":"203.0.113.10","stats":{"total":1,"rcv":1,"drop":0}}},{"result":{"status":"finished","resolvedAddress":"203.0.113.10","stats":{"total":1,"rcv":0,"drop":1}}},{"result":{"status":"finished","resolvedAddress":"203.0.113.10","stats":{"total":1,"rcv":0,"drop":1}}}]}`)
			}
		default:
			http.Error(w, "bad request", 400)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	result := portCheckResult{Family: "ipv4"}
	err := probeTCP(ctx, server.Client(), server.URL, ip, 8899, time.Millisecond, &result)
	summarizePortCheck(&result, err)
	if err != nil || result.State != "reachable" || result.Total != 3 || result.Reachable != 1 || result.Failed != 0 || polls != 1 {
		t.Fatalf("unexpected probe result: %+v, %v", result, err)
	}
	for _, tc := range []struct {
		result portCheckResult
		err    error
		want   string
	}{
		{portCheckResult{Total: 3, Failed: 3, complete: true}, nil, "unreachable"},
		{portCheckResult{Total: 3, Failed: 3}, context.DeadlineExceeded, "unknown"},
		{portCheckResult{Total: 3, Failed: 2}, context.DeadlineExceeded, "unknown"},
		{portCheckResult{Total: 3, Reachable: 1}, context.DeadlineExceeded, "reachable"},
		{portCheckResult{}, context.DeadlineExceeded, "unavailable"},
	} {
		summarizePortCheck(&tc.result, tc.err)
		if tc.result.State != tc.want {
			t.Errorf("state %q, want %q", tc.result.State, tc.want)
		}
	}
}

func TestExternalPortCheckIPv6AndServiceFailure(t *testing.T) {
	ip := netip.MustParseAddr("2001:db8::10")
	for _, status := range []int{http.StatusAccepted, http.StatusBadRequest, http.StatusTooManyRequests, http.StatusUnprocessableEntity} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					var payload struct {
						Target  string                     `json:"target"`
						Options map[string]json.RawMessage `json:"measurementOptions"`
					}
					if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Target != ip.String() || payload.Options["ipVersion"] != nil {
						t.Errorf("IPv6 request contains incompatible parameters: %+v", payload)
					}
					w.WriteHeader(status)
					if status == http.StatusAccepted {
						_, _ = io.WriteString(w, `{"id":"ipv6test","probesCount":2}`)
					}
					return
				}
				_, _ = io.WriteString(w, `{"status":"finished","results":[{"result":{"status":"finished","resolvedAddress":"2001:db8::10","stats":{"total":1,"rcv":0,"drop":1}}},{"result":{"status":"finished","resolvedAddress":"2001:db8::10","stats":{"total":1,"rcv":0,"drop":1}}}]}`)
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			result := portCheckResult{Family: "ipv6"}
			err := probeTCP(ctx, server.Client(), server.URL, ip, 7788, time.Millisecond, &result)
			summarizePortCheck(&result, err)
			if status == http.StatusAccepted {
				if err != nil || result.State != "unreachable" || result.Failed != 2 || !strings.Contains(result.Message, "端口未开放") {
					t.Fatalf("closed port: %+v, %v", result, err)
				}
			} else if err == nil || result.State != "unavailable" || !strings.Contains(result.Message, strconv.Itoa(status)) {
				t.Fatalf("service error: %+v, %v", result, err)
			}
		})
	}
	result := portCheckResult{Total: 3, Failed: 1}
	summarizePortCheck(&result, nil)
	if result.State != "unknown" {
		t.Fatal("partial failures must not be classified as closed")
	}
}

func TestPortCheckPreviewEndpoint(t *testing.T) {
	m := testManager(t)
	setup := requestTest(t, m, "POST", "/api/auth/setup", `{"username":"admin","password":"test-only-password","confirmPassword":"test-only-password"}`, nil, "")
	cookie := setup.Result().Cookies()[0]
	if w := requestTest(t, m, "POST", "/api/listeners", `{"port":8899,"scheme":"http"}`, cookie, ""); w.Code != 201 {
		t.Fatalf("listener create: %s", w.Body)
	}
	for _, tc := range []struct {
		path, payload string
		code          int
		cookie        *http.Cookie
	}{
		{"/api/listeners/8899/check", `{"family":"ipv4"}`, 401, nil},
		{"/api/listeners/8898/check", `{"family":"ipv4"}`, 404, cookie},
		{"/api/listeners/8899/check", `{"family":"bogus"}`, 400, cookie},
		{"/api/listeners/8899/check", `{"family":"ipv4"}`, 200, cookie},
	} {
		w := requestTest(t, m, "POST", tc.path, tc.payload, tc.cookie, "")
		if w.Code != tc.code {
			t.Fatalf("check endpoint: %d %s", w.Code, w.Body)
		}
		if tc.code == 200 && !strings.Contains(w.Body.String(), "本地预览") {
			t.Fatalf("unexpected preview result: %s", w.Body)
		}
	}
}

func TestAccessPolicyBindings(t *testing.T) {
	m := testManager(t)
	setup := requestTest(t, m, "POST", "/api/auth/setup", `{"username":"admin","password":"test-only-password","confirmPassword":"test-only-password"}`, nil, "")
	cookie := setup.Result().Cookies()[0]
	for _, payload := range []string{
		`{"name":"office","mode":"allow","networks":["192.168.1.9/24","2001:db8::/32"]}`,
		`{"name":"deny-host","mode":"deny","networks":["192.168.1.10"]}`,
	} {
		if w := requestTest(t, m, "POST", "/api/access-policies", payload, cookie, ""); w.Code != 201 {
			t.Fatalf("create policy: %s", w.Body)
		}
	}
	allow, deny := m.accessPolicies[0], m.accessPolicies[1]
	if allow.Networks[0] != "192.168.1.0/24" {
		t.Fatalf("CIDR not normalized: %v", allow.Networks)
	}
	group := `{"port":8899,"scheme":"http","accessPolicyId":"` + allow.ID + `"}`
	if w := requestTest(t, m, "POST", "/api/listeners", group, cookie, ""); w.Code != 201 {
		t.Fatalf("listener: %s", w.Body)
	}
	payload := `{"kind":"redirect","domain":"access.example.net","listenScheme":"http","listenPort":8899,"redirectUrl":"https://new.example.net","accessPolicyId":"` + deny.ID + `"}`
	if w := requestTest(t, m, "POST", "/api/sites", payload, cookie, ""); w.Code != 201 {
		t.Fatalf("create redirect: %s", w.Body)
	}
	raw, err := adaptEmbedded([]byte(m.config(m.sites)))
	if err != nil || !strings.Contains(string(raw), "192.168.1.0/24") || !strings.Contains(string(raw), "192.168.1.10") || !strings.Contains(string(raw), "403") {
		t.Fatalf("access policy not in engine config: %v %s", err, raw)
	}
	if w := requestTest(t, m, "DELETE", "/api/access-policies/"+allow.ID, "", cookie, ""); w.Code != 409 {
		t.Fatalf("referenced allow list unexpectedly deleted: %s", w.Body)
	}
	bad := strings.Replace(payload, "access.example.net", "other.example.net", 1)
	bad = strings.Replace(bad, deny.ID, "missing", 1)
	if w := requestTest(t, m, "POST", "/api/sites", bad, cookie, ""); w.Code != 400 {
		t.Fatalf("invalid reference accepted: %s", w.Body)
	}
	reopened, err := newManager(m.data)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.db.Close()
	if len(reopened.accessPolicies) != 2 || reopened.sites[0].AccessPolicyID != deny.ID || reopened.listeners[0].AccessPolicyID != allow.ID {
		t.Fatal("access policy bindings were not persisted")
	}
}

func TestRealCertificateIssuerSelection(t *testing.T) {
	m := testManager(t)
	m.preview, m.realCertificates = true, true
	if m.certificatePreview() {
		t.Fatal("real certificate mode selected a local issuer")
	}
	request := certificateRequest{Provider: "cloudflare", Domain: "*.example.net", Issuer: "zerossl", Email: "test@example.net", Enabled: true}
	if !validCertificateIssuer(request) {
		t.Fatal("valid ZeroSSL issuer rejected")
	}
	issuer := certificateIssuer(request, m.certificatePreview())
	if issuer["ca"] != "https://acme.zerossl.com/v2/DV90" || issuer["email"] != request.Email {
		t.Fatalf("wrong ACME issuer: %+v", issuer)
	}
	request.Email = ""
	if validCertificateIssuer(request) {
		t.Fatal("ZeroSSL with no email accepted")
	}
	request.Issuer = "letsencrypt"
	raw, err := m.enginePayload(nil, []certificateRequest{request})
	if err != nil || !strings.Contains(string(raw), "https://acme-v02.api.letsencrypt.org/directory") || !strings.Contains(string(raw), "*.example.net") {
		t.Fatalf("real DNS-01 configuration: %v %s", err, raw)
	}
}

func TestWildcardCertificateReuse(t *testing.T) {
	m := testManager(t)
	m.preview = true
	requests := []certificateRequest{
		{Domain: "*.example.net", Provider: "cloudflare", Enabled: true},
		{Domain: "two.example.net", Provider: "alidns", Enabled: true},
		{Domain: "*.disabled.net", Provider: "cloudflare", Enabled: false},
	}
	sites := []site{}
	for i, domain := range []string{"one.example.net", "two.example.net", "example.net", "a.b.example.net", "*.other.net", "child.other.net", "child.disabled.net"} {
		s := site{ID: fmt.Sprint(i), Domain: domain, Enabled: true, Upstream: "127.0.0.1:8080", Protocol: "http", ListenPort: 18443, ListenScheme: "https"}
		if domain == "*.other.net" {
			s.DNSProvider = "cloudflare"
		}
		sites = append(sites, s)
	}
	for _, tc := range []struct {
		index int
		want  string
	}{{0, "*.example.net"}, {1, "two.example.net"}, {2, ""}, {3, ""}, {4, ""}, {5, "*.other.net"}, {6, ""}} {
		got := certificateReuseForSite(sites[tc.index], sites, requests)
		if (got == nil && tc.want != "") || (got != nil && got.Domain != tc.want) {
			t.Fatalf("%s: got %+v, want %q", sites[tc.index].Domain, got, tc.want)
		}
	}
	raw, err := m.enginePayload(sites, requests)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Apps struct {
			HTTP struct {
				Servers map[string]struct {
					AutomaticHTTPS struct {
						Skip []string `json:"skip_certificates"`
					} `json:"automatic_https"`
				} `json:"servers"`
			} `json:"http"`
			TLS struct {
				Certificates struct {
					Automate []string `json:"automate"`
				} `json:"certificates"`
			} `json:"tls"`
		} `json:"apps"`
	}
	if err = json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	skip := map[string]bool{}
	for _, srv := range parsed.Apps.HTTP.Servers {
		for _, domain := range srv.AutomaticHTTPS.Skip {
			skip[domain] = true
		}
	}
	for _, want := range []string{"one.example.net", "two.example.net", "child.other.net"} {
		if !skip[want] {
			t.Fatalf("expected skip for %s", want)
		}
	}
	for _, want := range []string{"example.net", "a.b.example.net", "*.other.net", "child.disabled.net"} {
		if skip[want] {
			t.Fatalf("unexpected skip for %s", want)
		}
	}
	names := map[string]bool{}
	for _, domain := range parsed.Apps.TLS.Certificates.Automate {
		names[domain] = true
	}
	if !names["*.example.net"] || !names["two.example.net"] || names["one.example.net"] || names["child.other.net"] {
		t.Fatalf("unexpected certificate automation: %v", names)
	}
}

func TestDualStackDDNS(t *testing.T) {
	m := testManager(t)
	setup := requestTest(t, m, "POST", "/api/auth/setup", `{"username":"admin","password":"test-only-password","confirmPassword":"test-only-password"}`, nil, "")
	cookie := setup.Result().Cookies()[0]
	payload := `{"provider":"cloudflare","domain":"home.example.net","type":"A+AAAA","enabled":true}`
	if w := requestTest(t, m, "POST", "/api/ddns", payload, cookie, ""); w.Code != 200 {
		t.Fatalf("create dual-stack job: %s", w.Body)
	}
	job := m.jobs[0]
	for _, family := range []string{"A", "AAAA"} {
		if w := requestTest(t, m, "POST", "/api/ddns", strings.Replace(payload, "A+AAAA", family, 1), cookie, ""); w.Code != 400 {
			t.Fatalf("overlapping %s job accepted: %s", family, w.Body)
		}
	}
	ip4, ip6 := netip.MustParseAddr("203.0.113.10"), netip.MustParseAddr("2001:db8::10")
	v4, v6 := &fakeDNS{}, &fakeDNS{}
	provider := func(j ddnsJob) dnsAPI {
		if j.Type == "A" {
			return v4
		}
		if j.Type == "AAAA" {
			return v6
		}
		t.Fatal("provider received a combined record type")
		return nil
	}
	gets := map[string]int{}
	getIP := func(_ context.Context, family string) (netip.Addr, error) {
		gets[family]++
		if family == "A" {
			return ip4, nil
		}
		return ip6, nil
	}
	ips, ipErrors := map[string]netip.Addr{}, map[string]error{}
	results := executeDDNSJob(context.Background(), job, ips, ipErrors, getIP, provider)
	if results.summary(job).State != "active" || results["A"].IP != ip4.String() || results["AAAA"].IP != ip6.String() || len(v4.updates) != 1 || len(v6.updates) != 1 {
		t.Fatalf("dual-stack update failed: %+v %+v %+v", results, v4.updates, v6.updates)
	}
	if v4.updates[0].RR().Type != "A" || v6.updates[0].RR().Type != "AAAA" {
		t.Fatal("address families mixed")
	}
	m.ddnsStatus[job.ID] = results
	w := requestTest(t, m, "GET", "/api/ddns", "", cookie, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), ip4.String()) || !strings.Contains(w.Body.String(), ip6.String()) || !strings.Contains(w.Body.String(), `"records"`) {
		t.Fatalf("dual-stack status data incomplete: %s", w.Body)
	}
	v4.records, v6.records = v4.updates, v6.updates
	v4.updates, v6.updates = nil, nil
	results = executeDDNSJob(context.Background(), job, ips, ipErrors, getIP, provider)
	if gets["A"] != 1 || gets["AAAA"] != 1 || len(v4.updates) > 0 || len(v6.updates) > 0 || results.summary(job).State != "active" {
		t.Fatalf("unchanged records written or redundant IP requests: %+v", gets)
	}
	ipErrors["AAAA"] = errors.New("no IPv6")
	results = executeDDNSJob(context.Background(), job, ips, ipErrors, getIP, provider)
	if results.summary(job).State != "partial" || results["A"].State != "active" || results["AAAA"].State != "error" || len(v6.updates) != 0 {
		t.Fatalf("failure of one family affected the other: %+v", results)
	}
	if w := requestTest(t, m, "PUT", "/api/ddns/"+job.ID, strings.Replace(payload, "true", "false", 1), cookie, ""); w.Code != 200 || m.jobs[0].Enabled {
		t.Fatalf("disable DDNS: %s", w.Body)
	}
	w = requestTest(t, m, "GET", "/api/ddns", "", cookie, "")
	if !strings.Contains(w.Body.String(), ip4.String()) || !strings.Contains(w.Body.String(), `"state":"disabled"`) {
		t.Fatalf("last IP not retained after stop: %s", w.Body)
	}
	reopened, err := newManager(m.data)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.db.Close()
	if len(reopened.jobs) != 1 || reopened.jobs[0].Type != "A+AAAA" || reopened.jobs[0].Enabled {
		t.Fatalf("dual-stack config not persisted: %+v", reopened.jobs)
	}
}

func TestCloudflareDualStackDDNSAPI(t *testing.T) {
	records := map[string]map[string]any{
		"A": {"id": "a-record", "type": "A", "name": "home.example.net", "content": "203.0.113.2", "ttl": 120, "proxied": true},
	}
	writes := map[string]int{}
	provider := &cloudflare.Provider{APIToken: "test-token", HTTPClient: &http.Client{Transport: dnsPodTransport(func(r *http.Request) (*http.Response, error) {
		var result any
		path := r.URL.Path
		switch {
		case r.Method == "GET" && strings.HasSuffix(path, "/zones"):
			result = []map[string]string{{"id": "zone-id", "name": "example.net"}}
		case r.Method == "GET" && strings.HasSuffix(path, "/dns_records"):
			rows := []map[string]any{}
			for family, record := range records {
				if r.URL.Query().Get("type") == "" || r.URL.Query().Get("type") == family {
					rows = append(rows, record)
				}
			}
			result = rows
		case r.Method == "PATCH" && strings.HasSuffix(path, "/a-record"):
			var payload map[string]any
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatal(err)
			}
			if payload["content"] != "203.0.113.10" || payload["type"] != "A" || payload["ttl"] != float64(120) {
				t.Fatalf("wrong IPv4 edit: %+v", payload)
			}
			if _, ok := payload["proxied"]; ok {
				t.Fatal("existing proxy status would be changed")
			}
			records["A"]["content"] = payload["content"]
			writes["A"]++
			result = records["A"]
		case r.Method == "POST" && strings.HasSuffix(path, "/dns_records"):
			var payload map[string]any
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatal(err)
			}
			if payload["type"] != "AAAA" || payload["content"] != "2001:db8::10" {
				t.Fatalf("wrong IPv6 create: %+v", payload)
			}
			result = map[string]any{"id": "aaaa-record", "type": "AAAA", "name": "home.example.net", "content": payload["content"], "ttl": 600}
			records["AAAA"] = result.(map[string]any)
			writes["AAAA"]++
		default:
			t.Fatalf("unexpected Cloudflare request: %s %s", r.Method, path)
		}
		raw, err := json.Marshal(map[string]any{"success": true, "result": result, "result_info": map[string]int{"total_count": len(records), "per_page": 100}})
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(raw))), Header: http.Header{}}, nil
	})}}
	job := ddnsJob{Domain: "home.example.net", Zone: "example.net", Provider: "cloudflare", Type: "A+AAAA", Enabled: true}
	getIP := func(_ context.Context, family string) (netip.Addr, error) {
		if family == "A" {
			return netip.MustParseAddr("203.0.113.10"), nil
		}
		return netip.MustParseAddr("2001:db8::10"), nil
	}
	getProvider := func(ddnsJob) dnsAPI { return provider }
	result := executeDDNSJob(context.Background(), job, map[string]netip.Addr{}, map[string]error{}, getIP, getProvider)
	if result.summary(job).State != "active" || writes["A"] != 1 || writes["AAAA"] != 1 {
		t.Fatalf("Cloudflare dual stack update: %+v %+v", result, writes)
	}
	result = executeDDNSJob(context.Background(), job, map[string]netip.Addr{}, map[string]error{}, getIP, getProvider)
	if result.summary(job).State != "active" || writes["A"] != 1 || writes["AAAA"] != 1 {
		t.Fatalf("unnecessary DNS write: %+v %+v", result, writes)
	}
}

func TestAutomaticBanWindowAndConfig(t *testing.T) {
	rule := AutomaticBan{WindowSeconds: 10, Threshold: 3, BanSeconds: 20, Methods: []string{"POST"}, PathPrefixes: []string{"/login"}}
	normalized, err := normalizeAutomaticBan(rule)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &banRuntime{rule: normalized, clients: map[netip.Addr]banClient{}}
	ip := netip.MustParseAddr("203.0.113.9")
	now := time.Now()
	if runtime.observe(ip, true, true, now) != 0 || runtime.observe(ip, true, true, now.Add(time.Second)) != 0 || runtime.observe(ip, true, true, now.Add(2*time.Second)) != 20*time.Second {
		t.Fatal("threshold did not trigger a ban")
	}
	if runtime.observe(ip, false, false, now.Add(3*time.Second)) <= 0 || runtime.observe(ip, true, true, now.Add(23*time.Second)) != 0 {
		t.Fatal("ban expiry failed")
	}
	if rule.matches(httptest.NewRequest("GET", "http://localhost/login", nil)) || !rule.matches(httptest.NewRequest("POST", "http://localhost/login", nil)) {
		t.Fatal("request conditions incorrect")
	}
	m := testManager(t)
	setup := requestTest(t, m, "POST", "/api/auth/setup", `{"username":"admin","password":"test-only-password","confirmPassword":"test-only-password"}`, nil, "")
	cookie := setup.Result().Cookies()[0]
	payload := `{"name":"频率限制","mode":"deny","networks":[],"automation":{"windowSeconds":60,"threshold":10,"banSeconds":600,"methods":["POST"],"pathPrefixes":["/login"],"statusCodes":[401,403]}}`
	if w := requestTest(t, m, "POST", "/api/access-policies", payload, cookie, ""); w.Code != 201 {
		t.Fatalf("create automation: %s", w.Body)
	}
	id := m.accessPolicies[0].ID
	if w := requestTest(t, m, "POST", "/api/sites", `{"domain":"home.example.net","listenScheme":"http","listenPort":8899,"upstream":"127.0.0.1:8080","accessPolicyId":"`+id+`"}`, cookie, ""); w.Code != 201 {
		t.Fatalf("bind automation: %s", w.Body)
	}
	raw, err := m.enginePayload(m.sites, m.requests)
	if err != nil || !strings.Contains(string(raw), `"handler":"manager_ban"`) || !strings.Contains(string(raw), `"statusCodes":[401,403]`) {
		t.Fatalf("invalid Caddy automation: %v %s", err, raw)
	}
	key, live := acquireBanRuntime(id, *m.accessPolicies[0].Automation)
	defer releaseBanRuntime(key)
	for i := 0; i < 10; i++ {
		live.observe(ip, true, true, now)
	}
	if w := requestTest(t, m, "GET", "/api/access-policies/"+id+"/bans", "", cookie, ""); w.Code != 200 || !strings.Contains(w.Body.String(), ip.String()) {
		t.Fatalf("active bans: %s", w.Body)
	}
	if w := requestTest(t, m, "DELETE", "/api/access-policies/"+id+"/bans/"+ip.String(), "", cookie, ""); w.Code != 200 || len(activeBans(id)) != 0 {
		t.Fatalf("unblock: %s", w.Body)
	}
	reopened, err := newManager(m.data)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.db.Close()
	if len(reopened.accessPolicies) != 1 || reopened.accessPolicies[0].Automation == nil || reopened.accessPolicies[0].Automation.Threshold != 10 {
		t.Fatal("automatic policy lost")
	}
}

func TestProxyDDNSLink(t *testing.T) {
	m := testManager(t)
	setup := requestTest(t, m, "POST", "/api/auth/setup", `{"username":"admin","password":"test-only-password","confirmPassword":"test-only-password"}`, nil, "")
	cookie := setup.Result().Cookies()[0]
	payload := `{"domain":"home.example.net","listenScheme":"http","listenPort":8899,"upstream":"127.0.0.1:8080","ddns":{"enabled":true,"provider":"cloudflare","type":"A+AAAA"}}`
	if w := requestTest(t, m, "POST", "/api/sites", payload, cookie, ""); w.Code != 201 {
		t.Fatalf("create linked site: %s", w.Body)
	}
	if len(m.jobs) != 1 || m.jobs[0].Type != "A+AAAA" || !m.jobs[0].Enabled {
		t.Fatalf("linked DDNS missing: %+v", m.jobs)
	}
	if w := requestTest(t, m, "POST", "/api/sites", strings.Replace(payload, "8899", "8900", 1), cookie, ""); w.Code != 201 || len(m.jobs) != 1 {
		t.Fatalf("duplicate DDNS: %s", w.Body)
	}
	id := m.sites[0].ID
	if w := requestTest(t, m, "PUT", "/api/sites/"+id, strings.Replace(payload, `"enabled":true`, `"enabled":false`, 1), cookie, ""); w.Code != 200 || m.jobs[0].Enabled {
		t.Fatalf("disable linked DDNS: %s", w.Body)
	}
	invalid := strings.ReplaceAll(strings.ReplaceAll(payload, "home.example.net", "invalid.example.net"), "A+AAAA", "bad")
	if w := requestTest(t, m, "POST", "/api/sites", invalid, cookie, ""); w.Code != 400 || len(m.sites) != 2 || len(m.jobs) != 1 {
		t.Fatalf("invalid linked DDNS saved: %s", w.Body)
	}
	reopened, err := newManager(m.data)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.db.Close()
	if len(reopened.sites) != 2 || len(reopened.jobs) != 1 || reopened.jobs[0].Enabled {
		t.Fatal("linked task state not persisted")
	}
}

func TestProxyDDNSFamilySwitches(t *testing.T) {
	m := testManager(t)
	setup := requestTest(t, m, "POST", "/api/auth/setup", `{"username":"admin","password":"test-only-password","confirmPassword":"test-only-password"}`, nil, "")
	cookie := setup.Result().Cookies()[0]
	if w := requestTest(t, m, "POST", "/api/ddns", `{"provider":"cloudflare","zone":"sub.example.net","domain":"home.sub.example.net","type":"A","enabled":true}`, cookie, ""); w.Code != 200 {
		t.Fatal(w.Body)
	}
	jobID := m.jobs[0].ID
	makePayload := func(v4, v6 bool) string {
		return fmt.Sprintf(`{"domain":"home.sub.example.net","listenScheme":"http","listenPort":8899,"upstream":"127.0.0.1:8080","ddns":{"ipv4":%t,"ipv6":%t,"provider":"alidns"}}`, v4, v6)
	}
	w := requestTest(t, m, "POST", "/api/sites", makePayload(true, true), cookie, "")
	if w.Code != 201 {
		t.Fatalf("enable both families: %s", w.Body)
	}
	if len(m.jobs) != 1 || m.jobs[0].Type != "A+AAAA" || m.jobs[0].ID != jobID || m.jobs[0].Provider != "cloudflare" || m.jobs[0].Zone != "sub.example.net" {
		t.Fatalf("existing job not preserved: %+v", m.jobs)
	}
	path := "/api/sites/" + m.sites[0].ID
	for _, tc := range []struct {
		v4, v6  bool
		kind    string
		enabled bool
	}{
		{false, true, "AAAA", true},
		{false, false, "AAAA", false},
		{true, true, "A+AAAA", true},
		{true, false, "A", true},
	} {
		w = requestTest(t, m, "PUT", path, makePayload(tc.v4, tc.v6), cookie, "")
		if w.Code != 200 || len(m.jobs) != 1 || m.jobs[0].ID != jobID || m.jobs[0].Type != tc.kind || m.jobs[0].Enabled != tc.enabled {
			t.Fatalf("v4=%t v6=%t: %s, jobs=%+v", tc.v4, tc.v6, w.Body, m.jobs)
		}
	}
	// A separate existing task for the other family can retain its own provider.
	if w = requestTest(t, m, "POST", "/api/ddns", `{"provider":"alidns","domain":"home.sub.example.net","type":"AAAA","enabled":false}`, cookie, ""); w.Code != 200 {
		t.Fatal(w.Body)
	}
	otherID := m.jobs[1].ID
	if w = requestTest(t, m, "PUT", path, makePayload(true, true), cookie, ""); w.Code != 200 || len(m.jobs) != 2 || !m.jobs[1].Enabled || m.jobs[1].Provider != "alidns" || m.jobs[1].ID != otherID {
		t.Fatalf("separate task not preserved: %s %+v", w.Body, m.jobs)
	}
	if w = requestTest(t, m, "PUT", path, makePayload(false, true), cookie, ""); w.Code != 200 || m.jobs[0].Enabled || !m.jobs[1].Enabled {
		t.Fatalf("independent disabling failed: %s %+v", w.Body, m.jobs)
	}
}

func TestAliDNSExactRecordUpdates(t *testing.T) {
	oldTransport := http.DefaultTransport
	defer func() { http.DefaultTransport = oldTransport }()
	job := ddnsJob{Provider: "alidns", Zone: "example.net", Domain: "home.example.net", Type: "A"}
	writes := 0
	mode := "existing"
	http.DefaultTransport = dnsPodTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "alidns.aliyuncs.com" || r.Method != "POST" {
			t.Fatal("unexpected AliDNS endpoint")
		}
		if err := r.ParseForm(); err != nil || r.Form.Get("Signature") == "" {
			t.Fatal("unsigned request")
		}
		var body string
		switch r.Form.Get("Action") {
		case "DescribeSubDomainRecords":
			if r.Form.Get("SubDomain") != "home.example.net" || r.Form.Get("DomainName") != "example.net" || r.Form.Get("Type") != "A" || r.Form.Get("PageSize") != "2" {
				t.Fatal("query not targeted")
			}
			switch mode {
			case "duplicate":
				body = `{"TotalCount":21,"DomainRecords":{"Record":[]}}`
			case "untargeted":
				body = `{"TotalCount":1,"DomainRecords":{"Record":[{"RecordId":"123","RR":"wrong","DomainName":"example.net","Type":"A","Value":"203.0.113.9","TTL":600,"Status":"Enable"}]}}`
			case "unknown":
				body = `{"DomainRecords":{"Record":[]}}`
			case "absent":
				body = `{"TotalCount":0,"DomainRecords":{"Record":[]}}`
			default:
				body = `{"TotalCount":1,"DomainRecords":{"Record":[{"RecordId":"123","RR":"home","DomainName":"example.net","Type":"A","Value":"203.0.113.9","TTL":600,"Line":"default","Status":"Enable"}]}}`
			}
		case "UpdateDomainRecord":
			if mode != "existing" || r.Form.Get("RecordId") != "123" || r.Form.Get("Line") != "default" || r.Form.Get("TTL") != "600" || r.Form.Get("Value") != "203.0.113.10" {
				t.Fatal("unsafe record update")
			}
			writes++
			body = `{"RecordId":"123"}`
		case "AddDomainRecord":
			if mode != "absent" || r.Form.Get("RR") != "home" || r.Form.Get("DomainName") != "example.net" {
				t.Fatal("unexpected new record")
			}
			writes++
			body = `{"RecordId":"124"}`
		default:
			t.Fatalf("unexpected AliDNS action %s", r.Form.Get("Action"))
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	ip := netip.MustParseAddr("203.0.113.10")
	p := &aliDNS{job: job, keyID: "test-fixture", secret: "test-fixture"}
	if changed, err := updateDNS(context.Background(), p, job, ip); !changed || err != nil || writes != 1 {
		t.Fatalf("update: %v %v", changed, err)
	}
	for _, invalid := range []string{"duplicate", "untargeted", "unknown"} {
		mode = invalid
		if _, err := updateDNS(context.Background(), p, job, ip); err == nil || writes != 1 {
			t.Fatalf("invalid query became a write: %s", mode)
		}
	}
	mode = "absent"
	if changed, err := updateDNS(context.Background(), p, job, ip); !changed || err != nil || writes != 2 {
		t.Fatalf("create: %v %v", changed, err)
	}
}

func TestCompleteConfigurationBackup(t *testing.T) {
	t.Setenv("CF_API_TOKEN", "")
	source := testManager(t)
	setup := requestTest(t, source, "POST", "/api/auth/setup", `{"username":"sourceadmin","password":"source-test-password","confirmPassword":"source-test-password"}`, nil, "")
	if setup.Code != 201 && setup.Code != 200 {
		t.Fatalf("setup: %d", setup.Code)
	}
	cookie := setup.Result().Cookies()[0]
	const sourcePass = `{"currentPassword":"source-test-password"}`
	if response := requestTest(t, source, "POST", "/api/config/export", sourcePass, nil, ""); response.Code != 401 {
		t.Fatal("unauthenticated export accepted")
	}
	credential := strings.Repeat("x", 40)
	for _, action := range []struct{ method, path, payload string }{
		{"PUT", "/api/providers/cloudflare", `{"secret":"` + credential + `"}`},
		{"POST", "/api/listeners", `{"port":7788,"scheme":"http","name":"NAS","enabled":true}`},
		{"POST", "/api/listeners", `{"port":7000,"scheme":"http","name":"empty","enabled":true}`},
		{"POST", "/api/sites", `{"domain":"proxy.example.org","upstream":"127.0.0.1:8080","upstreamProtocol":"http","listenPort":7788,"listenScheme":"http","enabled":true}`},
		{"POST", "/api/sites", `{"domain":"redirect.example.org","kind":"redirect","redirectUrl":"https://example.org","redirectCode":302,"listenPort":7788,"listenScheme":"http","enabled":true}`},
		{"POST", "/api/ddns", `{"domain":"proxy.example.org","provider":"cloudflare","zone":"example.org","type":"A+AAAA","enabled":true}`},
		{"POST", "/api/certificates", `{"domain":"*.example.org","provider":"cloudflare","issuer":"letsencrypt","enabled":true,"includeRoot":true}`},
		{"POST", "/api/access-policies", `{"name":"test blacklist","mode":"deny","networks":["192.0.2.9","192.0.2.1"]}`},
		{"POST", "/api/access-policies", `{"name":"a whitelist","mode":"allow","networks":["192.0.2.1"]}`},
	} {
		response := requestTest(t, source, action.method, action.path, action.payload, cookie, "")
		if response.Code >= 300 {
			t.Fatalf("create %s: %d %s", action.path, response.Code, response.Body.String())
		}
	}
	if response := requestTest(t, source, "GET", "/api/config/export", "", cookie, ""); response.Code != 405 {
		t.Fatal("password-free export endpoint is still enabled")
	}
	if response := requestTest(t, source, "POST", "/api/config/export", `{}`, cookie, ""); response.Code != 403 {
		t.Fatal("export accepted without current password")
	}
	out := requestTest(t, source, "POST", "/api/config/export", sourcePass, cookie, "")
	if out.Code != 200 || !strings.Contains(out.Header().Get("Content-Disposition"), "caddygo-config-") {
		t.Fatal("export failed")
	}
	var data configurationBackup
	if err := json.Unmarshal(out.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	if len(data.Listeners) != 2 || len(data.Sites) != 2 || len(data.DDNSJobs) != 1 || len(data.CertificateRequests) != 2 || len(data.AccessPolicies) != 2 || data.DNSCredentials["cloudflare"].Secret != credential || data.Administrator.Username != "sourceadmin" {
		t.Fatal("incomplete export")
	}

	// Import to an independently initialized database and confirm that all
	// data, including the original account, survives reopening the store.
	target := testManager(t)
	setup = requestTest(t, target, "POST", "/api/auth/setup", `{"username":"targetadmin","password":"target-test-password","confirmPassword":"target-test-password"}`, nil, "")
	oldCookie := setup.Result().Cookies()[0]
	if response := requestTest(t, target, "POST", "/api/config/import", out.Body.String(), nil, ""); response.Code != 401 {
		t.Fatal("unauthenticated import accepted")
	}
	if response := requestTest(t, target, "POST", "/api/config/import", out.Body.String(), oldCookie, ""); response.Code != 403 {
		t.Fatal("account-changing import accepted without current password")
	}
	withPassword := func(raw []byte, password string) string {
		t.Helper()
		var contents map[string]any
		if err := json.Unmarshal(raw, &contents); err != nil {
			t.Fatal(err)
		}
		contents["currentPassword"] = password
		body, err := json.Marshal(contents)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	if response := requestTest(t, target, "POST", "/api/config/import", withPassword(out.Body.Bytes(), "wrong"), oldCookie, ""); response.Code != 403 {
		t.Fatal("account-changing import accepted with incorrect password")
	}
	response := requestTest(t, target, "POST", "/api/config/import", withPassword(out.Body.Bytes(), "target-test-password"), oldCookie, "")
	if response.Code != 200 {
		t.Fatalf("import failed: %d %s", response.Code, response.Body.String())
	}
	newCookie := response.Result().Cookies()[0]
	if response := requestTest(t, target, "POST", "/api/config/export", sourcePass, oldCookie, ""); response.Code != 401 {
		t.Fatal("old session still authenticated")
	}
	if roundtrip := requestTest(t, target, "POST", "/api/config/export", sourcePass, newCookie, ""); roundtrip.Body.String() != out.Body.String() {
		t.Fatal("import/export mismatch")
	}
	if response := requestTest(t, target, "POST", "/api/auth/login", `{"username":"sourceadmin","password":"source-test-password"}`, nil, ""); response.Code != 200 {
		t.Fatal("restored account failed")
	}

	// Simulate a failure after the SQLite writes and credential changes.
	target.skip = false
	target.preview = true
	target.realCertificates = false
	target.loadEngine = func([]byte, bool) error { return errors.New("simulated load failure") }
	data.Sites[0].Upstream = "127.0.0.1:8081"
	data.DNSCredentials["cloudflare"] = dnsCredential{Secret: strings.Repeat("y", 40)}
	raw, _ := json.Marshal(data)
	if response := requestTest(t, target, "POST", "/api/config/import", withPassword(raw, "source-test-password"), newCookie, ""); response.Code != 400 {
		t.Fatal("failed engine load accepted")
	}
	if roundtrip := requestTest(t, target, "POST", "/api/config/export", sourcePass, newCookie, ""); roundtrip.Body.String() != out.Body.String() || os.Getenv("CF_API_TOKEN") != credential {
		t.Fatal("failed import changed configuration or credentials")
	}
	if response := requestTest(t, target, "POST", "/api/config/import", `{"format":"caddygo-config","version":1}`, newCookie, ""); response.Code != 400 {
		t.Fatal("partial backup accepted")
	}
	target.skip = true
	if err := target.db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := newManager(target.data)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.db.Close()
	if len(reopened.sites) != 2 || len(reopened.listeners) != 2 || len(reopened.jobs) != 1 || len(reopened.requests) != 2 || len(reopened.accessPolicies) != 2 || reopened.auth.Username != "sourceadmin" {
		t.Fatal("restored database incomplete")
	}
	login := requestTest(t, reopened, "POST", "/api/auth/login", `{"username":"sourceadmin","password":"source-test-password"}`, nil, "")
	if login.Code != 200 {
		t.Fatal("restored account failed after restart")
	}
	if again := requestTest(t, reopened, "POST", "/api/config/export", sourcePass, login.Result().Cookies()[0], ""); again.Body.String() != out.Body.String() {
		t.Fatal("backup changed after restart")
	}
}

func TestAuthenticationHardening(t *testing.T) {
	m := testManager(t)
	legacy := account{Username: "legacyadmin", Salt: token(), Algorithm: "scrypt"}
	legacy.Hash = hex.EncodeToString(legacy.passwordHash("legacy-test-password"))
	if err := m.saveAccount(legacy); err != nil {
		t.Fatal(err)
	}
	m.auth = &legacy
	payload := `{"username":"legacyadmin","password":"legacy-test-password"}`
	login := func(peer, forwarded, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "http://localhost/api/auth/login", strings.NewReader(body))
		r.RemoteAddr = peer
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Forwarded-For", forwarded)
		w := httptest.NewRecorder()
		m.handler().ServeHTTP(w, r)
		return w
	}
	for i := 0; i < 8; i++ {
		if w := login("192.0.2.10:1234", "", `{"username":"legacyadmin","password":"wrong"}`); w.Code != 401 {
			t.Fatalf("attempt %d: %d", i, w.Code)
		}
	}
	if w := login("192.0.2.10:5678", "198.51.100.1", payload); w.Code != 429 {
		t.Fatal("spoofed forwarding header bypassed throttling")
	}
	w := login("192.0.2.20:1234", "", payload)
	if w.Code != 200 {
		t.Fatalf("another client blocked: %d", w.Code)
	}
	cookie := w.Result().Cookies()[0]
	if m.auth.Algorithm != passwordAlgorithm || !m.auth.matchesPassword("legacy-test-password") {
		t.Fatal("legacy password was not upgraded")
	}
	var algorithm string
	if err := m.db.QueryRow("SELECT algorithm FROM administrator WHERE id=1").Scan(&algorithm); err != nil || algorithm != passwordAlgorithm {
		t.Fatal("upgraded hash not persisted")
	}
	if w := requestTest(t, m, "GET", "/api/certificates/nonexistent/download", "", cookie, ""); w.Code != 405 {
		t.Fatal("legacy password-free certificate download accepted")
	}
	if w := requestTest(t, m, "POST", "/api/certificates/nonexistent/download", `{}`, cookie, ""); w.Code != 403 {
		t.Fatal("certificate download accepted without password")
	}
	if w := requestTest(t, m, "POST", "/api/certificates/nonexistent/download", `{"currentPassword":"legacy-test-password"}`, cookie, ""); w.Code != 404 {
		t.Fatal("certificate download did not authenticate correctly")
	}
	if w := login("192.0.2.20:1234", "", strings.Repeat("x", authBodyLimit+1)); w.Code != 400 {
		t.Fatal("oversized authentication body accepted")
	}
}
