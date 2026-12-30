package caddygo

import (
	"errors"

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

func embeddedCaddyVersion() string {
	version, _ := caddy.Version()
	return version
}
