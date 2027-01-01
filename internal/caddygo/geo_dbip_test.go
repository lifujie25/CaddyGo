package caddygo

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func mmdbEncodeCtrl(buf *bytes.Buffer, kind byte, size int) {
	ctrl := byte(size)
	var extra []byte
	switch {
	case size < 29:
	case size <= 285:
		ctrl = 29
		extra = []byte{byte(size - 29)}
	case size <= 65821:
		ctrl = 30
		value := size - 285
		extra = []byte{byte(value >> 8), byte(value)}
	default:
		ctrl = 31
		value := size - 65821
		extra = []byte{byte(value >> 16), byte(value >> 8), byte(value)}
	}
	if kind >= 8 {
		buf.WriteByte(ctrl)
		buf.WriteByte(kind - 7)
	} else {
		buf.WriteByte(kind<<5 | ctrl)
	}
	buf.Write(extra)
}

func mmdbEncode(buf *bytes.Buffer, value any) {
	switch v := value.(type) {
	case string:
		mmdbEncodeCtrl(buf, 2, len(v))
		buf.WriteString(v)
	case uint16:
		mmdbEncodeCtrl(buf, 5, 2)
		_ = binary.Write(buf, binary.BigEndian, v)
	case uint32:
		mmdbEncodeCtrl(buf, 6, 4)
		_ = binary.Write(buf, binary.BigEndian, v)
	case uint64:
		mmdbEncodeCtrl(buf, 9, 8)
		_ = binary.Write(buf, binary.BigEndian, v)
	case []any:
		mmdbEncodeCtrl(buf, 11, len(v))
		for _, item := range v {
			mmdbEncode(buf, item)
		}
	case map[string]any:
		mmdbEncodeCtrl(buf, 7, len(v))
		for key, item := range v {
			mmdbEncode(buf, key)
			mmdbEncode(buf, item)
		}
	default:
		panic(fmt.Sprintf("unsupported MMDB test value %T", value))
	}
}

func testMMDB(databaseType string, build time.Time, record map[string]any) []byte {
	var data bytes.Buffer
	mmdbEncode(&data, record)
	var meta bytes.Buffer
	mmdbEncode(&meta, map[string]any{
		"binary_format_major_version": uint16(2),
		"binary_format_minor_version": uint16(0),
		"build_epoch":                 uint64(build.Unix()),
		"database_type":               databaseType,
		"description":                 map[string]any{"en": "CaddyGo test database"},
		"ip_version":                  uint16(6),
		"languages":                   []any{"en"},
		"node_count":                  uint32(1),
		"record_size":                 uint16(24),
	})
	var out bytes.Buffer
	out.Write([]byte{0, 0, 17, 0, 0, 17})
	out.Write(make([]byte, 16))
	out.Write(data.Bytes())
	out.Write([]byte("\xab\xcd\xefMaxMind.com"))
	out.Write(meta.Bytes())
	return out.Bytes()
}

func testGzip(data []byte) []byte {
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	_, _ = z.Write(data)
	_ = z.Close()
	return buf.Bytes()
}

type geoTestTransport struct {
	mu      sync.Mutex
	urls    []string
	handler func(*http.Request) (*http.Response, error)
}

func (t *geoTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.urls = append(t.urls, req.URL.String())
	t.mu.Unlock()
	return t.handler(req)
}

func (t *geoTestTransport) requested() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.urls...)
}

func geoResponse(req *http.Request, status int, body []byte) *http.Response {
	return &http.Response{
		StatusCode:    status,
		Status:        fmt.Sprintf("%d", status),
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Header:        make(http.Header),
		Request:       req,
	}
}

func setGeoTransport(t *testing.T, handler func(*http.Request) (*http.Response, error)) *geoTestTransport {
	t.Helper()
	rt := &geoTestTransport{handler: handler}
	previous := geoHTTPClient
	geoHTTPClient = &http.Client{Transport: rt}
	t.Cleanup(func() { geoHTTPClient = previous })
	return rt
}

func geoWaitIdle(t *testing.T, m *manager, kind string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		m.geo.mu.Lock()
		busy := m.geo.slots[kind].Busy
		m.geo.mu.Unlock()
		if !busy {
			m.geo.wg.Wait()
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("GeoIP task did not finish")
}

func geoSetMode(t *testing.T, m *manager, kind, mode string, clean bool) *httptest.ResponseRecorder {
	t.Helper()
	payload := fmt.Sprintf(`{"kind":%q,"mode":%q,"clean":%t}`, kind, mode, clean)
	w := httptest.NewRecorder()
	m.geoSettings(w, httptest.NewRequest("PUT", "/api/geo", strings.NewReader(payload)))
	return w
}

type geoBlockingBody struct {
	reader  *bytes.Reader
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *geoBlockingBody) Read(buf []byte) (int, error) {
	b.once.Do(func() { close(b.started) })
	<-b.release
	return b.reader.Read(buf)
}

func (b *geoBlockingBody) Close() error { return nil }

func geoRecordFor(kind, country, city string, asn uint32) map[string]any {
	switch kind {
	case "Country":
		return map[string]any{"country": map[string]any{"iso_code": country}}
	case "City":
		return map[string]any{
			"country": map[string]any{"iso_code": country},
			"city":    map[string]any{"names": map[string]any{"en": city, "zh-CN": city}},
		}
	default:
		return map[string]any{"autonomous_system_number": asn, "autonomous_system_organization": "Test AS"}
	}
}

func TestGeoDBIPDefaultOffAndNoCredentials(t *testing.T) {
	t.Setenv("CADDYGO_MAXMIND_ACCOUNT_ID", "")
	t.Setenv("CADDYGO_MAXMIND_LICENSE_KEY", "")
	m := testManager(t)
	if _, err := os.Stat(m.geoDir()); !os.IsNotExist(err) {
		t.Fatal("created GeoIP directory by default")
	}
	if w := geoSetMode(t, m, "Country", "auto", false); w.Code != 400 {
		t.Fatalf("legacy auto should still require credentials: %d", w.Code)
	}
	now := time.Now().UTC()
	current, previous := geoDBIPDownloadMonths(now)
	previousMonth, err := time.Parse("2006-01", previous)
	if err != nil {
		t.Fatal(err)
	}
	wantDB := testMMDB("DBIP-Country-Lite", previousMonth, geoRecordFor("Country", "GB", "", 0))
	rt := setGeoTransport(t, func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, current+".mmdb.gz") {
			return geoResponse(req, http.StatusNotFound, nil), nil
		}
		if strings.HasSuffix(req.URL.Path, previous+".mmdb.gz") {
			return geoResponse(req, http.StatusOK, testGzip(wantDB)), nil
		}
		return geoResponse(req, http.StatusBadRequest, nil), nil
	})
	w := geoSetMode(t, m, "Country", "dbip", false)
	if w.Code != 200 {
		t.Fatalf("dbip mode must work without MaxMind credentials: %d %s", w.Code, w.Body.String())
	}
	geoWaitIdle(t, m, "Country")
	urls := rt.requested()
	wantCurrent, _ := geoDBIPURL("Country", current)
	wantPrevious, _ := geoDBIPURL("Country", previous)
	if len(urls) != 2 || urls[0] != wantCurrent || urls[1] != wantPrevious {
		t.Fatalf("unexpected DB-IP URLs: %v", urls)
	}
	s := m.geo.slots["Country"]
	m.geo.mu.Lock()
	status := s.status()
	m.geo.mu.Unlock()
	if status.Mode != "dbip" || status.Source != "DB-IP Lite" || status.State != "已成功" || !strings.Contains(status.Version, previous) || status.Error != "" {
		t.Fatalf("unexpected status: %+v", status)
	}
	if got := m.geo.lookup(netip.MustParseAddr("81.2.69.160")); got.Country != "GB" {
		t.Fatalf("IPv4 lookup failed: %+v", got)
	}
	if got := m.geo.lookup(netip.MustParseAddr("2606:4700::1111")); got.Country != "GB" {
		t.Fatalf("IPv6 lookup failed: %+v", got)
	}
	if len(m.geo.cache) != 2 || m.geo.cache[netip.MustParseAddr("81.2.69.160")].Country != "GB" {
		t.Fatal("cache missing IPv4/IPv6 entries")
	}
	if raw, err := os.ReadFile(filepath.Join(m.geoDir(), "Country.mode")); err != nil || string(raw) != "dbip" {
		t.Fatalf("mode not persisted: %q %v", raw, err)
	}
	m.geo.mu.Lock()
	m.geo.closeReader(s)
	m.geo.mu.Unlock()
	if len(m.geo.cache) != 0 {
		t.Fatal("cache not cleared on close")
	}
	if data, err := os.ReadFile(m.geoPath("Country")); err != nil || !bytes.Equal(data, wantDB) {
		t.Fatal("installed database missing")
	}
	if w := geoSetMode(t, m, "Country", "off", false); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if m.geo.lookup(netip.MustParseAddr("81.2.69.160")) != (geoLocation{}) {
		t.Fatal("lookup succeeded while disabled")
	}
	m.geo.wg.Wait()
}

func TestGeoDBIPMonthlyCheckAndLimitedFallback(t *testing.T) {
	t.Setenv("CADDYGO_MAXMIND_ACCOUNT_ID", "")
	t.Setenv("CADDYGO_MAXMIND_LICENSE_KEY", "")
	now := time.Now().UTC()
	current, previous := geoDBIPDownloadMonths(now)
	urlCurrent, _ := geoDBIPURL("Country", current)
	good := testGzip(testMMDB("DBIP-Country-Lite", now, geoRecordFor("Country", "US", "", 0)))

	t.Run("current month and no redundant download", func(t *testing.T) {
		m := testManager(t)
		rt := setGeoTransport(t, func(req *http.Request) (*http.Response, error) {
			return geoResponse(req, http.StatusOK, good), nil
		})
		if w := geoSetMode(t, m, "Country", "dbip", false); w.Code != 200 {
			t.Fatal(w.Code)
		}
		geoWaitIdle(t, m, "Country")
		if urls := rt.requested(); len(urls) != 1 || urls[0] != urlCurrent {
			t.Fatalf("unexpected URLs: %v", urls)
		}
		if w := geoSetMode(t, m, "Country", "dbip", false); w.Code != 200 {
			t.Fatal(w.Code)
		}
		geoWaitIdle(t, m, "Country")
		if urls := rt.requested(); len(urls) != 1 {
			t.Fatalf("downloaded again without new version: %v", urls)
		}
	})

	t.Run("non-404 errors do not fall back", func(t *testing.T) {
		for _, status := range []int{http.StatusInternalServerError, http.StatusFound, http.StatusForbidden} {
			m := testManager(t)
			rt := setGeoTransport(t, func(req *http.Request) (*http.Response, error) {
				resp := geoResponse(req, status, nil)
				if status == http.StatusFound {
					resp.Header.Set("Location", "https://example.org/injected.mmdb.gz")
				}
				return resp, nil
			})
			if w := geoSetMode(t, m, "Country", "dbip", false); w.Code != 200 {
				t.Fatal(w.Code)
			}
			geoWaitIdle(t, m, "Country")
			if urls := rt.requested(); len(urls) != 1 || urls[0] != urlCurrent {
				t.Fatalf("status %d triggered fallback or wrong URL: %v", status, urls)
			}
			m.geo.mu.Lock()
			st := m.geo.slots["Country"].status()
			m.geo.mu.Unlock()
			if st.State != "更新失败" {
				t.Fatalf("status %d: %+v", status, st)
			}
		}
	})

	t.Run("404 fallback never downgrades existing library", func(t *testing.T) {
		m := testManager(t)
		s := m.geo.slots["Country"]
		s.Mode = "dbip"
		s.dbipMonth = previous
		if err := os.MkdirAll(m.geoDir(), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(m.geoDBIPMonthPath("Country"), []byte(previous), 0600); err != nil {
			t.Fatal(err)
		}
		if err := m.installGeo(context.Background(), "Country", s, bytes.NewReader(testMMDB("DBIP-Country-Lite", now.AddDate(0, -1, -2), geoRecordFor("Country", "FR", "", 0))), "dbip"); err != nil {
			t.Fatal(err)
		}
		rt := setGeoTransport(t, func(req *http.Request) (*http.Response, error) {
			return geoResponse(req, http.StatusNotFound, nil), nil
		})
		if err := m.downloadDBIP(context.Background(), "Country", s); err != nil {
			t.Fatal(err)
		}
		if urls := rt.requested(); len(urls) != 1 || urls[0] != urlCurrent {
			t.Fatalf("fallback downgraded or requested wrong URL: %v", urls)
		}
		if got := m.geo.lookup(netip.MustParseAddr("81.2.69.160")); got.Country != "FR" {
			t.Fatalf("existing library changed: %+v", got)
		}
	})
}

func TestGeoDBIPDownloadMonthsCalendarBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name              string
		now               time.Time
		current, previous string
	}{
		{name: "January", now: time.Date(2025, time.January, 15, 12, 0, 0, 0, time.UTC), current: "2025-01", previous: "2024-12"},
		{name: "March 31", now: time.Date(2025, time.March, 31, 23, 59, 59, 0, time.UTC), current: "2025-03", previous: "2025-02"},
		{name: "end of month", now: time.Date(2025, time.April, 30, 23, 59, 59, 0, time.UTC), current: "2025-04", previous: "2025-03"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current, previous := geoDBIPDownloadMonths(tc.now)
			if current != tc.current || previous != tc.previous {
				t.Fatalf("got current=%s previous=%s, want current=%s previous=%s", current, previous, tc.current, tc.previous)
			}
		})
	}
}

func TestGeoDBIPNeedsUpdateRequiresDatabase(t *testing.T) {
	now := time.Now().UTC()
	current, _ := geoDBIPDownloadMonths(now)
	m := testManager(t)
	s := m.geo.slots["Country"]
	s.Mode = "dbip"
	s.dbipMonth = current
	if err := os.MkdirAll(m.geoDir(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.geoDBIPMonthPath("Country"), []byte(current), 0600); err != nil {
		t.Fatal(err)
	}
	if !m.dbipNeedsUpdate("Country", s) {
		t.Fatal("month sidecar without a database suppressed the update")
	}
	if err := m.installGeo(context.Background(), "Country", s, bytes.NewReader(testMMDB("DBIP-Country-Lite", now, geoRecordFor("Country", "US", "", 0))), "dbip"); err != nil {
		t.Fatal(err)
	}
	if m.dbipNeedsUpdate("Country", s) {
		t.Fatal("healthy current database requires an update")
	}
	m.geo.closeReader(s)
	if err := os.Remove(m.geoPath("Country")); err != nil {
		t.Fatal(err)
	}
	if !m.dbipNeedsUpdate("Country", s) {
		t.Fatal("deleted database did not require an update")
	}
}

func TestGeoDBIPValidationAndPreservesOldDatabase(t *testing.T) {
	now := time.Now().UTC()
	good := testMMDB("DBIP-Country-Lite", now, geoRecordFor("Country", "DE", "", 0))
	zipBomb := func() []byte {
		var buf bytes.Buffer
		z := gzip.NewWriter(&buf)
		chunk := make([]byte, 1<<20)
		for written := 0; written <= geoMax; written += len(chunk) {
			_, _ = z.Write(chunk)
		}
		_ = z.Close()
		return buf.Bytes()
	}
	var tarGz bytes.Buffer
	tz := gzip.NewWriter(&tarGz)
	tw := tar.NewWriter(tz)
	content := testMMDB("DBIP-Country-Lite", now, geoRecordFor("Country", "IT", "", 0))
	_ = tw.WriteHeader(&tar.Header{Name: "dbip-country-lite.mmdb", Mode: 0600, Size: int64(len(content)), Typeflag: tar.TypeReg})
	_, _ = tw.Write(content)
	_ = tw.Close()
	_ = tz.Close()
	corrupt := append([]byte(nil), testMMDB("DBIP-Country-Lite", now, geoRecordFor("Country", "ES", "", 0))...)
	corrupt[6+16+3] ^= 0xff
	cases := []struct {
		name string
		body []byte
	}{
		{"invalid gzip", []byte("not-gzip")},
		{"tar archive", tarGz.Bytes()},
		{"wrong kind", testGzip(testMMDB("DBIP-City-Lite", now, geoRecordFor("City", "JP", "Tokyo", 0)))},
		{"wrong schema", testGzip(testMMDB("DBIP-Country-Lite", now, geoRecordFor("ASN", "", "", 15169)))},
		{"future build", testGzip(testMMDB("DBIP-Country-Lite", now.Add(48*time.Hour), geoRecordFor("Country", "GB", "", 0)))},
		{"epoch build", testGzip(testMMDB("DBIP-Country-Lite", time.Unix(0, 0), geoRecordFor("Country", "GB", "", 0)))},
		{"corrupt mmdb", testGzip(corrupt)},
		{"decompressed limit", zipBomb()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := testManager(t)
			s := m.geo.slots["Country"]
			s.Mode = "dbip"
			_, previous := geoDBIPDownloadMonths(now)
			s.dbipMonth = previous
			if err := os.MkdirAll(m.geoDir(), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(m.geoDBIPMonthPath("Country"), []byte(previous), 0600); err != nil {
				t.Fatal(err)
			}
			if err := m.installGeo(context.Background(), "Country", s, bytes.NewReader(good), "dbip"); err != nil {
				t.Fatal(err)
			}
			rt := setGeoTransport(t, func(req *http.Request) (*http.Response, error) {
				return geoResponse(req, http.StatusOK, tc.body), nil
			})
			if err := m.downloadDBIP(context.Background(), "Country", s); err == nil {
				t.Fatal("accepted invalid database")
			}
			if len(rt.requested()) != 1 {
				t.Fatalf("unexpected URL retry: %v", rt.requested())
			}
			if got := m.geo.lookup(netip.MustParseAddr("81.2.69.160")); got.Country != "DE" || m.geo.slots["Country"].reader == nil {
				t.Fatalf("previous database lost: %+v", got)
			}
		})
	}
	t.Run("compressed limit", func(t *testing.T) {
		m := testManager(t)
		s := m.geo.slots["Country"]
		s.Mode = "dbip"
		setGeoTransport(t, func(req *http.Request) (*http.Response, error) {
			resp := geoResponse(req, http.StatusOK, nil)
			resp.ContentLength = geoDBIPCompressedMax + 1
			return resp, nil
		})
		if err := m.downloadDBIP(context.Background(), "Country", s); err == nil {
			t.Fatal("accepted oversized compressed response")
		}
	})
}

func TestGeoLocalUploadKindsAndModeValidation(t *testing.T) {
	t.Setenv("CADDYGO_MAXMIND_ACCOUNT_ID", "test-account")
	t.Setenv("CADDYGO_MAXMIND_LICENSE_KEY", "test-only-secret-marker")
	m := testManager(t)
	now := time.Now().UTC()
	if w := geoSetMode(t, m, "Country", "local", false); w.Code != 200 {
		t.Fatal(w.Code)
	}
	upload := func(content []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/geo/Country", bytes.NewReader(content))
		req.SetPathValue("kind", "Country")
		w := httptest.NewRecorder()
		m.uploadGeo(w, req)
		return w
	}
	dbip := testMMDB("DBIP-Country-Lite", now.AddDate(0, 0, -45), geoRecordFor("Country", "GB", "", 0))
	if w := upload(dbip); w.Code != 200 {
		t.Fatalf("DB-IP local upload rejected: %d %s", w.Code, w.Body.String())
	}
	if got := m.geo.lookup(netip.MustParseAddr("81.2.69.160")); got.Country != "GB" {
		t.Fatalf("local DB-IP lookup: %+v", got)
	}
	maxmind := testMMDB("GeoIP2-Country", now, geoRecordFor("Country", "US", "", 0))
	if w := upload(maxmind); w.Code != 200 {
		t.Fatalf("MaxMind local upload rejected: %d %s", w.Code, w.Body.String())
	}
	if got := m.geo.lookup(netip.MustParseAddr("81.2.69.160")); got.Country != "US" {
		t.Fatalf("local MaxMind lookup: %+v", got)
	}
	if w := upload(testMMDB("DBIP-City-Lite", now, geoRecordFor("City", "JP", "Tokyo", 0))); w.Code != 400 {
		t.Fatal("accepted wrong-kind upload")
	}
	if got := m.geo.lookup(netip.MustParseAddr("81.2.69.160")); got.Country != "US" {
		t.Fatalf("failed upload replaced database: %+v", got)
	}
	s := m.geo.slots["Country"]
	checkMode := func(mode, databaseType string, build time.Time) error {
		m.geo.mu.Lock()
		s.Mode = mode
		m.geo.mu.Unlock()
		return m.installGeo(context.Background(), "Country", s, bytes.NewReader(testMMDB(databaseType, build, geoRecordFor("Country", "GB", "", 0))), mode)
	}
	if err := checkMode("dbip", "GeoIP2-Country", now); err == nil {
		t.Fatal("dbip mode accepted MaxMind database")
	}
	if err := checkMode("auto", "DBIP-Country-Lite", now); err == nil {
		t.Fatal("auto mode accepted DB-IP database")
	}
	if err := checkMode("auto", "GeoIP2-Country", now); err == nil {
		t.Fatal("auto mode accepted non-GeoLite2 database")
	}
	if err := checkMode("auto", "GeoLite2-Country", now); err != nil {
		t.Fatalf("auto mode rejected valid GeoLite2 database: %v", err)
	}
	if err := checkMode("auto", "GeoLite2-Country", now.AddDate(0, 0, -40)); err == nil {
		t.Fatal("auto mode accepted expired GeoLite2 database")
	}
	if err := checkMode("dbip", "DBIP-Country-Lite", now.AddDate(0, 0, -45)); err != nil {
		t.Fatalf("dbip mode should not apply MaxMind 29-day expiration: %v", err)
	}
}

func TestGeoLegacyAutoDownloadPreserved(t *testing.T) {
	t.Setenv("CADDYGO_MAXMIND_ACCOUNT_ID", "test-account")
	t.Setenv("CADDYGO_MAXMIND_LICENSE_KEY", "test-only-secret-marker")
	m := testManager(t)
	now := time.Now().UTC()
	var tarGz bytes.Buffer
	tz := gzip.NewWriter(&tarGz)
	tw := tar.NewWriter(tz)
	content := testMMDB("GeoLite2-Country", now, geoRecordFor("Country", "CA", "", 0))
	_ = tw.WriteHeader(&tar.Header{Name: "GeoLite2-Country_20261230/GeoLite2-Country.mmdb", Mode: 0600, Size: int64(len(content)), Typeflag: tar.TypeReg})
	_, _ = tw.Write(content)
	_ = tw.Close()
	_ = tz.Close()
	rt := setGeoTransport(t, func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "download.maxmind.com" {
			return geoResponse(req, http.StatusBadRequest, nil), nil
		}
		user, pass, ok := req.BasicAuth()
		if !ok || user != "test-account" || pass != "test-only-secret-marker" {
			return geoResponse(req, http.StatusUnauthorized, nil), nil
		}
		if req.Method == "HEAD" {
			resp := geoResponse(req, http.StatusOK, nil)
			resp.Header.Set("Last-Modified", now.AddDate(0, 0, -1).UTC().Format(http.TimeFormat))
			return resp, nil
		}
		return geoResponse(req, http.StatusOK, tarGz.Bytes()), nil
	})
	if w := geoSetMode(t, m, "Country", "auto", false); w.Code != 200 {
		t.Fatal(w.Code)
	}
	geoWaitIdle(t, m, "Country")
	if len(rt.requested()) != 2 || !strings.HasPrefix(rt.requested()[0], "https://download.maxmind.com/") {
		t.Fatalf("unexpected MaxMind requests: %v", rt.requested())
	}
	m.geo.mu.Lock()
	status := m.geo.slots["Country"].status()
	m.geo.mu.Unlock()
	if !strings.HasPrefix(status.Version, "GeoLite2-Country") || status.State != "已成功" || strings.Contains(status.Error, "test-only-secret-marker") {
		t.Fatalf("unexpected legacy status: %+v", status)
	}
	if got := m.geo.lookup(netip.MustParseAddr("81.2.69.160")); got.Country != "CA" {
		t.Fatalf("legacy lookup: %+v", got)
	}
}

func TestGeoCancelReplaceAndConcurrency(t *testing.T) {
	now := time.Now().UTC()
	first := testMMDB("DBIP-Country-Lite", now.AddDate(0, -1, 0), geoRecordFor("Country", "GB", "", 0))
	second := testMMDB("DBIP-Country-Lite", now, geoRecordFor("Country", "FR", "", 0))
	m := testManager(t)
	s := m.geo.slots["Country"]
	s.Mode = "dbip"
	if err := os.MkdirAll(m.geoDir(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := m.installGeo(context.Background(), "Country", s, bytes.NewReader(first), "dbip"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.installGeo(ctx, "Country", s, bytes.NewReader(second), "dbip"); err == nil {
		t.Fatal("cancelled install succeeded")
	}
	if got := m.geo.lookup(netip.MustParseAddr("81.2.69.160")); got.Country != "GB" {
		t.Fatalf("cancelled install replaced database: %+v", got)
	}
	if runtime.GOOS == "windows" {
		handle, err := os.Open(m.geoPath("Country"))
		if err != nil {
			t.Fatal(err)
		}
		err = m.installGeo(context.Background(), "Country", s, bytes.NewReader(second), "dbip")
		handle.Close()
		if err == nil {
			t.Fatal("Windows allowed replacing open mmap file")
		}
		if got := m.geo.lookup(netip.MustParseAddr("81.2.69.160")); got.Country != "GB" || s.reader == nil {
			t.Fatalf("Windows replacement lost old database: %+v", got)
		}
	}
	if err := m.installGeo(context.Background(), "Country", s, bytes.NewReader(second), "dbip"); err != nil {
		t.Fatalf("replacement failed: %v", err)
	}
	if got := m.geo.lookup(netip.MustParseAddr("81.2.69.160")); got.Country != "FR" {
		t.Fatalf("reopened database not used: %+v", got)
	}
	setGeoTransport(t, func(req *http.Request) (*http.Response, error) {
		return geoResponse(req, http.StatusNotFound, nil), nil
	})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 30; j++ {
				_ = m.geo.lookup(netip.MustParseAddr("81.2.69.160"))
			}
		}()
	}
	for _, mode := range []string{"off", "local", "dbip", "off", "dbip"} {
		if w := geoSetMode(t, m, "Country", mode, false); w.Code != 200 {
			t.Fatalf("mode %s: %d %s", mode, w.Code, w.Body.String())
		}
	}
	wg.Wait()
	geoWaitIdle(t, m, "Country")
}

func TestGeoStartModeChangeRace(t *testing.T) {
	m := testManager(t)
	setGeoTransport(t, func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	for i := 0; i < 20; i++ {
		if w := geoSetMode(t, m, "Country", "dbip", false); w.Code != 200 {
			t.Fatalf("start %d: %d %s", i, w.Code, w.Body.String())
		}
		if w := geoSetMode(t, m, "Country", "off", false); w.Code != 200 {
			t.Fatalf("stop %d: %d %s", i, w.Code, w.Body.String())
		}
		geoWaitIdle(t, m, "Country")
	}
	m.geo.mu.Lock()
	status := m.geo.slots["Country"].status()
	cancel := m.geo.slots["Country"].cancel
	m.geo.mu.Unlock()
	if status.Mode != "off" || status.Busy || status.Error != "" || cancel != nil {
		t.Fatalf("unexpected status after cancellation: %+v", status)
	}
}

func TestGeoCancelledDownloadDoesNotPolluteReplacement(t *testing.T) {
	m := testManager(t)
	now := time.Now().UTC()
	oldBody := testGzip(testMMDB("DBIP-Country-Lite", now.AddDate(0, -1, 0), geoRecordFor("Country", "GB", "", 0)))
	newBody := testGzip(testMMDB("DBIP-Country-Lite", now, geoRecordFor("Country", "FR", "", 0)))
	oldStarted := make(chan struct{})
	oldRelease := make(chan struct{})
	var releaseOnce sync.Once
	releaseOld := func() { releaseOnce.Do(func() { close(oldRelease) }) }
	t.Cleanup(releaseOld)
	var requestMu sync.Mutex
	requestCount := 0
	setGeoTransport(t, func(req *http.Request) (*http.Response, error) {
		requestMu.Lock()
		requestCount++
		current := requestCount
		requestMu.Unlock()
		if current == 1 {
			resp := geoResponse(req, http.StatusOK, oldBody)
			resp.Body = &geoBlockingBody{reader: bytes.NewReader(oldBody), started: oldStarted, release: oldRelease}
			return resp, nil
		}
		return geoResponse(req, http.StatusOK, newBody), nil
	})
	if w := geoSetMode(t, m, "Country", "dbip", false); w.Code != 200 {
		t.Fatalf("start old task: %d %s", w.Code, w.Body.String())
	}
	select {
	case <-oldStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("old task did not read its response")
	}
	if w := geoSetMode(t, m, "Country", "off", false); w.Code != 200 {
		t.Fatalf("cancel old task: %d %s", w.Code, w.Body.String())
	}
	if w := geoSetMode(t, m, "Country", "dbip", false); w.Code != 200 {
		t.Fatalf("start replacement: %d %s", w.Code, w.Body.String())
	}
	s := m.geo.slots["Country"]
	m.geo.mu.Lock()
	newTask := s.task
	m.geo.mu.Unlock()
	deadline := time.Now().Add(5 * time.Second)
	for {
		m.geo.mu.Lock()
		busy := s.Busy
		m.geo.mu.Unlock()
		if !busy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("replacement task did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := m.geo.lookup(netip.MustParseAddr("81.2.69.160")); got.Country != "FR" {
		t.Fatalf("replacement database not installed: %+v", got)
	}
	m.geo.mu.Lock()
	newBytes := s.Bytes
	m.geo.mu.Unlock()
	releaseOld()
	done := make(chan struct{})
	go func() {
		m.geo.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled task did not finish")
	}
	m.geo.mu.Lock()
	status := s.status()
	task := s.task
	cancel := s.cancel
	m.geo.mu.Unlock()
	if task != newTask || status.Mode != "dbip" || status.Busy || status.Error != "" || status.Bytes != newBytes || cancel != nil {
		t.Fatalf("old task polluted replacement: task=%d want=%d status=%+v bytes=%d want=%d", task, newTask, status, status.Bytes, newBytes)
	}
	if got := m.geo.lookup(netip.MustParseAddr("81.2.69.160")); got.Country != "FR" {
		t.Fatalf("old task replaced database: %+v", got)
	}
	requestMu.Lock()
	count := requestCount
	requestMu.Unlock()
	if count != 2 {
		t.Fatalf("unexpected request count: %d", count)
	}
}

func TestGeoCancelledUploadResponseAndIsolation(t *testing.T) {
	now := time.Now().UTC()
	oldDB := testMMDB("GeoIP2-Country", now, geoRecordFor("Country", "GB", "", 0))
	newDB := testMMDB("GeoIP2-Country", now, geoRecordFor("Country", "FR", "", 0))
	for _, replace := range []bool{false, true} {
		name := "disabled"
		if replace {
			name = "replaced"
		}
		t.Run(name, func(t *testing.T) {
			m := testManager(t)
			if w := geoSetMode(t, m, "Country", "local", false); w.Code != http.StatusOK {
				t.Fatalf("enable local upload: %d %s", w.Code, w.Body.String())
			}
			started := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			releaseOld := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(releaseOld)
			body := &geoBlockingBody{reader: bytes.NewReader(oldDB), started: started, release: release}
			req := httptest.NewRequest("POST", "/api/geo/Country", body)
			req.SetPathValue("kind", "Country")
			response := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				m.uploadGeo(response, req)
				close(done)
			}()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("old upload did not start reading")
			}
			if w := geoSetMode(t, m, "Country", "off", false); w.Code != http.StatusOK {
				t.Fatalf("cancel old upload: %d %s", w.Code, w.Body.String())
			}
			if replace {
				if w := geoSetMode(t, m, "Country", "local", false); w.Code != http.StatusOK {
					t.Fatalf("enable replacement upload: %d %s", w.Code, w.Body.String())
				}
				newReq := httptest.NewRequest("POST", "/api/geo/Country", bytes.NewReader(newDB))
				newReq.SetPathValue("kind", "Country")
				newResponse := httptest.NewRecorder()
				m.uploadGeo(newResponse, newReq)
				if newResponse.Code != http.StatusOK {
					t.Fatalf("replacement upload failed: %d %s", newResponse.Code, newResponse.Body.String())
				}
				if got := m.geo.lookup(netip.MustParseAddr("81.2.69.160")); got.Country != "FR" {
					t.Fatalf("replacement database not installed: %+v", got)
				}
			}

			s := m.geo.slots["Country"]
			m.geo.mu.Lock()
			wantStatus := s.status()
			wantTask := s.task
			m.geo.mu.Unlock()
			var wantFile []byte
			if replace {
				var err error
				wantFile, err = os.ReadFile(m.geoPath("Country"))
				if err != nil {
					t.Fatal(err)
				}
			} else if _, err := os.Stat(m.geoPath("Country")); !os.IsNotExist(err) {
				t.Fatalf("cancelled upload installed a database: %v", err)
			}

			releaseOld()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("cancelled upload did not finish")
			}
			if response.Code >= 200 && response.Code < 300 {
				t.Fatalf("cancelled upload reported success: %d %s", response.Code, response.Body.String())
			}
			m.geo.mu.Lock()
			gotStatus := s.status()
			gotTask := s.task
			gotCancel := s.cancel
			m.geo.mu.Unlock()
			if gotStatus != wantStatus || gotTask != wantTask || gotCancel != nil {
				t.Fatalf("old upload polluted current task: task=%d want=%d status=%+v want=%+v", gotTask, wantTask, gotStatus, wantStatus)
			}
			if replace {
				gotFile, err := os.ReadFile(m.geoPath("Country"))
				if err != nil || !bytes.Equal(gotFile, wantFile) {
					t.Fatalf("old upload replaced current database: %v", err)
				}
				if got := m.geo.lookup(netip.MustParseAddr("81.2.69.160")); got.Country != "FR" {
					t.Fatalf("old upload replaced current lookup: %+v", got)
				}
			} else if _, err := os.Stat(m.geoPath("Country")); !os.IsNotExist(err) {
				t.Fatalf("cancelled upload installed a database: %v", err)
			}
		})
	}
}

func TestGeoAttributionInAssets(t *testing.T) {
	m := testManager(t)
	page := requestTest(t, m, "GET", "/", "", nil, "").Body.String()
	trafficStart := strings.Index(page, `id="traffic"`)
	geoStart := strings.Index(page, `id="geo-settings-panel"`)
	if trafficStart < 0 || geoStart < 0 || trafficStart >= geoStart {
		t.Fatal("traffic or GeoIP settings section missing")
	}
	for name, segment := range map[string]string{"traffic": page[trafficStart:geoStart], "settings": page[geoStart:]} {
		if !strings.Contains(segment, `href="https://db-ip.com"`) {
			t.Fatalf("%s section missing clickable DB-IP attribution", name)
		}
	}
	app := requestTest(t, m, "GET", "/app.js", "", nil, "").Body.String()
	for _, token := range []string{`data-mode="dbip"`, `s.State`, `s.Source`, `开启并下载（DB-IP 免账号）`} {
		if !strings.Contains(app, token) {
			t.Fatalf("app.js missing %s", token)
		}
	}
}

func TestGeoLoopExpirationOnlyForMaxMind(t *testing.T) {
	t.Setenv("CADDYGO_MAXMIND_ACCOUNT_ID", "")
	t.Setenv("CADDYGO_MAXMIND_LICENSE_KEY", "")
	now := time.Now().UTC()
	for _, tc := range []struct {
		name    string
		mode    string
		dbType  string
		removed bool
	}{
		{"dbip kept after 45 days", "dbip", "DBIP-Country-Lite", false},
		{"geolite2 expired after 40 days", "auto", "GeoLite2-Country", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := testManager(t)
			s := m.geo.slots["Country"]
			s.Mode = tc.mode
			if err := os.MkdirAll(m.geoDir(), 0700); err != nil {
				t.Fatal(err)
			}
			days := 45
			if tc.removed {
				days = 40
			}
			data := testMMDB(tc.dbType, now.AddDate(0, 0, -days), geoRecordFor("Country", "GB", "", 0))
			if err := os.WriteFile(m.geoPath("Country"), data, 0600); err != nil {
				t.Fatal(err)
			}
			if tc.mode == "dbip" {
				current := now.Format("2006-01")
				s.dbipMonth = current
				if err := os.WriteFile(m.geoDBIPMonthPath("Country"), []byte(current), 0600); err != nil {
					t.Fatal(err)
				}
			}
			m.openGeo("Country", s)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				m.geoLoop(ctx)
				close(done)
			}()
			time.Sleep(50 * time.Millisecond)
			cancel()
			<-done
			_, err := os.Stat(m.geoPath("Country"))
			if tc.removed != os.IsNotExist(err) {
				t.Fatalf("unexpected file state: removed=%t err=%v", tc.removed, err)
			}
		})
	}
}
