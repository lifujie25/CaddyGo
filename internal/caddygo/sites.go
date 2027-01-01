package caddygo

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type site struct {
	Guard          siteGuard `json:"guard,omitzero"`
	ID             string    `json:"id"`
	Domain         string    `json:"domain"`
	Upstream       string    `json:"upstream"`
	Protocol       string    `json:"upstreamProtocol"`
	Enabled        bool      `json:"enabled"`
	Note           string    `json:"note"`
	DNSProvider    string    `json:"dnsProvider,omitempty"`
	ListenPort     int       `json:"listenPort,omitempty"`
	ListenScheme   string    `json:"listenScheme,omitempty"`
	Kind           string    `json:"kind,omitempty"`
	RedirectURL    string    `json:"redirectUrl,omitempty"`
	RedirectCode   int       `json:"redirectCode,omitempty"`
	PreserveURI    bool      `json:"preserveUri,omitempty"`
	AccessPolicyID string    `json:"accessPolicyId,omitempty"`
}
type siteInput struct {
	Protection *guardInput `json:"protection,omitempty"`
	site
	Enabled *bool          `json:"enabled"`
	DDNS    *siteDDNSInput `json:"ddns,omitempty"`
}

var label = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func domainValid(domain string) bool {
	if len(domain) > 253 || !strings.Contains(domain, ".") {
		return false
	}
	for _, part := range strings.Split(domain, ".") {
		if !label.MatchString(part) {
			return false
		}
	}
	return net.ParseIP(domain) == nil
}
func hostValid(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	if len(host) > 253 {
		return false
	}
	for _, part := range strings.Split(strings.ToLower(host), ".") {
		if !label.MatchString(part) {
			return false
		}
	}
	return true
}
func (in siteInput) normalized(id string) (site, error) {
	s := in.site
	s.ID = id
	s.Domain = strings.ToLower(strings.TrimSpace(s.Domain))
	s.Upstream = strings.TrimSpace(s.Upstream)
	s.Note = strings.TrimSpace(s.Note)
	s.Enabled = in.Enabled == nil || *in.Enabled
	if s.Protocol == "" {
		s.Protocol = "http"
	}
	s.ListenScheme = s.scheme()
	s.ListenPort = s.port()
	s.Kind = s.kind()
	if s.Kind == "redirect" {
		s.RedirectURL = strings.TrimSpace(s.RedirectURL)
		s.Upstream = ""
		s.Protocol = "http"
		if s.RedirectCode == 0 {
			s.RedirectCode = 302
		}
	} else if s.Kind == "proxy" {
		s.RedirectURL = ""
		s.RedirectCode = 0
		s.PreserveURI = false
	}
	return s, validateSite(s)
}
func (s site) kind() string {
	if s.Kind == "" {
		return "proxy"
	}
	return s.Kind
}
func (s site) scheme() string {
	if s.ListenScheme == "" {
		return "https"
	}
	return s.ListenScheme
}
func (s site) port() int {
	if s.ListenPort != 0 {
		return s.ListenPort
	}
	if s.scheme() == "http" {
		return 80
	}
	return 443
}
func (s site) key() string { return fmt.Sprintf("%s:%d", s.Domain, s.port()) }
func validateSite(s site) error {
	if err := s.Guard.validate(s); err != nil {
		return err
	}
	if !domainValid(strings.TrimPrefix(s.Domain, "*.")) {
		return errors.New("域名无效")
	}
	if (s.scheme() != "http" && s.scheme() != "https") || s.port() < 1 || s.port() > 65535 || (s.scheme() == "https" && s.port() == 80) || (s.scheme() == "http" && s.port() == 443) {
		return errors.New("监听协议或端口无效，80 用于 HTTP，443 用于 HTTPS")
	}
	switch s.kind() {
	case "redirect":
		if err := validateRedirect(s); err != nil {
			return err
		}
	case "proxy":
		host, port, err := net.SplitHostPort(s.Upstream)
		n, e := strconv.Atoi(port)
		if err != nil || e != nil || !hostValid(host) || n < 1 || n > 65535 || (strings.Contains(host, ":") && !strings.HasPrefix(s.Upstream, "[")) {
			return errors.New("上游地址应为 host:port")
		}
		if s.Protocol != "http" && s.Protocol != "https" {
			return errors.New("上游协议必须为 HTTP 或 HTTPS")
		}
	default:
		return errors.New("不支持的规则类型")
	}
	if utf8.RuneCountInString(s.Note) > 120 {
		return errors.New("备注不能超过 120 个字符")
	}
	if s.DNSProvider != "" && !validProvider(s.DNSProvider) {
		return errors.New("DNS 服务商不受支持")
	}
	return nil
}
func validateSites(sites []site) error {
	if len(sites) > 500 {
		return errors.New("站点数量超过 500")
	}
	domains, ids := map[string]bool{}, map[string]bool{}
	ports := map[int]string{}
	tlsProviders := map[string]string{}
	for _, s := range sites {
		if err := validateSite(s); err != nil {
			return err
		}
		if s.ID == "" || domains[s.key()] || ids[s.ID] {
			return errors.New("站点 ID 或域名重复/无效")
		}
		domains[s.key()], ids[s.ID] = true, true
		if mode, exists := ports[s.port()]; exists && mode != s.scheme() {
			return errors.New("同一个监听端口必须使用相同的协议")
		}
		ports[s.port()] = s.scheme()
		if s.scheme() == "https" && s.Enabled {
			if provider, exists := tlsProviders[s.Domain]; exists && provider != s.DNSProvider {
				return errors.New("同一个域名的 HTTPS 规则须使用相同的证书验证方式")
			}
			tlsProviders[s.Domain] = s.DNSProvider
		}
	}
	return nil
}

func caddyConfig(sites []site, preview bool) string {
	return caddyConfigWithAccess(sites, preview, false, nil, nil, trafficOptions{})
}

func caddyConfigWithAccess(sites []site, preview, realDNS bool, groups []listener, policies []accessPolicy, stats trafficOptions) string {
	var b strings.Builder
	b.WriteString("# Generated by CaddyGo\n")
	for _, s := range sites {
		if !s.Enabled {
			continue
		}
		fmt.Fprintf(&b, "\n%s://%s:%d {\n", s.scheme(), s.Domain, s.port())
		trackSecurity := stats.matches(s)
		if trackSecurity {
			fmt.Fprintf(&b, "    log {\n        output caddygo %d %s\n        format json\n    }\n", s.port(), s.Domain)
		}
		if s.scheme() == "https" {
			if preview && (!realDNS || s.DNSProvider == "") {
				b.WriteString("    tls internal\n")
			} else {
				switch s.DNSProvider {
				case "cloudflare":
					b.WriteString("    tls {\n        dns cloudflare {env.CF_API_TOKEN}\n    }\n")
				case "alidns":
					b.WriteString("    tls {\n        dns alidns {\n            access_key_id {env.ALIYUN_ACCESS_KEY_ID}\n            access_key_secret {env.ALIYUN_ACCESS_KEY_SECRET}\n        }\n    }\n")
				case "tencentcloud":
					b.WriteString("    tls {\n        dns tencentcloud {\n            secret_id {env.TENCENTCLOUD_SECRET_ID}\n            secret_key {env.TENCENTCLOUD_SECRET_KEY}\n        }\n    }\n")
				case "dnspod":
					b.WriteString("    tls {\n        dns dnspod {env.DNSPOD_TOKEN}\n    }\n")
				}
			}
		}
		rules := accessForSite(s, groups, policies)
		routed := trackSecurity || len(rules) > 0 || s.Guard != (siteGuard{})
		indent := "    "
		if routed {
			indent += "    "
			b.WriteString("    route {\n")
			if trackSecurity {
				fmt.Fprintf(&b, "        vars %s %s\n        log_append %s {http.vars.%s}\n", securityDecision, securityPass, securityDecision, securityDecision)
			}
			for index, rule := range rules {
				if len(rule.Networks) == 0 {
					continue
				}
				matcher := "deny" + strconv.Itoa(index)
				if rule.Mode == "allow" {
					fmt.Fprintf(&b, "        @%s not client_ip %s\n", matcher, strings.Join(rule.Networks, " "))
				} else {
					fmt.Fprintf(&b, "        @%s client_ip %s\n", matcher, strings.Join(rule.Networks, " "))
				}
				writePolicyDeny(&b, matcher, securityDenyIP, trackSecurity)
			}
			s.Guard.writeUA(&b, trackSecurity)
			for _, rule := range rules {
				if rule.Automation != nil {
					b.WriteString(automaticBanDirective(rule.ID, *rule.Automation))
				}
			}
		}
		if s.kind() == "redirect" {
			fmt.Fprintf(&b, "%sredir %s %d\n", indent, strconv.Quote(redirectDestination(s)), s.RedirectCode)
		} else {
			if s.Guard.User != "" {
				if trackSecurity {
					fmt.Fprintf(&b, "        vars %s %s\n", securityDecision, securityAuth)
				}
				fmt.Fprintf(&b, "        basic_auth bcrypt {\n            %s %s\n        }\n", s.Guard.User, s.Guard.Hash)
				if trackSecurity {
					fmt.Fprintf(&b, "        vars %s %s\n", securityDecision, securityPass)
				}
				fmt.Fprintf(&b, "        reverse_proxy %s://%s {\n            header_up -Authorization\n        }\n", s.Protocol, s.Upstream)
			} else {
				fmt.Fprintf(&b, "%sreverse_proxy %s://%s\n", indent, s.Protocol, s.Upstream)
			}
		}
		if routed {
			b.WriteString("    }\n")
		}
		b.WriteString("}\n")
	}
	return b.String()
}

func (m *manager) config(sites []site) string { return m.configFor(sites, m.listeners) }

func (m *manager) configFor(sites []site, groups []listener) string {
	var b strings.Builder
	fmt.Fprintf(&b, "{\n    admin off\n    persist_config off\n    skip_install_trust\n    storage file_system %s\n", strconv.Quote(m.certStorage))
	b.WriteString("    auto_https disable_redirects\n")
	// Error responses also pass through the default logger. Never send the
	// request object (including query strings and headers) to stderr.
	b.WriteString(`    log default {
        format filter {
            wrap json
            fields {
                request delete
                resp_headers delete
                user_id delete
            }
        }
    }
`)
	if m.preview {
		b.WriteString("    default_bind 127.0.0.1\n")
	}
	ports := map[int]bool{}
	for _, s := range sites {
		if s.Enabled && (s.scheme() == "https" || len(m.trustedProxies) > 0) {
			ports[s.port()] = s.scheme() == "https"
		}
	}
	ordered := make([]int, 0, len(ports))
	for port := range ports {
		ordered = append(ordered, port)
	}
	sort.Ints(ordered)
	for _, port := range ordered {
		address := fmt.Sprintf(":%d", port)
		if m.preview {
			address = "127.0.0.1" + address
		}
		fmt.Fprintf(&b, "    servers %s {\n", address)
		if ports[port] {
			b.WriteString("        listener_wrappers {\n            http_redirect\n            tls\n        }\n")
		}
		if len(m.trustedProxies) > 0 {
			fmt.Fprintf(&b, "        trusted_proxies static %s\n        trusted_proxies_strict\n        client_ip_headers X-Forwarded-For\n", strings.Join(m.trustedProxies, " "))
		}
		b.WriteString("    }\n")
	}
	b.WriteString("}\n\n")
	b.WriteString(caddyConfigWithAccess(sites, m.preview, m.realCertificates, groups, m.accessPolicies, m.traffic.Options))
	return b.String()
}
func (m *manager) applySites(next []site, persist bool) error {
	return m.applyProxyConfig(next, inferListeners(m.listeners, next), persist)
}
func (m *manager) applyProxyConfig(next []site, groups []listener, persist bool) error {
	return m.applyProxyConfigAndJobs(next, groups, persist, nil, false)
}
func (m *manager) validateProxyPlan(next []site, groups []listener) error {
	if err := validateSites(next); err != nil {
		return err
	}
	if err := validateListeners(groups, next); err != nil {
		return err
	}
	if err := validateAccessReferences(next, groups, m.accessPolicies); err != nil {
		return err
	}
	active := activeSites(next, groups)
	for _, s := range active {
		if !s.Enabled {
			continue
		}
		if m.isPanelPort(s.port()) {
			return errors.New("监听端口与管理面板端口冲突")
		}
		if s.scheme() == "https" && strings.HasPrefix(s.Domain, "*.") && s.DNSProvider == "" && !hasRequestedCertificate(m.requests, s.Domain) {
			return errors.New("泛域名需要先申请独立证书或选择 DNS 验证方式")
		}
		if !m.skip && !m.certificatePreview() && s.scheme() == "https" && s.DNSProvider != "" && certificateReuseForSite(s, active, m.requests) == nil && !providerConfigured(s.DNSProvider) {
			return fmt.Errorf("%s 缺少 DNS API 凭据", s.DNSProvider)
		}
	}
	return nil
}

func (m *manager) applyProxyConfigAndJobs(next []site, groups []listener, persist bool, jobs []ddnsJob, force bool) error {
	if err := m.validateProxyPlan(next, groups); err != nil {
		return err
	}

	if !m.skip {
		adapted, err := m.enginePayloadFor(next, groups, m.requests)
		if err != nil {
			return fmt.Errorf("代理配置校验失败: %w", err)
		}
		if err = m.applyEngine(adapted, force); err != nil {
			return err
		}
	}
	if persist {
		if err := m.saveProxyConfig(next, groups, jobs); err != nil {
			if !m.skip {
				previous, adaptErr := m.enginePayload(m.sites, m.requests)
				if adaptErr != nil || m.applyEngine(previous, false) != nil {
					m.markEngineInconsistent()
					return errors.New("数据库保存失败，代理配置回滚失败")
				}
			}
			return err
		}
	}
	return nil
}

func (m *manager) commitSites(next []site) error {
	return m.commitProxyConfig(next, inferListeners(m.listeners, next))
}

func (m *manager) commitProxyConfig(next []site, groups []listener) error {
	return m.commitProxyConfigAndJobs(next, groups, nil)
}
func (m *manager) commitProxyConfigAndJobs(next []site, groups []listener, jobs []ddnsJob) error {
	if err := m.applyProxyConfigAndJobs(next, groups, true, jobs, false); err != nil {
		return err
	}
	old := map[string]site{}
	for _, s := range activeSites(m.sites, m.listeners) {
		old[s.ID] = s
	}
	status := make(map[string]certificate)
	for _, s := range activeSites(next, groups) {
		if o := old[s.ID]; o.key() == s.key() && o.scheme() == s.scheme() && o.Enabled == s.Enabled && o.DNSProvider == s.DNSProvider {
			status[s.ID] = m.certificates[s.ID]
		}
	}
	m.certificates = status
	m.sites, m.listeners = next, groups
	if jobs != nil {
		m.setJobs(jobs)
	}
	m.proxyGeneration++
	m.prunePortChecks()
	wake(m.certWake)
	return nil
}
func copySites(xs []site) []site { return append([]site{}, xs...) }
func (m *manager) listSites(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	type row struct {
		site
		Certificate      certificate       `json:"certificate"`
		EffectiveEnabled bool              `json:"effectiveEnabled"`
		CertificateReuse *certificateReuse `json:"certificateReuse,omitempty"`
	}
	result := make([]row, 0, len(m.sites))
	active := activeSites(m.sites, m.listeners)
	for _, s := range m.sites {
		c := m.certificates[s.ID]
		if !s.Enabled {
			c = certificate{State: "disabled", Message: "站点已停用"}
		} else if !m.listenerEnabled(s.port()) {
			c = certificate{State: "disabled", Message: "监听端口已停用"}
		} else if s.scheme() == "http" {
			c = certificate{State: "http", Message: "HTTP 规则"}
		} else if m.skip {
			c = certificate{State: "unknown", Message: "预览模式"}
		} else if c.State == "" {
			c = certificate{State: "pending", Message: "等待证书检查"}
		}
		s.ListenPort, s.ListenScheme, s.Kind = s.port(), s.scheme(), s.kind()
		result = append(result, row{s.publicSite(), c, s.Enabled && m.listenerEnabled(s.port()), certificateReuseForSite(s, active, m.requests)})
	}
	jsonResponse(w, 200, result)
}
func (m *manager) createSite(w http.ResponseWriter, r *http.Request) { m.changeSite(w, r, "create") }
func (m *manager) updateSite(w http.ResponseWriter, r *http.Request) { m.changeSite(w, r, "update") }
func (m *manager) deleteSite(w http.ResponseWriter, r *http.Request) { m.changeSite(w, r, "delete") }
func (m *manager) changeSite(w http.ResponseWriter, r *http.Request, op string) {
	var in siteInput
	if op != "delete" && !body(w, r, &in) {
		return
	}
	if in.DDNS != nil {
		m.ddnsMu.Lock()
		defer m.ddnsMu.Unlock()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	next := copySites(m.sites)
	id := r.PathValue("id")
	idx := -1
	for i, s := range next {
		if s.ID == id {
			idx = i
			break
		}
	}
	if op != "create" && idx < 0 {
		fail(w, 404, "站点不存在")
		return
	}
	if op == "create" {
		id = token()
	}
	var s site
	if op == "delete" {
		next = append(next[:idx], next[idx+1:]...)
	} else {
		var err error
		in.Guard = siteGuard{}
		if idx >= 0 {
			in.Guard = next[idx].Guard
		}
		if in.Protection != nil {
			in.Guard, err = in.Protection.build(in.Guard)
			if err != nil {
				fail(w, 400, err.Error())
				return
			}
		}
		s, err = in.normalized(id)
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		for _, other := range next {
			if other.ID != id && other.key() == s.key() {
				fail(w, 409, "该域名已存在")
				return
			}
		}
		if op == "create" {
			next = append(next, s)
		} else {
			next[idx] = s
		}
	}
	var jobs []ddnsJob
	if in.DDNS != nil && op != "delete" {
		var err error
		jobs, err = m.planSiteDDNS(s.Domain, *in.DDNS)
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
	}
	if err := m.commitProxyConfigAndJobs(next, inferListeners(m.listeners, next), jobs); err != nil {
		fail(w, 400, err.Error())
		return
	}
	if op == "create" {
		jsonResponse(w, 201, s.publicSite())
	} else if op == "delete" {
		jsonResponse(w, 200, map[string]string{"message": "站点已删除"})
	} else {
		jsonResponse(w, 200, s.publicSite())
	}
}
func (m *manager) backup(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sites {
		if s.Guard.Hash != "" {
			fail(w, 400, "含认证规则，请验证管理员密码后导出完整配置")
			return
		}
	}
	w.Header().Set("Content-Disposition", `attachment; filename="caddygo-sites.json"`)
	jsonResponse(w, 200, m.sites)
}
func (m *manager) restore(w http.ResponseWriter, r *http.Request) {
	var inputs []siteInput
	if !body(w, r, &inputs) {
		return
	}
	if inputs == nil {
		fail(w, 400, "备份必须为站点数组")
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sites {
		if s.Guard.Hash != "" {
			fail(w, 400, "含认证规则，请使用完整配置恢复")
			return
		}
	}
	next := []site{}
	for _, in := range inputs {
		if in.Guard.Hash != "" || in.Protection != nil {
			fail(w, 400, "认证规则请使用完整配置恢复")
			return
		}
		id := token()
		for _, old := range m.sites {
			if old.Domain == strings.ToLower(strings.TrimSpace(in.Domain)) && old.port() == in.site.port() {
				id = old.ID
				break
			}
		}
		s, err := in.normalized(id)
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		next = append(next, s)
	}
	if err := m.commitSites(next); err != nil {
		fail(w, 400, err.Error())
		return
	}
	jsonResponse(w, 200, map[string]any{"message": "备份已恢复", "sites": next})
}
func (m *manager) apply(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.engineRecoveryRequired {
		fail(w, http.StatusConflict, engineRecoveryMessage)
		return
	}
	if err := m.applySites(m.sites, false); err != nil {
		fail(w, 400, err.Error())
		return
	}
	wake(m.certWake)
	preview := activeSites(m.sites, m.listeners)
	for i := range preview {
		if preview[i].Guard.Hash != "" {
			preview[i].Guard.Hash = "[redacted]"
		}
	}
	jsonResponse(w, 200, map[string]any{"message": "配置已校验并应用", "skipped": m.skip, "config": m.config(preview)})
}
func (m *manager) recoverProxyEngine(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.skip || !m.engineRecoveryRequired {
		fail(w, http.StatusConflict, "当前无需恢复代理引擎")
		return
	}
	if err := m.recoverEngine(); err != nil {
		fail(w, 400, err.Error())
		return
	}
	m.engineRecoveryRequired = false
	wake(m.certWake)
	jsonResponse(w, 200, map[string]any{"message": "代理引擎已恢复"})
}

func (m *manager) caddyStatus(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	message := "内置代理引擎运行中"
	mode := "production"
	if m.skip {
		message = "预览模式 · 内置引擎"
		mode = "skip"
	} else if m.preview {
		message = "内置引擎 · 本地预览"
		mode = "preview"
	} else if !m.engineRunning {
		message = "内置引擎异常"
	}
	if m.engineRecoveryRequired {
		message = engineRecoveryMessage
	}
	jsonResponse(w, 200, map[string]any{"reachable": m.engineRunning, "embedded": true, "caddyVersion": embeddedCaddyVersion(), "mode": mode, "realCertificates": !m.certificatePreview() && !m.skip, "realDDNS": m.ddnsEnabled(), "recoveryRequired": m.engineRecoveryRequired, "message": message})
}

type certificate struct {
	State         string   `json:"state"`
	Message       string   `json:"message"`
	ExpiresAt     string   `json:"expiresAt,omitempty"`
	StartsAt      string   `json:"startsAt,omitempty"`
	Issuer        string   `json:"issuer,omitempty"`
	Serial        string   `json:"serial,omitempty"`
	Names         []string `json:"names,omitempty"`
	DaysRemaining int      `json:"daysRemaining"`
	RenewalSoon   bool     `json:"renewalSoon"`
}

func (m *manager) retryCert(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sites {
		if s.ID == r.PathValue("id") {
			wake(m.certWake)
			jsonResponse(w, 202, map[string]string{"message": "已开始检查证书"})
			return
		}
	}
	fail(w, 404, "站点不存在")
}
func (m *manager) certLoop(ctx context.Context) {
	if m.skip {
		return
	}
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		m.mu.Lock()
		sites := activeSites(m.sites, m.listeners)
		m.mu.Unlock()
		for _, s := range sites {
			if !s.Enabled || s.scheme() != "https" {
				continue
			}
			c := probe(s, m.preview)
			m.mu.Lock()
			for _, current := range m.sites {
				if current.ID == s.ID && current.key() == s.key() && current.scheme() == s.scheme() && current.Enabled && m.listenerEnabled(current.port()) && current.DNSProvider == s.DNSProvider {
					m.certificates[s.ID] = c
					break
				}
			}
			m.mu.Unlock()
			if ctx.Err() != nil {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-m.certWake:
		}
	}
}
func probe(s site, preview bool) certificate {
	name := s.Domain
	if strings.HasPrefix(name, "*.") {
		name = "caddygo-cert-check." + name[2:]
	}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 4 * time.Second}, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(s.port())), &tls.Config{ServerName: name, MinVersion: tls.VersionTLS12, InsecureSkipVerify: preview})
	if err != nil {
		return certificate{State: "error", Message: "暂未取得有效证书，Caddy 将继续自动尝试"}
	}
	defer conn.Close()
	cert := conn.ConnectionState().PeerCertificates[0]
	if preview && cert.VerifyHostname(name) != nil {
		return certificate{State: "error", Message: "本地证书未匹配域名"}
	}
	days := int(time.Until(cert.NotAfter).Hours() / 24)
	message := "自动 HTTPS 已启用"
	if preview && strings.Contains(cert.Issuer.CommonName, "Caddy Local Authority") {
		message = "本地预览证书"
	}
	return certificate{State: "active", Message: message, ExpiresAt: cert.NotAfter.UTC().Format(time.RFC3339), StartsAt: cert.NotBefore.UTC().Format(time.RFC3339), Issuer: cert.Issuer.CommonName, Serial: cert.SerialNumber.Text(16), Names: cert.DNSNames, DaysRemaining: days, RenewalSoon: days <= 30}
}
