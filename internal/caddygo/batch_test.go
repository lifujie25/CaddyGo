package caddygo

import (
	"strings"
	"testing"
)

func TestBatchAPI(t *testing.T) {
	m := testManager(t)
	setup := requestTest(t, m, "POST", "/api/auth/setup", `{"username":"admin","password":"test-only-password","confirmPassword":"test-only-password"}`, nil, "")
	cookie := setup.Result().Cookies()[0]
	post := func(path, data string, want int) string {
		t.Helper()
		w := requestTest(t, m, "POST", "/api/"+path, data, cookie, "")
		if w.Code != want {
			t.Fatalf("%d: %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	post("listeners", `{"port":8899,"scheme":"https"}`, 201)
	data := `{"listenPort":8899,"listenScheme":"https","rules":[{"domain":"A.example.org","upstream":"localhost:1234","upstreamProtocol":"https","enabled":true},{"domain":"b.example.org","upstream":"localhost:5678","upstreamProtocol":"http","enabled":false}]}`
	path := "sites/batch?apply=true"
	post("sites/batch", data, 200)
	post(path, strings.Replace(data, "8899", "443", 1), 409)
	post(path, strings.Replace(data, "b.example", "a.example", 1), 400)
	post(path, strings.Replace(data, "5678", "0", 1), 400)
	post(path, strings.Replace(data, "enabled", "unsupported", 1), 400)
	if len(m.sites) != 0 {
		t.Fatal("preview or invalid batch changed sites")
	}
	if _, err := m.db.Exec("CREATE TRIGGER reject_second BEFORE INSERT ON sites WHEN NEW.domain='b.example.org' BEGIN SELECT RAISE(ABORT,'test'); END"); err != nil {
		t.Fatal(err)
	}
	m.skip = false
	m.preview = true
	var loads []string
	m.loadEngine = func(payload []byte, _ bool) error {
		loads = append(loads, string(payload))
		return nil
	}
	post(path, data, 400)
	if len(loads) != 2 || !strings.Contains(loads[0], "a.example.org") || strings.Contains(loads[1], "a.example.org") {
		t.Fatalf("expected one apply and one rollback, got %d loads", len(loads))
	}
	var n int
	if err := m.db.QueryRow("SELECT count(*) FROM sites").Scan(&n); err != nil || n != 0 || len(m.sites) != 0 {
		t.Fatalf("rollback: %d %v", n, err)
	}
	if _, err := m.db.Exec("DROP TRIGGER reject_second"); err != nil {
		t.Fatal(err)
	}
	post(path, data, 200)
	post(path, data, 400)
	if len(m.sites) != 2 || m.sites[0].port() != 8899 || m.sites[1].Enabled || m.sites[0].Protocol != "https" {
		t.Fatal(m.sites)
	}
}
