package caddygo

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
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

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
)

func TestTrafficSecurityOnWire(t *testing.T) {
	m := testManager(t)
	t.Setenv("CADDYGO_SKIP_CADDY", "0")
	m.skip, m.preview, m.realCertificates = false, true, false
	m.traffic.Options = trafficOptions{Enabled: true, Days: 1, MB: 4}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("BasicAuth credentials reached the upstream")
		}
		switch r.URL.Path {
		case "/upstream-401":
			w.WriteHeader(401)
		case "/upstream-403":
			w.WriteHeader(403)
		case "/upstream-429", "/status-ban":
			w.WriteHeader(429)
		default:
			w.WriteHeader(204)
		}
	}))
	defer upstream.Close()

	socket, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := socket.Addr().(*net.TCPAddr).Port
	if err := socket.Close(); err != nil {
		t.Fatal(err)
	}
	m.accessPolicies = []accessPolicy{
		{ID: "listener", Mode: "allow", Networks: []string{"127.0.0.1"}},
		{ID: "blacklist", Mode: "deny", Networks: []string{"127.0.0.1"}},
		{ID: "whitelist", Mode: "allow", Networks: []string{"192.0.2.1"}},
		{ID: "frequency", Mode: "deny", Automation: &AutomaticBan{WindowSeconds: 60, Threshold: 2, BanSeconds: 60}},
		{ID: "status", Mode: "deny", Automation: &AutomaticBan{WindowSeconds: 60, Threshold: 1, BanSeconds: 60, StatusCodes: []int{429}}},
	}
	const password = "test-password"
	auth, err := (guardInput{Enabled: true, User: "test-user", Password: password}).build(siteGuard{})
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct {
		name, policy string
		guard        siteGuard
	}{
		{"ip-deny", "blacklist", siteGuard{Mode: "deny", List: "Blocked"}},
		{"ip-allow", "whitelist", siteGuard{}},
		{"ua-deny", "", siteGuard{Mode: "deny", List: "Blocked", User: auth.User, Hash: auth.Hash}},
		{"ua-allow", "", siteGuard{Mode: "allow", List: "Allowed"}},
		{"frequency", "frequency", auth},
		{"status", "status", siteGuard{}},
		{"auth", "", auth},
		{"plain", "", siteGuard{}},
		{"redirect", "", siteGuard{}},
	} {
		s := site{ID: entry.name, Domain: entry.name + ".example.org", ListenPort: port, ListenScheme: "https",
			Protocol: "http", Upstream: strings.TrimPrefix(upstream.URL, "http://"), Enabled: true,
			AccessPolicyID: entry.policy, Guard: entry.guard}
		if entry.name == "redirect" {
			s.Kind, s.RedirectURL, s.RedirectCode = "redirect", "https://example.org/", 302
		}
		m.sites = append(m.sites, s)
	}
	m.listeners = inferListeners(nil, m.sites)
	m.listeners[0].AccessPolicyID = "listener"
	if err := m.validateProxyPlan(m.sites, m.listeners); err != nil {
		t.Fatal(err)
	}
	// Use a static loopback fixture certificate so this test does not depend
	// on asynchronous issuance or on installing Caddy's test CA.
	tlsDirective, roots := trafficTestTLS(t, m.data)
	config := strings.ReplaceAll(m.config(m.sites), "tls internal", tlsDirective)
	adapted, err := adaptEmbedded([]byte(config))
	if err != nil {
		t.Fatal(err)
	}
	sink := &logSink{q: make(chan queuedLog, 16), state: &m.traffic}
	currentSink.Store(sink)
	t.Cleanup(func() { currentSink.CompareAndSwap(sink, nil) })
	t.Cleanup(stopEmbedded)
	if err := loadEmbedded(adapted, false); err != nil {
		t.Fatal(err)
	}

	transport := &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: roots},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		},
	}
	defer transport.CloseIdleConnections()
	client := http.Client{Transport: transport, Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var batch bytes.Buffer
	for _, tc := range []struct {
		name, path, agent, password string
		status                      int
		marker                      string
	}{
		{"ip-deny", "/", "Blocked", "", 403, securityDenyIP},
		{"ip-allow", "/", "", "", 403, securityDenyIP},
		{"ua-deny", "/", "Blocked", "", 403, securityDenyUA},
		{"ua-deny", "/", "Allowed", password, 204, securityPass},
		{"ua-allow", "/", "", "", 403, securityDenyUA},
		{"ua-allow", "/", "Allowed", "", 204, securityPass},
		{"frequency", "/", "", password, 204, securityPass},
		{"frequency", "/", "", "", 429, securityDenyBan},
		{"frequency", "/", "", "", 429, securityDenyBan},
		{"status", "/status-ban", "", "", 429, securityPass},
		{"status", "/", "", "", 429, securityDenyBan},
		{"auth", "/", "", "", 401, securityAuth},
		{"auth", "/", "", "invalid-password", 401, securityAuth},
		{"auth", "/upstream-401", "", password, 401, securityPass},
		{"plain", "/upstream-403", "", "", 403, securityPass},
		{"plain", "/upstream-429", "", "", 429, securityPass},
		{"redirect", "/", "", "", 302, securityPass},
	} {
		domain := tc.name + ".example.org"
		req, err := http.NewRequest("GET", fmt.Sprintf("https://%s:%d%s?caddygo_security=v1_ip", domain, port, tc.path), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = domain
		req.Header.Set("User-Agent", tc.agent)
		req.Header.Set(securityDecision, securityDenyIP)
		req.Header.Set("Caddygo-Security", securityDenyIP)
		if tc.password != "" {
			req.SetBasicAuth(auth.User, tc.password)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, readErr := io.Copy(io.Discard, res.Body)
		closeErr := res.Body.Close()
		if readErr != nil || closeErr != nil || res.StatusCode != tc.status {
			t.Fatalf("%s%s: status=%d, read=%v, close=%v", domain, tc.path, res.StatusCode, readErr, closeErr)
		}
		if res.Header.Get(securityDecision) != "" || res.Header.Get("Caddygo-Security") != "" {
			t.Fatalf("%s: security marker exposed in response", domain)
		}

		select {
		case entry := <-sink.q:
			var fields map[string]json.RawMessage
			if json.Unmarshal(entry.line, &fields) != nil || string(fields[securityDecision]) != fmt.Sprintf("%q", tc.marker) {
				t.Fatalf("%s%s: marker=%s, want %s", domain, tc.path, fields[securityDecision], tc.marker)
			}
			s, ok := parseAccessLine(entry.line, entry.Port, m.traffic.key)
			if !ok || s.Domain != domain || s.Port != port || s.Path != tc.path || s.Status != tc.status || !s.HasVisitor {
				t.Fatalf("%s: sanitized sample %+v, valid=%t", domain, s, ok)
			}
			if err := json.NewEncoder(&batch).Encode(s); err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s%s: access log missing", domain, tc.path)
		}
	}
	if err := m.persistTraffic(batch.Bytes(), m.traffic.Options); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(batch.String(), "127.0.0.1") || strings.Contains(batch.String(), securityDecision) {
		t.Fatal("raw client IP or marker reached sanitized storage")
	}
	got := readSecurityReport(t, m, fmt.Sprintf("port=%d", port))
	if got.Summary.Requests != 17 || got.Summary.ClientErrors != 13 || got.Summary.Visitors != 1 ||
		got.Security.Known != 17 || got.Security.Blocked != 9 || got.Security.ActiveBannedIPs != 1 {
		t.Fatalf("unexpected report: %+v", got)
	}
	plain := readSecurityReport(t, m, "domain=plain.example.org")
	if plain.Summary.ClientErrors != 2 || plain.Security.Known != 2 || plain.Security.Blocked != 0 || plain.Security.ActiveBannedIPs != 1 {
		t.Fatalf("unexpected filtered report: %+v", plain)
	}
}

func trafficTestTLS(t *testing.T, dir string) (string, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{"*.example.org"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	certPath, keyPath := filepath.Join(dir, "fixture.pem"), filepath.Join(dir, "fixture.key")
	if err := os.WriteFile(certPath, certPEM, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0600); err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certPEM) {
		t.Fatal("fixture certificate is invalid")
	}
	return fmt.Sprintf("tls %q %q", filepath.ToSlash(certPath), filepath.ToSlash(keyPath)), roots
}

type securityReport struct {
	Summary  totals
	Security struct{ Known, Blocked, ActiveBannedIPs int }
}

func readSecurityReport(t *testing.T, m *manager, query string) securityReport {
	t.Helper()
	w := httptest.NewRecorder()
	m.getTraffic(w, httptest.NewRequest("GET", "/api/traffic?"+query, nil))
	var report securityReport
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &report) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	return report
}

func TestTrafficSecurityCoverage(t *testing.T) {
	m := testManager(t)
	o := trafficOptions{Enabled: true, Days: 2, MB: 4}
	m.traffic.Options = o
	second := time.Now().Add(-3 * time.Hour).Unix()
	hour := second / 3600 * 3600
	if _, err := m.db.Exec("INSERT INTO traffic_hours VALUES(?,?,?,?)", hour, "older.example.org", 8080,
		`{"Requests":6,"ClientErrors":6,"Codes":{"403":3,"429":3}}`); err != nil {
		t.Fatal(err)
	}
	var batch bytes.Buffer
	for _, entry := range []struct {
		domain, field string
		want          accessSecurity
	}{
		{"older.example.org", `"v1_ip"`, securityBlocked},
		{"older.example.org", `"v2_ip"`, 0},
		{"older.example.org", `{"value":"v1_ip"}`, 0},
		{"older.example.org", `"v1_auth_pending"`, 0}, // Pending auth can only confirm a local 401.
		{"newer.example.org", `"v1_pass"`, securityPassed},
		{"historical.example.org", "null", 0},
	} {
		line := fmt.Sprintf(`{"ts":%d,"status":403,"request":{"host":%q,"uri":"/","method":"GET"},"caddygo_security":%s}`, second, entry.domain, entry.field)
		s, ok := parseAccessLine([]byte(line), 8080, m.traffic.key)
		if !ok || s.Security != entry.want {
			t.Fatalf("sampling %s: security=%d, valid=%t", entry.field, s.Security, ok)
		}
		if err := json.NewEncoder(&batch).Encode(s); err != nil {
			t.Fatal(err)
		}
	}
	// A sanitized sample produced before the marker existed has no Security field.
	batch.WriteString(fmt.Sprintf(`{"Second":%d,"Domain":"historical.example.org","Path":"/","Method":"GET","Port":8080,"Status":429}`+"\n", second))
	if err := m.persistTraffic(batch.Bytes(), o); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		query          string
		requests       int64
		known, blocked int
	}{
		{"domain=older.example.org&port=8080", 10, 1, 1},
		{"domain=newer.example.org", 1, 1, 0},
		{"domain=historical.example.org", 2, 0, 0},
		{"hours=168", 13, 2, 1},
		{"port=8081", 0, 0, 0},
	} {
		got := readSecurityReport(t, m, tc.query)
		if got.Summary.Requests != tc.requests || got.Summary.ClientErrors != tc.requests ||
			got.Security.Known != tc.known || got.Security.Blocked != tc.blocked {
			t.Errorf("%s: %+v", tc.query, got)
		}
	}
}

func TestActiveBanIPCount(t *testing.T) {
	rule := AutomaticBan{WindowSeconds: 60, Threshold: 1, BanSeconds: 60}
	key, first := acquireBanRuntime("one", rule)
	defer releaseBanRuntime(key)
	key, same := acquireBanRuntime("one", rule)
	defer releaseBanRuntime(key)
	rule.BanSeconds++
	key, second := acquireBanRuntime("one", rule)
	defer releaseBanRuntime(key)
	key, third := acquireBanRuntime("two", rule)
	defer releaseBanRuntime(key)
	now := time.Now()
	ip := netip.MustParseAddr("192.0.2.1")
	for _, runtime := range []*banRuntime{first, same, second, third} {
		runtime.observe(ip, true, true, now)
	}
	third.observe(netip.MustParseAddr("2001:db8::2"), true, true, now)
	third.observe(netip.MustParseAddr("192.0.2.3"), true, true, now.Add(-2*time.Minute))
	rule.Threshold++
	key, pending := acquireBanRuntime("three", rule)
	defer releaseBanRuntime(key)
	pending.observe(netip.MustParseAddr("192.0.2.4"), true, true, now)
	if got := activeBanIPCount(); got != 2 {
		t.Fatalf("active distinct IPs=%d, want 2", got)
	}
	unblockIP("one", ip)
	if got := activeBanIPCount(); got != 2 {
		t.Fatalf("active IPs after unblocking first policy=%d, want 2", got)
	}
	unblockIP("two", ip)
	if got := activeBanIPCount(); got != 1 {
		t.Fatalf("active IPs after unblocking both policies=%d, want 1", got)
	}
}

func TestTrafficSecurityBanDefensiveRejections(t *testing.T) {
	rule := AutomaticBan{WindowSeconds: 60, Threshold: 1, BanSeconds: 60}
	runtime := &banRuntime{rule: rule, clients: make(map[netip.Addr]banClient), nextSweep: time.Now().Add(time.Hour)}
	for i := 0; i < maxBanClients; i++ {
		ip := netip.AddrFrom4([4]byte{192, 0, byte(i >> 8), byte(i)})
		runtime.clients[ip] = banClient{windowStart: time.Now()}
	}
	guard := banGuard{Rule: rule, runtime: runtime}
	for _, tc := range []struct {
		remote string
		status int
	}{
		{"invalid", 403},
		{"198.51.100.1:12345", 429},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = tc.remote
		vars := map[string]any{securityDecision: securityPass}
		r = r.WithContext(context.WithValue(r.Context(), caddyhttp.VarsCtxKey, vars))
		w := httptest.NewRecorder()
		next := caddyhttp.HandlerFunc(func(http.ResponseWriter, *http.Request) error {
			t.Fatal("rejected request reached upstream")
			return nil
		})
		if err := guard.ServeHTTP(w, r, next); err != nil || w.Code != tc.status || vars[securityDecision] != securityDenyBan {
			t.Fatalf("%s: status=%d, decision=%v, err=%v", tc.remote, w.Code, vars[securityDecision], err)
		}
	}
	if len(runtime.clients) != maxBanClients {
		t.Fatal("a defensive rejection changed the tracking table")
	}
}
