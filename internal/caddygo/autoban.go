package caddygo

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
)

// AutomaticBan describes one fixed-duration observation window per client IP.
type AutomaticBan struct {
	WindowSeconds int      `json:"windowSeconds"`
	Threshold     int      `json:"threshold"`
	BanSeconds    int      `json:"banSeconds"`
	Methods       []string `json:"methods,omitempty"`
	PathPrefixes  []string `json:"pathPrefixes,omitempty"`
	StatusCodes   []int    `json:"statusCodes,omitempty"`
	UserAgents    []string `json:"userAgents,omitempty"`
}

func normalizeAutomaticBan(rule AutomaticBan) (AutomaticBan, error) {
	if rule.WindowSeconds < 1 || rule.WindowSeconds > 3600 || rule.Threshold < 1 || rule.Threshold > 10000 ||
		rule.BanSeconds < 1 || rule.BanSeconds > 604800 {
		return rule, errors.New("检测窗口为 1–3600 秒，次数为 1–10000，封禁时长为 1–604800 秒")
	}
	methods := map[string]bool{"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "OPTIONS": true, "CONNECT": true, "TRACE": true}
	if len(rule.Methods) > len(methods) || len(rule.PathPrefixes) > 50 || len(rule.StatusCodes) > 50 || len(rule.UserAgents) > 50 {
		return rule, errors.New("自动封禁匹配条件数量超出限制")
	}
	cleanMethods := []string{}
	seenMethods := map[string]bool{}
	for _, method := range rule.Methods {
		method = strings.ToUpper(strings.TrimSpace(method))
		if !methods[method] {
			return rule, errors.New("HTTP 请求方法无效")
		}
		if !seenMethods[method] {
			cleanMethods = append(cleanMethods, method)
			seenMethods[method] = true
		}
	}
	sort.Strings(cleanMethods)
	rule.Methods = cleanMethods
	cleanPaths := []string{}
	seenPaths := map[string]bool{}
	for _, value := range rule.PathPrefixes {
		value = strings.TrimSpace(value)
		if !strings.HasPrefix(value, "/") || len(value) > 512 || strings.ContainsAny(value, "?#") || strings.IndexFunc(value, unicode.IsControl) >= 0 {
			return rule, errors.New("路径前缀必须以 / 开头，且不能包含查询参数")
		}
		if !seenPaths[value] {
			cleanPaths = append(cleanPaths, value)
			seenPaths[value] = true
		}
	}
	sort.Strings(cleanPaths)
	rule.PathPrefixes = cleanPaths
	cleanCodes := []int{}
	seenCodes := map[int]bool{}
	for _, code := range rule.StatusCodes {
		if code < 200 || code > 599 {
			return rule, errors.New("HTTP 响应状态码必须介于 200 和 599")
		}
		if !seenCodes[code] {
			cleanCodes = append(cleanCodes, code)
			seenCodes[code] = true
		}
	}
	sort.Ints(cleanCodes)
	rule.StatusCodes = cleanCodes
	cleanAgents := []string{}
	seenAgents := map[string]bool{}
	for _, value := range rule.UserAgents {
		value = strings.ToLower(strings.TrimSpace(value))
		if value == "" || len(value) > 128 || strings.IndexFunc(value, unicode.IsControl) >= 0 {
			return rule, errors.New("User-Agent 关键字无效")
		}
		if !seenAgents[value] {
			cleanAgents = append(cleanAgents, value)
			seenAgents[value] = true
		}
	}
	sort.Strings(cleanAgents)
	rule.UserAgents = cleanAgents
	return rule, nil
}

func (rule AutomaticBan) matches(r *http.Request) bool {
	if len(rule.Methods) > 0 {
		matched := false
		for _, method := range rule.Methods {
			if r.Method == method {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if len(rule.PathPrefixes) > 0 {
		matched := false
		for _, prefix := range rule.PathPrefixes {
			if strings.HasPrefix(r.URL.Path, prefix) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if len(rule.UserAgents) > 0 {
		agent := strings.ToLower(r.UserAgent())
		for _, keyword := range rule.UserAgents {
			if strings.Contains(agent, keyword) {
				return true
			}
		}
		return false
	}
	return true
}

const maxBanClients = 8192

type banClient struct {
	windowStart time.Time
	count       int
	bannedUntil time.Time
}

type banRuntime struct {
	mu        sync.Mutex
	rule      AutomaticBan
	clients   map[netip.Addr]banClient
	nextSweep time.Time
}

type banRuntimeKey struct{ policyID, config string }
type banRuntimeEntry struct {
	runtime *banRuntime
	refs    int
}

var banRuntimes = struct {
	sync.Mutex
	entries map[banRuntimeKey]*banRuntimeEntry
}{entries: make(map[banRuntimeKey]*banRuntimeEntry)}

func acquireBanRuntime(id string, rule AutomaticBan) (banRuntimeKey, *banRuntime) {
	raw, _ := json.Marshal(rule)
	key := banRuntimeKey{id, string(raw)}
	banRuntimes.Lock()
	defer banRuntimes.Unlock()
	entry := banRuntimes.entries[key]
	if entry == nil {
		entry = &banRuntimeEntry{runtime: &banRuntime{rule: rule, clients: make(map[netip.Addr]banClient)}}
		banRuntimes.entries[key] = entry
	}
	entry.refs++
	return key, entry.runtime
}

func releaseBanRuntime(key banRuntimeKey) {
	banRuntimes.Lock()
	defer banRuntimes.Unlock()
	if entry := banRuntimes.entries[key]; entry != nil {
		entry.refs--
		if entry.refs == 0 {
			delete(banRuntimes.entries, key)
		}
	}
}

func (b *banRuntime) sweep(now time.Time) {
	if now.Before(b.nextSweep) {
		return
	}
	b.nextSweep = now.Add(30 * time.Second)
	window := time.Duration(b.rule.WindowSeconds) * time.Second
	for ip, client := range b.clients {
		if !client.bannedUntil.IsZero() {
			if !now.Before(client.bannedUntil) {
				delete(b.clients, ip)
			}
		} else if !now.Before(client.windowStart.Add(window)) {
			delete(b.clients, ip)
		}
	}
}

// observe returns the remaining ban interval. A full tracking table throttles
// new matching clients without increasing memory usage.
func (b *banRuntime) observe(ip netip.Addr, count, matching bool, now time.Time) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sweep(now)
	client, exists := b.clients[ip]
	if now.Before(client.bannedUntil) {
		return client.bannedUntil.Sub(now)
	}
	if !client.bannedUntil.IsZero() {
		delete(b.clients, ip)
		client = banClient{}
		exists = false
	}
	if !exists && matching && len(b.clients) >= maxBanClients {
		return time.Second
	}
	if !count {
		return 0
	}
	window := time.Duration(b.rule.WindowSeconds) * time.Second
	if client.windowStart.IsZero() || !now.Before(client.windowStart.Add(window)) {
		client = banClient{windowStart: now}
	}
	client.count++
	if client.count >= b.rule.Threshold {
		client.bannedUntil = now.Add(time.Duration(b.rule.BanSeconds) * time.Second)
	}
	b.clients[ip] = client
	if now.Before(client.bannedUntil) {
		return client.bannedUntil.Sub(now)
	}
	return 0
}

type activeBan struct {
	IP    string    `json:"ip"`
	Until time.Time `json:"until"`
}

func activeBans(id string) []activeBan {
	banRuntimes.Lock()
	defer banRuntimes.Unlock()
	now := time.Now()
	addresses := map[string]time.Time{}
	for key, entry := range banRuntimes.entries {
		if key.policyID != id {
			continue
		}
		runtime := entry.runtime
		runtime.mu.Lock()
		for ip, client := range runtime.clients {
			if client.bannedUntil.After(now) && client.bannedUntil.After(addresses[ip.String()]) {
				addresses[ip.String()] = client.bannedUntil
			}
		}
		runtime.mu.Unlock()
	}
	bans := make([]activeBan, 0, len(addresses))
	for ip, until := range addresses {
		bans = append(bans, activeBan{IP: ip, Until: until})
	}
	sort.Slice(bans, func(i, j int) bool { return bans[i].IP < bans[j].IP })
	return bans
}

func activeBanIPCount() int {
	// Snapshot the registry so reloads and unblocks can acquire its lock
	// while the individual, bounded client tables are scanned.
	banRuntimes.Lock()
	runtimes := make([]*banRuntime, 0, len(banRuntimes.entries))
	for _, entry := range banRuntimes.entries {
		runtimes = append(runtimes, entry.runtime)
	}
	banRuntimes.Unlock()

	now := time.Now()
	addresses := make(map[netip.Addr]struct{})
	var banned []netip.Addr
	for _, runtime := range runtimes {
		banned = banned[:0]
		runtime.mu.Lock()
		for ip, client := range runtime.clients {
			if client.bannedUntil.After(now) {
				banned = append(banned, ip)
			}
		}
		runtime.mu.Unlock()
		for _, ip := range banned {
			addresses[ip] = struct{}{}
		}
	}
	return len(addresses)
}

func unblockIP(id string, ip netip.Addr) {
	banRuntimes.Lock()
	defer banRuntimes.Unlock()
	for key, entry := range banRuntimes.entries {
		if key.policyID != id {
			continue
		}
		entry.runtime.mu.Lock()
		delete(entry.runtime.clients, ip)
		entry.runtime.mu.Unlock()
	}
}

type banGuard struct {
	PolicyID string       `json:"policy_id"`
	Rule     AutomaticBan `json:"rule"`
	key      banRuntimeKey
	runtime  *banRuntime
}

func init() {
	caddy.RegisterModule(banGuard{})
	httpcaddyfile.RegisterHandlerDirective("manager_ban", parseBanGuard)
}

func (banGuard) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "http.handlers.manager_ban", New: func() caddy.Module { return new(banGuard) }}
}

func parseBanGuard(h httpcaddyfile.Helper) (caddyhttp.MiddlewareHandler, error) {
	var id, encoded string
	if !h.Next() || !h.Args(&id, &encoded) || h.NextArg() {
		return nil, h.ArgErr()
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, h.Err("自动封禁配置无效")
	}
	guard := &banGuard{PolicyID: id}
	if err = json.Unmarshal(raw, &guard.Rule); err != nil {
		return nil, h.Err("自动封禁配置无效")
	}
	return guard, nil
}

func (g *banGuard) Provision(_ caddy.Context) error {
	if g.PolicyID == "" {
		return errors.New("自动封禁规则缺少 ID")
	}
	rule, err := normalizeAutomaticBan(g.Rule)
	if err != nil {
		return err
	}
	g.Rule = rule
	g.key, g.runtime = acquireBanRuntime(g.PolicyID, g.Rule)
	return nil
}

func (g *banGuard) Cleanup() error {
	if g.runtime != nil {
		releaseBanRuntime(g.key)
	}
	return nil
}

func (g *banGuard) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if clientIP, ok := caddyhttp.GetVar(r.Context(), caddyhttp.ClientIPVarKey).(string); ok && clientIP != "" {
		host = clientIP
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		markBanRejection(r)
		http.Error(w, "Forbidden", http.StatusForbidden)
		return nil
	}
	ip = ip.Unmap()
	matching := g.Rule.matches(r)
	countBefore := matching && len(g.Rule.StatusCodes) == 0
	if wait := g.runtime.observe(ip, countBefore, matching, time.Now()); wait > 0 {
		markBanRejection(r)
		seconds := int((wait + time.Second - 1) / time.Second)
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
		return nil
	}
	if !matching || len(g.Rule.StatusCodes) == 0 {
		return next.ServeHTTP(w, r)
	}
	// Stream responses without buffering; only record their status code.
	recorder := caddyhttp.NewResponseRecorder(w, nil, nil)
	err = next.ServeHTTP(recorder, r)
	status := recorder.Status()
	if status == 0 {
		if err == nil {
			status = http.StatusOK
		} else {
			var handlerError caddyhttp.HandlerError
			if errors.As(err, &handlerError) {
				status = handlerError.StatusCode
			}
		}
	}
	for _, code := range g.Rule.StatusCodes {
		if status == code {
			g.runtime.observe(ip, true, true, time.Now())
			break
		}
	}
	return err
}

func markBanRejection(r *http.Request) {
	if caddyhttp.GetVar(r.Context(), securityDecision) == securityPass {
		caddyhttp.SetVar(r.Context(), securityDecision, securityDenyBan)
	}
}

func automaticBanDirective(id string, rule AutomaticBan) string {
	raw, _ := json.Marshal(rule)
	return fmt.Sprintf("        manager_ban %s %s\n", strconv.Quote(id), base64.RawURLEncoding.EncodeToString(raw))
}

var _ caddy.Provisioner = (*banGuard)(nil)
var _ caddy.CleanerUpper = (*banGuard)(nil)
var _ caddyhttp.MiddlewareHandler = (*banGuard)(nil)
