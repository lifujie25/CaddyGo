package caddygo

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTrafficSettingsAndIsolation(t *testing.T) {
	m := testManager(t)
	m.sites = []site{{ID: "one", Domain: "a.example.org", ListenScheme: "http", ListenPort: 8881, Protocol: "http", Upstream: "localhost:9001", Enabled: true}, {ID: "two", Domain: "a.example.org", ListenScheme: "http", ListenPort: 8882, Protocol: "http", Upstream: "localhost:9001", Enabled: true}}
	m.listeners = inferListeners(nil, m.sites)
	if m.traffic.Options.Enabled || strings.Contains(m.config(m.sites), "output caddygo") {
		t.Fatal("enabled by default")
	}
	if w := requestTest(t, m, "GET", "/api/traffic", "", nil, ""); w.Code == 200 {
		t.Fatal("authentication required")
	}
	setup := requestTest(t, m, "POST", "/api/auth/setup", `{"username":"admin","password":"test-only-password","confirmPassword":"test-only-password"}`, nil, "")
	cookie := setup.Result().Cookies()[0]
	set := func(body string, code int) {
		t.Helper()
		w := requestTest(t, m, "PUT", "/api/traffic", body, cookie, "")
		if w.Code != code {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	set(`{"enabled":true,"days":0,"mb":4}`, 400)
	set(`{"enabled":true,"sites":["missing"],"days":2,"mb":4}`, 400)
	set(`{"enabled":true,"sites":["one"],"days":2,"mb":4}`, 400)
	m.skip = false
	m.preview = true
	var engine string
	m.loadEngine = func(data []byte, _ bool) error { engine = string(data); return nil }
	set(`{"enabled":true,"sites":["one"],"days":2,"mb":4}`, 200)
	if !strings.Contains(engine, "caddygo") || !strings.Contains(engine, "8881") || !strings.Contains(engine, "delete") ||
		strings.Count(engine, `"handler":"log_append"`) != 1 {
		t.Fatal("logger configuration")
	}
	config := m.config(m.sites)
	if strings.Count(config, "output caddygo") != 1 || !strings.Contains(config, "output caddygo 8881") {
		t.Fatal(config)
	}
	key := m.traffic.key
	if err := m.loadTraffic(); err != nil || key != m.traffic.key || !m.traffic.Options.Enabled {
		t.Fatal(err)
	}
	if _, err := m.db.Exec("CREATE TRIGGER fail_traffic_settings BEFORE INSERT ON traffic_config BEGIN SELECT RAISE(ABORT,'test rollback'); END"); err != nil {
		t.Fatal(err)
	}
	set(`{"enabled":false,"days":2,"mb":4}`, 500)
	if !m.traffic.Options.Enabled || strings.Count(engine, `"handler":"log_append"`) != 1 {
		t.Fatal("security coverage lost after traffic settings rollback")
	}
	if _, err := m.db.Exec("DROP TRIGGER fail_traffic_settings"); err != nil {
		t.Fatal(err)
	}
	set(`{"enabled":false,"days":2,"mb":4}`, 200)
	if strings.Contains(m.config(m.sites), "output caddygo") || strings.Contains(engine, "log_append") {
		t.Fatal("logger not disabled")
	}
}

func TestTrafficRecoveryRotationAndQuery(t *testing.T) {
	m := testManager(t)
	o := trafficOptions{Enabled: true, Days: 1, MB: 4}
	m.traffic.Options = o
	now := time.Now()
	var buf bytes.Buffer
	for _, port := range []int{8899, 9900} {
		for i := 0; i < 530; i++ {
			s := accessSample{Second: now.Unix(), Method: "GET", Path: "/test", Domain: "a.example.org", Port: port, Status: 502, Seconds: 0.04, Out: 100, HasVisitor: true}
			if err := json.NewEncoder(&buf).Encode(s); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := m.db.Exec("CREATE TRIGGER fail_cursor BEFORE INSERT ON traffic_position BEGIN SELECT RAISE(ABORT,'fail'); END"); err != nil {
		t.Fatal(err)
	}
	if m.persistTraffic(buf.Bytes(), o) == nil {
		t.Fatal("failed cursor must abort")
	}
	var n int
	if err := m.db.QueryRow("SELECT count(*) FROM traffic_hours").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if _, err := m.db.Exec("DROP TRIGGER fail_cursor"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := m.persistTraffic(nil, o); err != nil {
			t.Fatal(err)
		}
	}
	check := func(query string, want int64) {
		t.Helper()
		w := httptest.NewRecorder()
		m.getTraffic(w, httptest.NewRequest("GET", "/api/traffic?"+query, nil))
		var report struct {
			Summary totals
			Series  []totals
		}
		if json.Unmarshal(w.Body.Bytes(), &report) != nil || report.Summary.Requests != want || report.Summary.ServerErrors != want || report.Summary.Out != 100*want {
			t.Fatal(w.Body.String())
		}
		if want > 0 && (report.Summary.Visitors != 1 || report.Summary.P95 != 64) {
			t.Fatal(report.Summary)
		}
	}
	check("port=8899&domain=a.example.org", 530)
	check("domain=no.example.org", 0)
	check("hours=168", 1060)
	for i := 0; i < 5; i++ {
		if err := m.persistTraffic(buf.Bytes(), o); err != nil {
			t.Fatal(err)
		}
	}
	check("", 6360)
	files, _ := filepath.Glob(filepath.Join(m.logDir(), "*.gz"))
	if len(files) == 0 {
		t.Fatal("rotation missing")
	}
	f, err := os.Open(files[0])
	if err != nil {
		t.Fatal(err)
	}
	z, err := gzip.NewReader(f)
	if err != nil {
		if closeErr := f.Close(); closeErr != nil {
			t.Fatalf("gzip reader: %v; close archive: %v", err, closeErr)
		}
		t.Fatal(err)
	}
	archiveBytes, copyErr := io.Copy(io.Discard, z)
	gzipErr := z.Close()
	fileErr := f.Close()
	if copyErr != nil || archiveBytes == 0 || gzipErr != nil || fileErr != nil {
		t.Fatalf("archive read: bytes=%d copy=%v gzip close=%v file close=%v", archiveBytes, copyErr, gzipErr, fileErr)
	}
	old := now.Add(-48 * time.Hour)
	if err := os.Chtimes(files[0], old, old); err != nil {
		t.Fatal(err)
	}
	if err := m.cleanTraffic(o); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(files[0]); !os.IsNotExist(err) {
		t.Fatal("expired archive retained")
	}
}

func TestTrafficQueueAndPrivacy(t *testing.T) {
	m := testManager(t)
	m.traffic.Options = trafficOptions{Enabled: true, Days: 2, MB: 4}
	writer := trafficWriter{Port: 8899, Domain: "one.example.org"}
	line := []byte(`{"ts":1798633568.25,"request":{"host":"one.example.org","uri":"/test?q=PRIVATE","method":"GET","remote_ip":"192.0.2.44","headers":{"Authorization":["PRIVATE"],"Referer":["https://search.example.org/PRIVATE"]}},"resp_headers":{"Set-Cookie":["PRIVATE"]},"status":200}`)
	sink := &logSink{q: make(chan queuedLog, 1), state: &m.traffic}
	currentSink.Store(sink)
	writer.Write(line)
	writer.Write(line)
	currentSink.Store(nil)
	if m.traffic.dropped.Load() != 1 {
		t.Fatal("full queue")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.trafficLoop(ctx) }()
	deadline := time.Now().Add(3 * time.Second)
	for currentSink.Load() == nil && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	writer.Write(line)
	for time.Now().Before(deadline) && len(currentSink.Load().q) > 0 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	paths, _ := filepath.Glob(filepath.Join(m.logDir(), "*.jsonl"))
	if len(paths) != 1 {
		t.Fatal(paths)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil || bytes.Contains(data, []byte("PRIVATE")) || bytes.Contains(data, []byte("192.0.2.44")) || !bytes.Contains(data, []byte("search.example.org")) {
		t.Fatal("unsafe log", err)
	}
}
