package caddygo

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig"
	_ "github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	_ "github.com/caddyserver/caddy/v2/modules/caddyevents"
	_ "github.com/caddyserver/caddy/v2/modules/caddyhttp/reverseproxy"
	_ "github.com/caddyserver/caddy/v2/modules/caddypki"
	_ "github.com/caddyserver/caddy/v2/modules/caddytls"
	_ "github.com/caddyserver/caddy/v2/modules/caddytls/standardstek"
	_ "github.com/caddyserver/caddy/v2/modules/filestorage"

	_ "github.com/caddy-dns/alidns"
	_ "github.com/caddy-dns/cloudflare"
	_ "github.com/caddy-dns/dnspod"
	_ "github.com/caddy-dns/tencentcloud"
)

func adaptEmbedded(config []byte) ([]byte, error) {
	adapter := caddyconfig.GetAdapter("caddyfile")
	if adapter == nil {
		return nil, errors.New("内置 Caddyfile 解析器不可用")
	}
	jsonConfig, _, err := adapter.Adapt(config, map[string]any{})
	return jsonConfig, err
}

func loadEmbedded(config []byte, force bool) error { return caddy.Load(config, force) }
func stopEmbedded()                                { _ = caddy.Stop() }

// Caddy flattens the underlying net.OpError into a string when loading an app.
var listenerBindError = regexp.MustCompile(`listen (tcp|udp)[46]? [^[:space:]]*:([0-9]+): bind: (address already in use|permission denied|operation not permitted)`)

func (m *manager) applyEngine(payload []byte, force bool) error {
	err := m.loadEngine(payload, force)
	if err == nil {
		return nil
	}
	match := listenerBindError.FindStringSubmatch(err.Error())
	if match == nil {
		return errors.New("代理配置应用失败，请检查 DNS 凭据及服务日志")
	}
	protocol := strings.ToUpper(match[1])
	if match[3] == "address already in use" {
		return fmt.Errorf("%s 端口 %s 已被占用，请释放该端口或更换监听端口", protocol, match[2])
	}
	return fmt.Errorf("当前运行用户无权监听 %s 端口 %s，请检查权限或更换监听端口", protocol, match[2])
}

func embeddedCaddyVersion() string {
	version, _ := caddy.Version()
	return version
}
