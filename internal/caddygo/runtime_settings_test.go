package caddygo

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
)

func TestDeploymentPanelPort(t *testing.T) {
	data := t.TempDir()
	for _, invalid := range []string{"0", "65536", "-1", "http"} {
		t.Setenv("CADDYGO_PORT", invalid)
		if _, err := readRuntimeSettings(data); err == nil {
			t.Fatalf("accepted invalid deployment port %q", invalid)
		}
	}
	t.Setenv("CADDYGO_PORT", "07080")
	settings, err := readRuntimeSettings(data)
	if err != nil || settings.port() != "7080" {
		t.Fatalf("expected normalized port 7080, got %q, %v", settings.port(), err)
	}
}

func TestRuntimeSettingsPersistence(t *testing.T) {
	t.Setenv("CADDYGO_HOST", "127.0.0.1")
	t.Setenv("CADDYGO_PORT", "17080")
	m := testManager(t)
	for _, path := range []string{"/api/settings", "/api/ddns/history"} {
		if w := requestTest(t, m, "GET", path, "", nil, ""); w.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous GET %s: HTTP %d", path, w.Code)
		}
	}
	setup := requestTest(t, m, "POST", "/api/auth/setup", `{"username":"admin","password":"test-only-password","confirmPassword":"test-only-password"}`, nil, "")
	if setup.Code != http.StatusCreated {
		t.Fatalf("setup: HTTP %d", setup.Code)
	}
	cookie := setup.Result().Cookies()[0]
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	port := occupied.Addr().(*net.TCPAddr).Port
	payload := fmt.Sprintf(`{"panelPort":%d,"ipv4Source":"aws","ipv6Interface":"eth0","ipv6Prefix":"2400::/32"}`, port)
	if w := requestTest(t, m, "PUT", "/api/settings", payload, cookie, ""); w.Code != http.StatusConflict {
		t.Fatalf("occupied port: HTTP %d, %s", w.Code, w.Body)
	}
	if err := occupied.Close(); err != nil {
		t.Fatal(err)
	}
	w := requestTest(t, m, "PUT", "/api/settings", payload, cookie, "")
	var response struct {
		Settings        runtimeSettings
		CurrentPort     int
		ConfiguredPort  int
		DefaultPort     int
		RestartRequired bool
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil ||
		response.CurrentPort != 17080 || response.ConfiguredPort != port || response.DefaultPort != 17080 || !response.RestartRequired {
		t.Fatalf("settings response: HTTP %d, %s", w.Code, w.Body)
	}
	if w := requestTest(t, m, "POST", "/api/listeners", fmt.Sprintf(`{"port":%d,"scheme":"http","enabled":true}`, port), cookie, ""); w.Code == http.StatusCreated {
		t.Fatal("the pending panel port was accepted as a proxy listener")
	}
	info, err := os.Stat(filepath.Join(m.data, runtimeSettingsName))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("settings file permissions: %v", info.Mode().Perm())
	}
	reloaded, err := newManager(m.data)
	if err != nil {
		t.Fatal(err)
	}
	defer reloaded.db.Close()
	if reloaded.panelPort != strconv.Itoa(port) || reloaded.runtimeSettings != response.Settings {
		t.Fatal("saved port or DDNS settings were lost on reload")
	}

	t.Setenv("CADDYGO_PORT", "17180")
	changedDeployment, err := newManager(m.data)
	if err != nil {
		t.Fatal(err)
	}
	defer changedDeployment.db.Close()
	if changedDeployment.panelPort != "17180" || changedDeployment.runtimeSettings.PanelPort != 0 ||
		!changedDeployment.runtimeSettings.sameDDNS(response.Settings) {
		t.Fatal("changed deployment port did not supersede the override or retain DDNS settings")
	}
}
