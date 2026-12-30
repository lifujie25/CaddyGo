package caddygo

import (
	"bytes"
	"context"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"testing"
)

func TestGeoPrivacyAndFailure(t *testing.T) {
	m := testManager(t)
	t.Setenv("CADDYGO_MAXMIND_ACCOUNT_ID", "")
	t.Setenv("CADDYGO_MAXMIND_LICENSE_KEY", "test-only-marker")
	settings := func(mode string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		m.geoSettings(w, httptest.NewRequest("PUT", "/api/geo", strings.NewReader(`{"kind":"Country","mode":"`+mode+`"}`)))
		if w.Code != want || strings.Contains(w.Body.String(), "test-only-marker") {
			t.Fatal(w.Code)
		}
	}
	if _, err := os.Stat(m.geoDir()); !os.IsNotExist(err) {
		t.Fatal("created GeoIP directory by default")
	}
	settings("auto", 400)
	settings("local", 200)
	if err := os.WriteFile(m.geoPath("Country"), []byte("prior"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.installGeo(context.Background(), "Country", m.geo.slots["Country"], strings.NewReader("invalid"), "local"); err == nil {
		t.Fatal("accepted invalid database")
	}
	if data, err := os.ReadFile(m.geoPath("Country")); err != nil || !bytes.Equal(data, []byte("prior")) {
		t.Fatal("replaced previous database")
	}
	settings("off", 200)
	if m.geo.lookup(netip.MustParseAddr("81.2.69.160")) != (geoLocation{}) {
		t.Fatal("lookup while disabled")
	}
}

// Optional public MaxMind-DB test fixture, never included in releases.
func TestGeoPublicCountry(t *testing.T) {
	path := os.Getenv("CADDYGO_TEST_COUNTRY_FIXTURE")
	if path == "" {
		t.Skip("set CADDYGO_TEST_COUNTRY_FIXTURE to GeoIP2-Country-Test.mmdb")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	m := testManager(t)
	if err = os.MkdirAll(m.geoDir(), 0700); err != nil {
		t.Fatal(err)
	}
	slot := m.geo.slots["Country"]
	slot.Mode = "local"
	if err = m.installGeo(context.Background(), "Country", slot, f, "local"); err != nil {
		t.Fatal(err)
	}
	defer m.geo.closeReader(slot)
	ip := netip.MustParseAddr("81.2.69.160")
	if got := m.geo.lookup(ip); got.Country != "GB" {
		t.Fatalf("%+v", got)
	}
	if len(m.geo.cache) != 1 {
		t.Fatal("cache")
	}
	s, ok := parseAccessLine([]byte(`{"ts":1798633568,"status":200,"request":{"host":"a.example.org","client_ip":"81.2.69.160","uri":"/"}}`), 8899, m.traffic.key, &m.geo)
	if !ok || s.Location == nil || s.Location.Country != "GB" {
		t.Fatal("log enrichment")
	}
	var b trafficBucket
	b.add(s)
	if b.Countries["GB"] != 1 {
		t.Fatal("country counts")
	}
}
