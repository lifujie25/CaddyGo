package caddygo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/libdns/alidns"
	"github.com/libdns/cloudflare"
	"github.com/libdns/libdns"
	"github.com/libdns/tencentcloud"
	"golang.org/x/net/publicsuffix"
)

type dnsAPI interface {
	libdns.RecordGetter
	libdns.RecordSetter
}

var cfTokenPattern = regexp.MustCompile(`^([A-Za-z0-9_-]{35,50}|cf(ut|at)_[A-Za-z0-9_-]{32,256})$`)

var providerNames = []string{"cloudflare", "alidns", "tencentcloud", "dnspod"}

func validProvider(name string) bool {
	for _, p := range providerNames {
		if p == name {
			return true
		}
	}
	return false
}
func providerConfigured(name string) bool {
	switch name {
	case "cloudflare":
		return cfTokenPattern.MatchString(os.Getenv("CF_API_TOKEN"))
	case "alidns":
		return os.Getenv("ALIYUN_ACCESS_KEY_ID") != "" && os.Getenv("ALIYUN_ACCESS_KEY_SECRET") != ""
	case "tencentcloud":
		return os.Getenv("TENCENTCLOUD_SECRET_ID") != "" && os.Getenv("TENCENTCLOUD_SECRET_KEY") != ""
	case "dnspod":
		return validLegacyDNSPodToken(os.Getenv("DNSPOD_TOKEN"))
	}
	return false
}
func dnsProvider(job ddnsJob) dnsAPI {
	name := job.Provider
	if !providerConfigured(name) {
		return nil
	}
	switch name {
	case "cloudflare":
		return &cloudflare.Provider{APIToken: os.Getenv("CF_API_TOKEN")}
	case "alidns":
		return &aliDNS{job: job, keyID: os.Getenv("ALIYUN_ACCESS_KEY_ID"), secret: os.Getenv("ALIYUN_ACCESS_KEY_SECRET")}
	case "tencentcloud":
		return &tencentDNS{job: job, secretID: os.Getenv("TENCENTCLOUD_SECRET_ID"), secretKey: os.Getenv("TENCENTCLOUD_SECRET_KEY")}
	case "dnspod":
		return &legacyDNSPod{job: job, token: os.Getenv("DNSPOD_TOKEN")}
	}
	return nil
}

// DNSPod's general zone listing defaults to 100 results and does not expose
// API-level errors through libdns. Query only this job's default-line RRset
// and use its record ID for a deterministic update.
type tencentDNS struct {
	job                 ddnsJob
	secretID, secretKey string
	recordID            uint64
}

func (p *tencentDNS) call(ctx context.Context, action string, payload any) (*tencentcloud.ResponseData, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://dnspod.tencentcloudapi.com", strings.NewReader(string(raw)))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-TC-Version", "2021-03-23")
	tencentcloud.SignRequest(p.secretID, p.secretKey, "", request, action, string(raw))
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	var result struct{ Response *tencentcloud.ResponseData }
	if response.StatusCode != http.StatusOK || decode(io.LimitReader(response.Body, 1<<20), &result) != nil || result.Response == nil {
		return nil, errors.New("DNSPod API 返回无效")
	}
	if result.Response.Error != nil {
		return nil, fmt.Errorf("DNSPod API error: %s", result.Response.Error.Code)
	}
	return result.Response, nil
}
func (p *tencentDNS) GetRecords(ctx context.Context, zone string) ([]libdns.Record, error) {
	p.recordID = 0
	name := libdns.RelativeName(p.job.Domain+".", zone)
	result, err := p.call(ctx, tencentcloud.DescribeRecordList, map[string]any{
		"Domain": strings.TrimSuffix(zone, "."), "SubDomain": name, "RecordType": p.job.Type,
		"RecordLine": "默认", "Limit": 2, "ErrorOnEmpty": "no",
	})
	if err != nil {
		return nil, err
	}
	records := []libdns.Record{}
	for _, r := range result.RecordList {
		if r.RecordId <= 0 || r.Name != name || r.Type != p.job.Type {
			return nil, errors.New("DNSPod 返回非目标记录")
		}
		p.recordID = uint64(r.RecordId)
		records = append(records, libdns.RR{Name: r.Name, Type: r.Type, Data: r.Value, TTL: time.Duration(r.TTL) * time.Second})
	}
	return records, nil
}
func (p *tencentDNS) SetRecords(ctx context.Context, zone string, records []libdns.Record) ([]libdns.Record, error) {
	if len(records) != 1 {
		return nil, errors.New("每次仅允许更新单个 DDNS 记录")
	}
	rr := records[0].RR()
	payload := tencentcloud.CreateModifyRecordRequest{
		Domain: strings.TrimSuffix(zone, "."), SubDomain: rr.Name, RecordType: rr.Type,
		RecordLine: "默认", Value: rr.Data, TTL: int64(rr.TTL.Seconds()), RecordId: p.recordID,
	}
	action := tencentcloud.CreateRecord
	if p.recordID != 0 {
		action = tencentcloud.ModifyRecord
	}
	result, err := p.call(ctx, action, payload)
	if err != nil {
		return nil, err
	}
	if result.RecordId == 0 {
		return nil, errors.New("DNSPod 没有返回记录 ID")
	}
	return records, nil
}

func (m *manager) providers(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	type info struct {
		Name       string `json:"name"`
		Configured bool   `json:"configured"`
		Source     string `json:"source,omitempty"`
	}
	list := []info{}
	for _, name := range providerNames {
		source := ""
		if m.credentialSources[name] {
			source = "database"
		} else if providerConfigured(name) {
			source = "environment"
		}
		list = append(list, info{name, providerConfigured(name), source})
	}
	jsonResponse(w, 200, list)
}

type ddnsJob struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	Zone     string `json:"zone"`
	Domain   string `json:"domain"`
	Type     string `json:"type"`
	Enabled  bool   `json:"enabled"`
}
type ddnsResult struct {
	State     string `json:"state"`
	Message   string `json:"message"`
	IP        string `json:"ip,omitempty"`
	Source    string `json:"source,omitempty"`
	CheckedAt string `json:"checkedAt,omitempty"`
}

type ddnsHistoryEntry struct {
	Domain string `json:"domain"`
	Type   string `json:"type"`
	ddnsResult
}

func (m *manager) listDDNSHistory(w http.ResponseWriter, _ *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	history := make([]ddnsHistoryEntry, 0, len(m.ddnsHistory))
	for i := len(m.ddnsHistory) - 1; i >= 0; i-- {
		history = append(history, m.ddnsHistory[i])
	}
	jsonResponse(w, 200, history)
}

type ddnsRecordResults map[string]ddnsResult

func (j ddnsJob) recordTypes() []string {
	switch j.Type {
	case "A", "AAAA":
		return []string{j.Type}
	case "A+AAAA":
		return []string{"A", "AAAA"}
	default:
		return nil
	}
}

func (m *manager) ddnsEnabled() bool { return !m.skip && (!m.preview || m.realDDNS) }

func (results ddnsRecordResults) summary(j ddnsJob) ddnsResult {
	if !j.Enabled {
		return ddnsResult{State: "disabled", Message: "已停用"}
	}
	types := j.recordTypes()
	if len(types) == 1 {
		return results[types[0]]
	}
	summary := ddnsResult{State: "pending", Message: "等待检查"}
	active, failed, pending := 0, 0, 0
	for _, recordType := range types {
		r := results[recordType]
		if r.CheckedAt > summary.CheckedAt {
			summary.CheckedAt = r.CheckedAt
		}
		switch r.State {
		case "active":
			active++
		case "error":
			failed++
		case "", "pending":
			pending++
		}
	}
	switch {
	case active == len(types):
		summary.State, summary.Message = "active", "IPv4 和 IPv6 均已同步"
	case pending > 0:
		summary.State, summary.Message = "pending", "等待检查"
	case active > 0:
		summary.State, summary.Message = "partial", "部分记录已同步"
	case failed > 0:
		summary.State, summary.Message = "error", "DNS 更新失败"
	default:
		summary.State, summary.Message = "unknown", "未执行 DNS 更新"
	}
	return summary
}

func validateJobs(jobs []ddnsJob) error {
	if len(jobs) > 100 {
		return errors.New("DDNS 任务数量超过 100")
	}
	seen, ids := map[string]bool{}, map[string]bool{}
	for _, j := range jobs {
		if !validProvider(j.Provider) || !domainValid(j.Zone) || !domainValid(j.Domain) || (j.Domain != j.Zone && !strings.HasSuffix(j.Domain, "."+j.Zone)) || len(j.recordTypes()) == 0 {
			return errors.New("请输入正确的 DNS 服务商、DNS Zone、记录域名以及 A/AAAA 类型")
		}
		if j.ID == "" || ids[j.ID] {
			return errors.New("DDNS 任务 ID 重复")
		}
		ids[j.ID] = true
		for _, recordType := range j.recordTypes() {
			key := j.Domain + ":" + recordType
			if seen[key] {
				return fmt.Errorf("%s 的 %s 记录已存在 DDNS 任务", j.Domain, recordType)
			}
			seen[key] = true
		}
	}
	return nil
}
func (m *manager) listJobs(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	type row struct {
		ddnsJob
		Status  ddnsResult        `json:"status"`
		Records ddnsRecordResults `json:"records"`
	}
	rows := []row{}
	for _, j := range m.jobs {
		results := ddnsRecordResults{}
		for _, recordType := range j.recordTypes() {
			s := m.ddnsStatus[j.ID][recordType]
			if !j.Enabled {
				s.State, s.Message = "disabled", "已停用"
				if s.IP != "" {
					s.Message = "已停用 · 上次检测地址"
				}
			} else if s.State == "" {
				s = ddnsResult{State: "pending", Message: "等待检查"}
			}
			results[recordType] = s
		}
		rows = append(rows, row{j, results.summary(j), results})
	}
	jsonResponse(w, 200, rows)
}

type siteDDNSInput struct {
	Enabled  bool   `json:"enabled"`
	Provider string `json:"provider"`
	Type     string `json:"type"`
	IPv4     *bool  `json:"ipv4,omitempty"`
	IPv6     *bool  `json:"ipv6,omitempty"`
}

// All proxy rules for the same domain share DDNS tasks. Preserve configured
// providers and zones while adjusting the active address families.
func (m *manager) planSiteDDNS(domain string, input siteDDNSInput) ([]ddnsJob, error) {
	requested := map[string]bool{}
	// Older clients supplied a single enabled switch.
	if input.IPv4 != nil || input.IPv6 != nil {
		if input.IPv4 == nil || input.IPv6 == nil {
			return nil, errors.New("请同时提供 IPv4 和 IPv6 的启用状态")
		}
		requested["A"], requested["AAAA"] = *input.IPv4, *input.IPv6
	} else if input.Enabled {
		for _, job := range m.jobs {
			if job.Domain == domain {
				for _, family := range job.recordTypes() {
					requested[family] = true
				}
			}
		}
		if len(requested) == 0 {
			job := ddnsJob{Type: strings.ToUpper(strings.TrimSpace(input.Type))}
			if len(job.recordTypes()) == 0 {
				return nil, errors.New("请选择 A 或 AAAA 记录类型")
			}
			for _, family := range job.recordTypes() {
				requested[family] = true
			}
		}
	}

	jobs := append([]ddnsJob{}, m.jobs...)
	covered := map[string]bool{}
	changed := false
	activeIndex, templateIndex := -1, -1
	for i := range jobs {
		job := &jobs[i]
		if job.Domain != domain {
			continue
		}
		if templateIndex < 0 {
			templateIndex = i
		}
		previous := *job
		families := []string{}
		for _, family := range job.recordTypes() {
			if requested[family] {
				families = append(families, family)
				covered[family] = true
			}
		}
		job.Enabled = len(families) > 0
		if job.Enabled {
			if !previous.Enabled && m.ddnsEnabled() && !providerConfigured(job.Provider) {
				return nil, fmt.Errorf("%s 缺少 DNS API 凭据", job.Provider)
			}
			job.Type = strings.Join(families, "+")
			if activeIndex < 0 {
				activeIndex = i
			}
		}
		changed = changed || previous != *job
	}
	missing := []string{}
	for _, family := range []string{"A", "AAAA"} {
		if requested[family] && !covered[family] {
			missing = append(missing, family)
		}
	}
	if len(missing) > 0 {
		changed = true
		if activeIndex >= 0 {
			// The remaining requested family can share the existing task.
			job := &jobs[activeIndex]
			if m.ddnsEnabled() && !providerConfigured(job.Provider) {
				return nil, fmt.Errorf("%s 缺少 DNS API 凭据", job.Provider)
			}
			job.Type = "A+AAAA"
		} else {
			if !domainValid(domain) {
				return nil, errors.New("DDNS 需要具体记录域名")
			}
			provider, zone := input.Provider, ""
			if templateIndex >= 0 {
				provider, zone = jobs[templateIndex].Provider, jobs[templateIndex].Zone
			}
			if zone == "" {
				var err error
				zone, err = publicsuffix.EffectiveTLDPlusOne(domain)
				if err != nil {
					return nil, errors.New("无法自动判断 DNS 解析区域")
				}
			}
			if m.ddnsEnabled() && !providerConfigured(provider) {
				return nil, errors.New("请先配置 DDNS 服务商凭据")
			}
			jobs = append(jobs, ddnsJob{ID: token(), Domain: domain, Zone: zone, Provider: provider, Type: strings.Join(missing, "+"), Enabled: true})
		}
	}
	if !changed {
		return nil, nil
	}
	return jobs, validateJobs(jobs)
}

func (m *manager) setJobs(next []ddnsJob) {
	old := map[string]ddnsJob{}
	for _, j := range m.jobs {
		old[j.ID] = j
	}
	for _, j := range next {
		previous, exists := old[j.ID]
		delete(old, j.ID)
		if exists && previous == j {
			continue
		}
		previous.Enabled = j.Enabled
		if !exists || j.Enabled || previous != j {
			delete(m.ddnsStatus, j.ID)
		}
		delete(m.ddnsPending, j.ID)
		if j.Enabled {
			m.ddnsPending[j.ID] = true
			wake(m.ddnsWake)
		}
	}
	for id := range old {
		delete(m.ddnsStatus, id)
		delete(m.ddnsPending, id)
	}
	m.jobs = next
}

func (m *manager) createJob(w http.ResponseWriter, r *http.Request) { m.changeJob(w, r, "create") }
func (m *manager) updateJob(w http.ResponseWriter, r *http.Request) { m.changeJob(w, r, "update") }
func (m *manager) deleteJob(w http.ResponseWriter, r *http.Request) { m.changeJob(w, r, "delete") }
func (m *manager) changeJob(w http.ResponseWriter, r *http.Request, op string) {
	var in ddnsJob
	if op != "delete" && !body(w, r, &in) {
		return
	}
	m.ddnsMu.Lock()
	defer m.ddnsMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	next := append([]ddnsJob{}, m.jobs...)
	id := r.PathValue("id")
	index := -1
	for i, j := range next {
		if j.ID == id {
			index = i
			break
		}
	}
	if op != "create" && index < 0 {
		fail(w, 404, "DDNS 任务不存在")
		return
	}
	if op == "delete" {
		next = append(next[:index], next[index+1:]...)
	} else {
		in.Zone = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(in.Zone), "."))
		in.Domain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(in.Domain), "."))
		in.Type = strings.ToUpper(strings.TrimSpace(in.Type))
		if in.Zone == "" {
			zone, err := publicsuffix.EffectiveTLDPlusOne(in.Domain)
			if err != nil {
				fail(w, 400, "无法自动判断 DNS 解析区域，请检查域名或填写高级设置")
				return
			}
			in.Zone = zone
		}
		if op == "create" {
			in.ID = token()
			next = append(next, in)
		} else {
			in.ID = id
			next[index] = in
		}
		if in.Enabled && m.ddnsEnabled() && !providerConfigured(in.Provider) {
			fail(w, 400, "请先配置 DNS API 凭据")
			return
		}
	}
	if err := validateJobs(next); err != nil {
		fail(w, 400, err.Error())
		return
	}
	if err := m.saveJobs(next); err != nil {
		fail(w, 500, "DDNS 配置保存失败")
		return
	}
	m.setJobs(next)
	if op != "delete" && in.Enabled {
		m.ddnsPending[in.ID] = true
		wake(m.ddnsWake)
	}
	jsonResponse(w, 200, map[string]string{"message": "DDNS 配置已保存"})
}
func (m *manager) runJob(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range m.jobs {
		if j.ID == r.PathValue("id") && j.Enabled {
			if !m.ddnsEnabled() {
				fail(w, 409, "当前真实 DDNS 更新已关闭")
				return
			}
			m.ddnsPending[j.ID] = true
			delete(m.ddnsStatus, j.ID)
			wake(m.ddnsWake)
			jsonResponse(w, 202, map[string]string{"message": "已安排 DDNS 检查"})
			return
		}
	}
	fail(w, 404, "启用的 DDNS 任务不存在")
}

type publicIPSource struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	endpoint string
}

var publicIPSources = map[string][]publicIPSource{
	"A": {
		{"ipw", "IPW", "https://4.ipw.cn"},
		{"dnspod", "DNSPod", "https://ipv4.ddnspod.com"},
		{"aws", "AWS Check IP", "https://checkip.amazonaws.com"},
		{"3322", "3322", "https://ip.3322.net"},
		{"ipify", "ipify", "https://api.ipify.org"},
	},
	"AAAA": {
		{"ipw", "IPW", "https://6.ipw.cn"},
		{"dnspod", "DNSPod", "https://ipv6.ddnspod.com"},
		{"ipify", "ipify", "https://api6.ipify.org"},
	},
}

func validIPSource(recordType, id string) bool {
	if id == "" {
		return true
	}
	for _, source := range publicIPSources[recordType] {
		if source.ID == id {
			return true
		}
	}
	return false
}

func publicIP(ctx context.Context, recordType string) (netip.Addr, error) {
	ip, _, err := lookupPublicIP(ctx, recordType, "")
	return ip, err
}

func lookupPublicIP(ctx context.Context, recordType, preferred string) (netip.Addr, string, error) {
	network := "tcp4"
	if recordType == "AAAA" {
		network = "tcp6"
	}
	endpoints := make([]string, 0, len(publicIPSources[recordType]))
	for _, source := range publicIPSources[recordType] {
		if source.ID == preferred {
			endpoints = append(endpoints, source.endpoint)
			break
		}
	}
	for _, source := range publicIPSources[recordType] {
		if source.ID != preferred {
			endpoints = append(endpoints, source.endpoint)
		}
	}
	dialer := &net.Dialer{}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, address string) (net.Conn, error) {
		return dialer.DialContext(ctx, network, address)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Timeout:       3 * time.Second,
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return publicIPFromSources(ctx, client, recordType, endpoints)
}

func publicIPFromSources(ctx context.Context, client *http.Client, recordType string, endpoints []string) (netip.Addr, string, error) {
	var failures []error
	for _, endpoint := range endpoints {
		if err := ctx.Err(); err != nil {
			return netip.Addr{}, "", err
		}
		ip, err := queryPublicIP(ctx, client, endpoint, recordType)
		if err == nil {
			return ip, strings.TrimPrefix(endpoint, "https://"), nil
		}
		failures = append(failures, fmt.Errorf("%s: %w", endpoint, err))
	}
	if len(failures) == 0 {
		return netip.Addr{}, "", errors.New("没有可用的公网 IP 查询源")
	}
	return netip.Addr{}, "", errors.Join(failures...)
}

func queryPublicIP(ctx context.Context, client *http.Client, endpoint, recordType string) (netip.Addr, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return netip.Addr{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return netip.Addr{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return netip.Addr{}, fmt.Errorf("公网 IP 服务返回 HTTP %d", resp.StatusCode)
	}
	const maxResponse = 128
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return netip.Addr{}, err
	}
	if len(raw) > maxResponse {
		return netip.Addr{}, errors.New("公网 IP 服务返回内容过长")
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(string(raw)))
	if err != nil || !isPublicIP(ip, recordType) {
		return netip.Addr{}, errors.New("没有取得有效公网地址")
	}
	return ip, nil
}

var publicIPv6Range = netip.MustParsePrefix("2000::/3")

func isPublicIP(ip netip.Addr, recordType string) bool {
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Is4In6() || ip.Zone() != "" {
		return false
	}
	if recordType == "AAAA" {
		return publicIPv6Range.Contains(ip)
	}
	return ip.Is4() && !netip.MustParsePrefix("100.64.0.0/10").Contains(ip)
}

var errNoInterfaceIPv6 = errors.New("指定网卡没有可用的公网 IPv6")

func ddnsPublicIP(ctx context.Context, recordType string, settings runtimeSettings) (netip.Addr, string, error) {
	if recordType == "AAAA" {
		name := settings.IPv6Interface
		if name == "" {
			name = strings.TrimSpace(configValue("DDNS_IPV6_INTERFACE"))
		}
		if name != "" {
			if err := ctx.Err(); err != nil {
				return netip.Addr{}, "", err
			}
			iface, err := net.InterfaceByName(name)
			if err != nil || iface.Flags&net.FlagUp == 0 {
				return netip.Addr{}, "", errNoInterfaceIPv6
			}
			addrs, err := iface.Addrs()
			if err != nil {
				return netip.Addr{}, "", err
			}
			prefix, _ := netip.ParsePrefix(settings.IPv6Prefix)
			ip, err := publicIPv6FromInterface(addrs, prefix)
			return ip, name, err
		}
		return lookupPublicIP(ctx, recordType, settings.IPv6Source)
	}
	return lookupPublicIP(ctx, recordType, settings.IPv4Source)
}

func publicIPv6FromInterface(addrs []net.Addr, filter netip.Prefix) (netip.Addr, error) {
	for _, addr := range addrs {
		prefix, err := netip.ParsePrefix(addr.String())
		if err == nil && isPublicIP(prefix.Addr(), "AAAA") && (!filter.IsValid() || filter.Contains(prefix.Addr())) {
			return prefix.Addr(), nil
		}
	}
	return netip.Addr{}, errNoInterfaceIPv6
}

func updateDNS(ctx context.Context, p dnsAPI, j ddnsJob, ip netip.Addr) (bool, error) {
	zone := j.Zone + "."
	name := libdns.RelativeName(j.Domain+".", zone)
	records, err := p.GetRecords(ctx, zone)
	if err != nil {
		return false, err
	}
	var match libdns.Record
	for _, r := range records {
		rr := r.RR()
		if strings.EqualFold(rr.Name, name) && rr.Type == j.Type {
			if match != nil {
				return false, errors.New("存在多个同名同类型记录，请先手动处理")
			}
			match = r
		}
	}
	if match != nil {
		rr := match.RR()
		if address, e := netip.ParseAddr(rr.Data); e == nil && address == ip {
			return false, nil
		}
		rr.Data = ip.String()
		var replacement libdns.Record = rr
		// Preserve the AliDNS record ID, allowing an in-place update.
		if old, ok := match.(alidns.DomainRecord); ok {
			old.Value = ip.String()
			replacement = old
		}
		return setDDNSRecord(ctx, p, zone, replacement, name, j.Type, ip)
	}
	return setDDNSRecord(ctx, p, zone, libdns.Address{Name: name, IP: ip, TTL: 600 * time.Second}, name, j.Type, ip)
}

func setDDNSRecord(ctx context.Context, p dnsAPI, zone string, replacement libdns.Record, name, recordType string, ip netip.Addr) (bool, error) {
	records, err := p.SetRecords(ctx, zone, []libdns.Record{replacement})
	if err != nil {
		return false, err
	}
	if len(records) == 1 {
		rr := records[0].RR()
		if actual, err := netip.ParseAddr(rr.Data); err == nil && actual == ip && strings.EqualFold(rr.Name, name) && rr.Type == recordType {
			return true, nil
		}
	}
	return false, errors.New("DNS 服务商未确认目标记录更新")
}

func ddnsFailureMessage(err error, zone string) string {
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "expected 1 zone"), strings.Contains(message, "invaliddomain"), strings.Contains(message, "domainnotfound"):
		return "找不到 DNS 解析区域 " + zone + "，或凭据无该区域权限"
	case strings.Contains(message, "http 401"), strings.Contains(message, "http 403"), strings.Contains(message, "unauthorized"), strings.Contains(message, "permission"):
		return "DNS API 凭据无查询或更新权限"
	case strings.Contains(message, "多个同名同类型记录"):
		return "存在多个同名同类型记录，请先处理冲突"
	case errors.Is(err, context.DeadlineExceeded):
		return "DNS API 请求超时"
	case strings.Contains(message, "未确认目标记录"):
		return "DNS 服务商未确认目标记录更新"
	default:
		return "DNS API 更新失败，请检查区域、凭据及记录冲突"
	}
}

func executeDDNSJob(ctx context.Context, job ddnsJob, ips map[string]netip.Addr, ipErrors map[string]error, getIP func(context.Context, string) (netip.Addr, error), providerFor func(ddnsJob) dnsAPI) ddnsRecordResults {
	results := ddnsRecordResults{}
	for _, recordType := range job.recordTypes() {
		if ctx.Err() != nil {
			break
		}
		s := ddnsResult{State: "error"}
		if _, ok := ips[recordType]; !ok {
			ips[recordType], ipErrors[recordType] = getIP(ctx, recordType)
		}
		ip := ips[recordType]
		if ipErrors[recordType] != nil || !ip.IsValid() {
			family := "IPv4"
			if recordType == "AAAA" {
				family = "IPv6"
			}
			err := ipErrors[recordType]
			var dnsErr *net.DNSError
			var networkErr net.Error
			switch {
			case errors.Is(err, errNoInterfaceIPv6):
				s.Message = "指定网卡没有可用的公网 IPv6，记录未修改"
			case errors.Is(err, syscall.ENETUNREACH):
				s.Message = "公网 " + family + " 查询遇到网络不可达，请检查路由，记录未修改"
			case errors.As(err, &dnsErr):
				s.Message = "公网 " + family + " 查询源的域名解析失败，记录未修改"
			case errors.Is(err, syscall.ECONNREFUSED):
				s.Message = "公网 " + family + " 查询遇到连接被拒绝，记录未修改"
			case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &networkErr) && networkErr.Timeout()):
				s.Message = "公网 " + family + " 查询超时，记录未修改"
			default:
				s.Message = "未取得公网 " + family + "，记录未修改"
			}
		} else {
			s.IP = ip.String()
			snapshot := job
			snapshot.Type = recordType
			p := providerFor(snapshot)
			if p == nil {
				s.Message = "缺少 DNS API 凭据"
			} else {
				updateCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
				changed, err := updateDNS(updateCtx, p, snapshot, ip)
				cancel()
				if err != nil {
					s.Message = ddnsFailureMessage(err, snapshot.Zone)
				} else {
					s.State, s.Message = "active", "DNS 记录已是当前 IP"
					if changed {
						s.Message = "已更新 " + recordType + " 记录"
					}
				}
			}
		}
		s.CheckedAt = time.Now().UTC().Format(time.RFC3339)
		results[recordType] = s
	}
	return results
}

func (m *manager) ddnsLoop(ctx context.Context) {
	tick := time.NewTicker(5 * time.Minute)
	defer tick.Stop()
	all := true
	for {
		m.mu.Lock()
		jobs := []ddnsJob{}
		for _, job := range m.jobs {
			if all || m.ddnsPending[job.ID] {
				jobs = append(jobs, job)
			}
		}
		clear(m.ddnsPending)
		settings := m.runtimeSettings
		m.mu.Unlock()
		ips := map[string]netip.Addr{}
		ipErrors := map[string]error{}
		ipSources := map[string]string{}
		getIP := func(ctx context.Context, recordType string) (netip.Addr, error) {
			ip, source, err := ddnsPublicIP(ctx, recordType, settings)
			ipSources[recordType] = source
			return ip, err
		}
		for _, snapshot := range jobs {
			if !snapshot.Enabled {
				continue
			}
			if ctx.Err() != nil {
				return
			}
			m.ddnsMu.Lock()
			m.mu.Lock()
			if !settings.sameDDNS(m.runtimeSettings) {
				m.mu.Unlock()
				m.ddnsMu.Unlock()
				break
			}
			current := false
			for _, j := range m.jobs {
				if j == snapshot {
					current = true
					break
				}
			}
			m.mu.Unlock()
			if current {
				results := ddnsRecordResults{}
				if m.ddnsEnabled() {
					results = executeDDNSJob(ctx, snapshot, ips, ipErrors, getIP, dnsProvider)
					for kind, result := range results {
						result.Source = ipSources[kind]
						results[kind] = result
					}
				} else {
					for _, recordType := range snapshot.recordTypes() {
						results[recordType] = ddnsResult{State: "unknown", Message: "真实 DDNS 更新已关闭"}
					}
				}
				m.mu.Lock()
				previous := m.ddnsStatus[snapshot.ID]
				m.ddnsStatus[snapshot.ID] = results
				for _, kind := range snapshot.recordTypes() {
					if result, ok := results[kind]; ok && result.CheckedAt != "" {
						m.ddnsHistory = append(m.ddnsHistory, ddnsHistoryEntry{Domain: snapshot.Domain, Type: kind, ddnsResult: result})
					}
				}
				if len(m.ddnsHistory) > 50 {
					copy(m.ddnsHistory, m.ddnsHistory[len(m.ddnsHistory)-50:])
					m.ddnsHistory = m.ddnsHistory[:50]
				}
				m.mu.Unlock()
				if m.ddnsEnabled() {
					for _, recordType := range snapshot.recordTypes() {
						r, old := results[recordType], previous[recordType]
						if r.State != old.State || r.Message != old.Message || r.IP != old.IP {
							log.Printf("DDNS %s %s: %s", snapshot.Domain, recordType, r.Message)
						}
					}
				}
			}
			m.ddnsMu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			all = true
		case <-m.ddnsWake:
			all = false
		}
	}
}
