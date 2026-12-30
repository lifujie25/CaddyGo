package caddygo

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const runtimeSettingsName = "caddygo-settings.json"

type runtimeSettings struct {
	PanelPort        int    `json:"panelPort"`
	PanelPortDefault string `json:"panelPortDefault,omitempty"`
	IPv4Source       string `json:"ipv4Source"`
	IPv6Source       string `json:"ipv6Source"`
	IPv6Interface    string `json:"ipv6Interface"`
	IPv6Prefix       string `json:"ipv6Prefix"`
}

func readRuntimeSettings(data string) (runtimeSettings, error) {
	var settings runtimeSettings
	if defaultPanelPort() == "" {
		return settings, errors.New("CADDYGO_PORT 必须是 1 到 65535 之间的端口号")
	}
	err := readJSON(filepath.Join(data, runtimeSettingsName), &settings)
	if errors.Is(err, os.ErrNotExist) {
		return settings, nil
	}
	if err == nil {
		err = settings.validate()
	}
	return settings, err
}

func (s runtimeSettings) validate() error {
	if s.PanelPort < 0 || s.PanelPort > 65535 {
		return errors.New("管理端口必须介于 1 和 65535 之间")
	}
	if !validIPSource("A", s.IPv4Source) || !validIPSource("AAAA", s.IPv6Source) {
		return errors.New("公网 IP 查询源无效")
	}
	if len(s.IPv6Interface) > 64 || strings.ContainsAny(s.IPv6Interface, "\x00\r\n/") {
		return errors.New("IPv6 网卡名称无效")
	}
	if s.IPv6Prefix != "" {
		prefix, err := netip.ParsePrefix(s.IPv6Prefix)
		if err != nil || prefix.Bits() < 3 || !publicIPv6Range.Contains(prefix.Masked().Addr()) {
			return errors.New("请输入有效的公网 IPv6 前缀，例如 2400::/32")
		}
	}
	return nil
}

func writeRuntimeSettings(data string, settings runtimeSettings) error {
	file, err := os.CreateTemp(data, ".caddygo-settings-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := json.NewEncoder(file).Encode(settings); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(data, runtimeSettingsName))
}

func panelHost() string {
	if configValue("CONTAINER") == "1" {
		return env("HOST", "0.0.0.0")
	}
	return env("HOST", "127.0.0.1")
}

func defaultPanelPort() string {
	port, err := strconv.ParseUint(env("PORT", "7080"), 10, 16)
	if err != nil || port == 0 {
		return ""
	}
	return strconv.Itoa(int(port))
}

// A panel override applies until the deployment specifies a different default.
func (s *runtimeSettings) normalizePanelPort() {
	defaultPort := defaultPanelPort()
	if strconv.Itoa(s.PanelPort) == defaultPort || (s.PanelPortDefault != "" && s.PanelPortDefault != defaultPort) {
		s.PanelPort = 0
	}
	s.PanelPortDefault = ""
	if s.PanelPort != 0 {
		s.PanelPortDefault = defaultPort
	}
}

func (s runtimeSettings) port() string {
	if s.PanelPort != 0 {
		return strconv.Itoa(s.PanelPort)
	}
	return defaultPanelPort()
}

func (s runtimeSettings) sameDDNS(other runtimeSettings) bool {
	return s.IPv4Source == other.IPv4Source && s.IPv6Source == other.IPv6Source &&
		s.IPv6Interface == other.IPv6Interface && s.IPv6Prefix == other.IPv6Prefix
}

func (m *manager) isPanelPort(port int) bool {
	return strconv.Itoa(port) == m.panelPort || strconv.Itoa(port) == m.runtimeSettings.port()
}

func (m *manager) runtimeSettingsResponse(w http.ResponseWriter) {
	current, _ := strconv.Atoi(m.panelPort)
	configured, _ := strconv.Atoi(m.runtimeSettings.port())
	defaultPort, _ := strconv.Atoi(defaultPanelPort())
	jsonResponse(w, 200, map[string]any{
		"settings": m.runtimeSettings, "currentPort": current, "configuredPort": configured, "defaultPort": defaultPort,
		"restartRequired": current != configured, "ipv4Sources": publicIPSources["A"],
		"ipv6Sources": publicIPSources["AAAA"], "defaultIPv6Interface": configValue("DDNS_IPV6_INTERFACE"),
	})
}

func (m *manager) getRuntimeSettings(w http.ResponseWriter, _ *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runtimeSettingsResponse(w)
}

func (m *manager) updateRuntimeSettings(w http.ResponseWriter, r *http.Request) {
	var next runtimeSettings
	if !authBody(w, r, &next) {
		return
	}
	next.IPv6Interface = strings.TrimSpace(next.IPv6Interface)
	next.IPv6Prefix = strings.TrimSpace(next.IPv6Prefix)
	if err := next.validate(); err != nil {
		fail(w, 400, err.Error())
		return
	}
	next.PanelPortDefault = ""
	next.normalizePanelPort()
	if next.IPv6Prefix != "" && next.IPv6Interface == "" && strings.TrimSpace(configValue("DDNS_IPV6_INTERFACE")) == "" {
		fail(w, 400, "按前缀筛选 IPv6 时请指定网卡")
		return
	}
	m.ddnsMu.Lock()
	defer m.ddnsMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.session(r) {
		fail(w, 401, "登录已过期，请重新登录")
		return
	}
	if next.port() != m.panelPort {
		for _, group := range m.listeners {
			if strconv.Itoa(group.Port) == next.port() {
				fail(w, 409, "管理端口与已配置的代理端口冲突")
				return
			}
		}
		check, err := net.Listen("tcp", net.JoinHostPort(panelHost(), next.port()))
		if err != nil {
			fail(w, 409, "管理端口无法绑定，请检查端口占用或监听权限")
			return
		}
		defer check.Close()
	}
	if err := writeRuntimeSettings(m.data, next); err != nil {
		fail(w, 500, "保存运行设置失败")
		return
	}
	changedDDNS := !next.sameDDNS(m.runtimeSettings)
	m.runtimeSettings = next
	if changedDDNS {
		for _, job := range m.jobs {
			if job.Enabled {
				m.ddnsPending[job.ID] = true
			}
		}
		wake(m.ddnsWake)
	}
	m.runtimeSettingsResponse(w)
}
