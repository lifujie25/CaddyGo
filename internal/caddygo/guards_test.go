package caddygo

import (
	"encoding/json"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestGuardLifecycle(t *testing.T) {
	m := testManager(t)
	setup := requestTest(t, m, "POST", "/api/auth/setup", `{"username":"admin","password":"test-only-password","confirmPassword":"test-only-password"}`, nil, "")
	cookie := setup.Result().Cookies()[0]
	send := func(method, path, data string, want int) string {
		t.Helper()
		w := requestTest(t, m, method, "/api/"+path, data, cookie, "")
		if w.Code != want || strings.Contains(w.Body.String(), "test-only-guard") {
			t.Fatalf("unexpected response %d for %s", w.Code, path)
		}
		return w.Body.String()
	}
	const payload = `{"domain":"guard.example.org","listenPort":9443,"listenScheme":"https","upstream":"localhost:8012","protection":{"user":"example","enabled":true,"password":"test-only-guard","mode":"allow","list":"Client/1.0\nDemo Client"}}`
	send("POST", "sites", strings.Replace(payload, "https", "http", 1), 400)
	send("POST", "sites", strings.Replace(payload, "Client/1.0", "bad{value}", 1), 400)
	body := send("POST", "sites", payload, 201)
	s := m.sites[0]
	hash := s.Guard.Hash
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte("test-only-guard")) != nil {
		t.Fatal("hash mismatch")
	}
	for _, response := range []string{body, send("GET", "sites", "", 200), send("POST", "apply", "{}", 200)} {
		if strings.Contains(response, hash) {
			t.Fatal("credential leak")
		}
	}
	cfg := m.config(m.sites)
	if !strings.Contains(cfg, "not header_regexp") || !strings.Contains(cfg, "header_up -Authorization") || !strings.Contains(cfg, "basic_auth bcrypt") {
		t.Fatal("missing protection")
	}
	if _, err := adaptEmbedded([]byte(cfg)); err != nil {
		t.Fatal(err)
	}
	send("PUT", "listeners/9443", `{"port":9443,"scheme":"http"}`, 400)
	send("PUT", "sites/"+s.ID, strings.Replace(payload, "test-only-guard", "", 1), 200)
	if m.sites[0].Guard.Hash != hash {
		t.Fatal("blank password replaced hash")
	}
	send("GET", "backup", "", 400)
	export := send("POST", "config/export", `{"currentPassword":"test-only-password"}`, 200)
	var backup configurationBackup
	if json.Unmarshal([]byte(export), &backup) != nil || backup.Version != 2 || backup.validate() != nil || backup.Sites[0].Guard != s.Guard {
		t.Fatal("protected export")
	}
	reopened, err := newManager(m.data)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.db.Close()
	if reopened.sites[0].Guard != s.Guard {
		t.Fatal("not persisted")
	}
	send("PUT", "sites/"+s.ID, `{"domain":"guard.example.org","listenPort":9443,"upstream":"localhost:8012","protection":{"enabled":false}}`, 200)
	if strings.Contains(m.config(m.sites), "Authorization") || m.sites[0].Guard != (siteGuard{}) {
		t.Fatal("disabled guard affected upstream")
	}
}
