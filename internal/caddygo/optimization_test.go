package caddygo

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func optSetup(t *testing.T, m *manager) *http.Cookie {
	t.Helper()
	w := requestTest(t, m, "POST", "/api/auth/setup", `{"username":"testadmin","password":"opt-synthetic-pass","confirmPassword":"opt-synthetic-pass"}`, nil, "")
	if w.Code != 201 {
		t.Fatalf("test setup status %d", w.Code)
	}
	return w.Result().Cookies()[0]
}
func optRecoveryStatus(t *testing.T, m *manager, cookie *http.Cookie, want bool) {
	t.Helper()
	w := requestTest(t, m, "GET", "/api/status", "", cookie, "")
	if w.Code != 200 {
		t.Fatal("status failed")
	}
	var status struct {
		RecoveryRequired bool `json:"recoveryRequired"`
		Reachable        bool `json:"reachable"`
	}
	if e := json.Unmarshal(w.Body.Bytes(), &status); e != nil {
		t.Fatal(e)
	}
	if status.RecoveryRequired != want || status.Reachable == want {
		t.Fatalf("recovery status expected inconsistent=%v, got %+v", want, status)
	}
}
func TestIndependentOptimizationEngine(t *testing.T) {
	m := testManager(t)
	m.skip = false
	m.preview = true
	cookie := optSetup(t, m)
	var calls int
	var failures = map[int]bool{}
	var lastPayload string
	m.loadEngine = func(payload []byte, force bool) error {
		calls++
		if failures[calls] {
			return errors.New("synthetic engine apply failure")
		}
		lastPayload = string(payload)
		return nil
	}
	first := site{ID: "one", Domain: "one.localhost", Upstream: "127.0.0.1:12345", Protocol: "http", ListenScheme: "http", ListenPort: 18081, Enabled: true}
	if e := m.commitSites([]site{first}); e != nil {
		t.Fatal(e)
	}
	if calls != 1 {
		t.Fatalf("initial calls=%d", calls)
	}
	orig := lastPayload
	note := first
	note.Note = "synthetic metadata-only"
	if e := m.commitSites([]site{note}); e != nil {
		t.Fatal(e)
	}
	if calls != 1 || m.sites[0].Note != note.Note {
		t.Fatalf("metadata-only mutation caused load or lost save: calls=%d", calls)
	}
	var dbNote string
	if e := m.db.QueryRow("SELECT note FROM sites WHERE id=?", first.ID).Scan(&dbNote); e != nil || dbNote != note.Note {
		t.Fatal("metadata not persisted", e)
	}
	for i := 0; i < 8; i++ {
		if e := m.commitSites([]site{note}); e != nil {
			t.Fatal(e)
		}
	}
	if calls != 1 {
		t.Fatalf("no-op reload count=%d", calls)
	}
	if e := m.reloadCertificates(m.requests, true); e != nil || calls != 2 {
		t.Fatalf("force did not reload: %d %v", calls, e)
	}
	changed := note
	changed.Upstream = "127.0.0.1:12346"
	if _, e := m.db.Exec("CREATE TRIGGER fail_opt_save BEFORE INSERT ON sites BEGIN SELECT RAISE(ABORT,'synthetic persistence failure'); END"); e != nil {
		t.Fatal(e)
	}
	if e := m.commitSites([]site{changed}); e == nil {
		t.Fatal("simultaneous save failure reported success")
	}
	if calls != 4 || lastPayload != orig || m.sites[0].Upstream != first.Upstream {
		t.Fatalf("successful rollback not authoritative: calls=%d", calls)
	}
	optRecoveryStatus(t, m, cookie, false)
	failures[6] = true
	if e := m.commitSites([]site{changed}); e == nil {
		t.Fatal("double failure reported success")
	}
	if calls != 6 || m.sites[0].Upstream != first.Upstream {
		t.Fatalf("double failure state lost: calls=%d", calls)
	}
	optRecoveryStatus(t, m, cookie, true)
	if e := m.commitSites([]site{changed}); e == nil || calls != 6 {
		t.Fatal("mutation accepted despite inconsistency")
	}
	if e := m.reloadCertificates(m.requests, true); e == nil || calls != 6 {
		t.Fatal("ordinary force bypassed recovery gate")
	}
	if w := requestTest(t, m, "POST", "/api/apply", "{}", cookie, ""); w.Code != 409 || calls != 6 {
		t.Fatal("ordinary apply triggered implicit recovery")
	}
	if w := requestTest(t, m, "POST", "/api/engine/recover", "{}", nil, ""); w.Code != 401 {
		t.Fatal("unauthenticated recovery accepted")
	}
	failures[7] = true
	if w := requestTest(t, m, "POST", "/api/engine/recover", "{}", cookie, ""); w.Code == 200 || calls != 7 {
		t.Fatal("failed recovery falsely succeeded")
	}
	optRecoveryStatus(t, m, cookie, true)
	if _, e := m.db.Exec("DROP TRIGGER fail_opt_save"); e != nil {
		t.Fatal(e)
	}
	if w := requestTest(t, m, "POST", "/api/engine/recover", "{}", cookie, ""); w.Code != 200 || calls != 8 || lastPayload != orig {
		t.Fatalf("recovery failed status=%d calls=%d", w.Code, calls)
	}
	optRecoveryStatus(t, m, cookie, false)
	if w := requestTest(t, m, "POST", "/api/engine/recover", "{}", cookie, ""); w.Code != 409 || calls != 8 {
		t.Fatal("healthy recovery triggered needless reload")
	}
	if e := m.commitSites([]site{changed}); e != nil || calls != 9 {
		t.Fatalf("genuine change not immediate: %v calls=%d", e, calls)
	}
	t.Log("OPT_ENGINE_PASS metadata-only persisted without reload, 8 repeats deduped, force reload, transactional rollback, double-failure gate, unauthorized/failed recovery, successful explicit recovery and later genuine change")
}

func optCertificate(t *testing.T, domain string, start, end time.Time) ([]byte, []byte) {
	t.Helper()
	pub, priv, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: domain}, DNSNames: []string{domain}, NotBefore: start, NotAfter: end, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, e := x509.CreateCertificate(rand.Reader, template, template, pub, priv)
	if e != nil {
		t.Fatal(e)
	}
	key, e := x509.MarshalPKCS8PrivateKey(priv)
	if e != nil {
		t.Fatal(e)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})
}
func TestIndependentOptimizationCertificate(t *testing.T) {
	m := testManager(t)
	m.skip = false
	m.preview = true
	cookie := optSetup(t, m)
	var loads int
	m.loadEngine = func([]byte, bool) error { loads++; return nil }
	now := time.Now().Truncate(time.Second)
	for _, tc := range []struct {
		name           string
		from, to       time.Time
		keyMode        string
		enabled, valid bool
	}{
		{"valid", now.Add(-time.Hour), now.Add(time.Hour), "valid", true, true},
		{"future", now.Add(time.Hour), now.Add(2 * time.Hour), "valid", true, false},
		{"expired", now.Add(-2 * time.Hour), now.Add(-time.Hour), "valid", true, false},
		{"missing", now.Add(-time.Hour), now.Add(time.Hour), "missing", true, false},
		{"malformed", now.Add(-time.Hour), now.Add(time.Hour), "malformed", true, false},
		{"mismatch", now.Add(-time.Hour), now.Add(time.Hour), "mismatch", true, false},
		{"disabled", now.Add(-time.Hour), now.Add(time.Hour), "missing", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			domain := tc.name + ".example.org"
			req := certificateRequest{ID: tc.name, Domain: domain, Provider: "cloudflare", Enabled: tc.enabled}
			m.requests = []certificateRequest{req}
			crt, key := optCertificate(t, domain, tc.from, tc.to)
			p := filepath.Join(m.certStorage, "certificates", "local", domain, domain)
			if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
				t.Fatal(e)
			}
			if e := os.WriteFile(p+".crt", crt, 0600); e != nil {
				t.Fatal(e)
			}
			switch tc.keyMode {
			case "missing":
			case "malformed":
				key = []byte("invalid")
			case "mismatch":
				_, key = optCertificate(t, domain, tc.from, tc.to)
			}
			if tc.keyMode != "missing" {
				if e := os.WriteFile(p+".key", key, 0600); e != nil {
					t.Fatal(e)
				}
			}
			w := requestTest(t, m, "GET", "/api/certificates", "", cookie, "")
			var rows []struct {
				Certificate  certificate
				Downloadable bool
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &rows) != nil || len(rows) != 1 {
				t.Fatal("certificate list response")
			}
			row := rows[0]
			if tc.valid {
				if row.Certificate.State != "active" || !row.Downloadable {
					t.Fatalf("valid not active/downloadable: %+v", row)
				}
			}
			if !tc.valid {
				if row.Certificate.State == "active" || row.Downloadable {
					t.Fatalf("invalid marked active/downloadable: %+v", row)
				}
			}
			if !tc.enabled && row.Certificate.State != "disabled" {
				t.Fatalf("disabled state lost: %+v", row)
			}
			before := loads
			retry := requestTest(t, m, "POST", "/api/certificates/"+tc.name+"/retry", "{}", cookie, "")
			if tc.valid && retry.Code != 200 {
				t.Fatalf("healthy retry status %d", retry.Code)
			}
			if tc.valid && loads != before {
				t.Fatal("valid certificate retry needlessly loaded")
			}
			if tc.enabled && !tc.valid && (retry.Code != 202 || loads != before+1) {
				t.Fatalf("invalid cert cannot retry: status=%d loads=%d", retry.Code, loads-before)
			}
			if !tc.enabled && (retry.Code != 400 || loads != before) {
				t.Fatal("disabled cert retried")
			}
			download := requestTest(t, m, "POST", "/api/certificates/"+tc.name+"/download", `{"currentPassword":"opt-synthetic-pass"}`, cookie, "")
			if (download.Code == 200) != tc.valid {
				t.Fatalf("invalid download status or valid blocked %d", download.Code)
			}
		})
	}
	// Existing disabled apex must not be silently re-enabled when adding wildcard.
	m.requests = []certificateRequest{{ID: "root", Domain: "example.net", Provider: "cloudflare", Enabled: false, CreatedAt: "2027-01-01T00:00:00Z"}}
	w := requestTest(t, m, "POST", "/api/certificates", `{"domain":"*.example.net","provider":"cloudflare","enabled":true,"includeRoot":true}`, cookie, "")
	if w.Code != 200 {
		t.Fatalf("wildcard include root status=%d", w.Code)
	}
	for _, r := range m.requests {
		if r.Domain == "example.net" && r.Enabled {
			t.Fatal("disabled apex unexpectedly enabled")
		}
	}
	t.Log("OPT_CERT_PASS validity, key matching, download and retry matrix plus preserved disabled apex")
}

func TestIndependentOptimizationCookie(t *testing.T) {
	for _, mode := range []struct {
		name        string
		secure, tls bool
		forward     string
		want        bool
	}{{"LAN", false, false, "https", false}, {"explicit", true, false, "http", true}, {"direct", false, true, "http", true}} {
		t.Run(mode.name, func(t *testing.T) {
			m := testManager(t)
			m.secureCookie = mode.secure
			scheme := "http"
			if mode.tls {
				scheme = "https"
			}
			send := func(url string, cookie *http.Cookie) *httptest.ResponseRecorder {
				r := httptest.NewRequest("POST", scheme+"://localhost"+url, strings.NewReader(`{"username":"testadmin","password":"opt-synthetic-pass","confirmPassword":"opt-synthetic-pass"}`))
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("X-Forwarded-Proto", mode.forward)
				if cookie != nil {
					r.AddCookie(cookie)
				}
				w := httptest.NewRecorder()
				m.handler().ServeHTTP(w, r)
				return w
			}
			w := send("/api/auth/setup", nil)
			if w.Code != 201 {
				t.Fatal(w.Code)
			}
			cookies := w.Result().Cookies()
			if len(cookies) != 1 || cookies[0].Secure != mode.want || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
				t.Fatal("cookie secure/trust policy regression")
			}
			w = send("/api/auth/logout", cookies[0])
			if w.Code != 200 || w.Result().Cookies()[0].Secure != mode.want {
				t.Fatal("logout secure attribute inconsistent")
			}
		})
	}
}
