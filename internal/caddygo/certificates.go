package caddygo

import (
	"archive/zip"
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/caddyserver/certmagic"
)

type certificateRequest struct {
	ID        string `json:"id"`
	Domain    string `json:"domain"`
	Provider  string `json:"provider"`
	Enabled   bool   `json:"enabled"`
	CreatedAt string `json:"createdAt"`
	Issuer    string `json:"issuer"`
	Email     string `json:"email,omitempty"`
}

func (m *manager) certificatePreview() bool { return m.preview && !m.realCertificates }
func (r certificateRequest) issuer() string {
	if r.Issuer == "" {
		return "letsencrypt"
	}
	return r.Issuer
}
func validCertificateIssuer(r certificateRequest) bool {
	if r.issuer() != "letsencrypt" && r.issuer() != "zerossl" {
		return false
	}
	if r.Email == "" {
		return r.issuer() == "letsencrypt"
	}
	address, err := mail.ParseAddress(r.Email)
	return err == nil && address.Address == r.Email && len(r.Email) <= 254
}
func validCertificateDomain(domain string) bool {
	return domainValid(strings.TrimPrefix(domain, "*."))
}
func validateCertificateRequests(requests []certificateRequest) error {
	if len(requests) > 200 {
		return errors.New("独立证书数量超过 200")
	}
	names, ids := map[string]bool{}, map[string]bool{}
	for _, r := range requests {
		if !validCertificateDomain(r.Domain) || !validProvider(r.Provider) || !validCertificateIssuer(r) || r.ID == "" || r.CreatedAt == "" || names[r.Domain] || ids[r.ID] {
			return errors.New("证书域名、DNS 服务商无效或证书已存在")
		}
		names[r.Domain], ids[r.ID] = true, true
	}
	return nil
}
func hasRequestedCertificate(requests []certificateRequest, domain string) bool {
	for _, r := range requests {
		if r.Enabled && r.Domain == domain {
			return true
		}
	}
	return false
}

type certificateReuse struct {
	Domain   string `json:"domain"`
	Provider string `json:"provider,omitempty"`
}

// Only the leftmost label may be replaced by a wildcard.
func wildcardForDomain(domain string) string {
	first, suffix, ok := strings.Cut(domain, ".")
	if !ok || first == "*" {
		return ""
	}
	return "*." + suffix
}

func certificateReuseForSite(s site, sites []site, requests []certificateRequest) *certificateReuse {
	if s.scheme() != "https" {
		return nil
	}
	wildcard := wildcardForDomain(s.Domain)
	var match *certificateReuse
	for _, r := range requests {
		if !r.Enabled {
			continue
		}
		if r.Domain == s.Domain {
			return &certificateReuse{Domain: r.Domain, Provider: r.Provider}
		}
		if r.Domain == wildcard {
			match = &certificateReuse{Domain: r.Domain, Provider: r.Provider}
		}
	}
	if match != nil {
		return match
	}
	if wildcard == "" {
		return nil
	}
	for _, candidate := range sites {
		if candidate.Enabled && candidate.scheme() == "https" && candidate.Domain == wildcard {
			return &certificateReuse{Domain: candidate.Domain, Provider: candidate.DNSProvider}
		}
	}
	return nil
}

func (m *manager) loadCertificateRequests() error {
	rows, err := m.db.Query("SELECT id,domain,provider,enabled,created_at,issuer,email FROM certificate_requests ORDER BY created_at,id")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var r certificateRequest
		if err = rows.Scan(&r.ID, &r.Domain, &r.Provider, &r.Enabled, &r.CreatedAt, &r.Issuer, &r.Email); err != nil {
			return err
		}
		m.requests = append(m.requests, r)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	return validateCertificateRequests(m.requests)
}
func (m *manager) saveCertificateRequests(requests []certificateRequest) error {
	return transaction(m.db, func(tx *sql.Tx) error { return replaceCertificateRequests(tx, requests) })
}

func replaceCertificateRequests(tx *sql.Tx, requests []certificateRequest) error {
	if _, err := tx.Exec("DELETE FROM certificate_requests"); err != nil {
		return err
	}
	stmt, err := tx.Prepare("INSERT INTO certificate_requests (id,domain,provider,enabled,created_at,issuer,email) VALUES(?,?,?,?,?,?,?)")
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, r := range requests {
		if _, err = stmt.Exec(r.ID, r.Domain, r.Provider, r.Enabled, r.CreatedAt, r.issuer(), r.Email); err != nil {
			return err
		}
	}
	return nil
}
func object(parent map[string]any, key string) map[string]any {
	if value, ok := parent[key].(map[string]any); ok {
		return value
	}
	value := map[string]any{}
	parent[key] = value
	return value
}
func certificateCA(r certificateRequest) string {
	if r.issuer() == "zerossl" {
		return "https://acme.zerossl.com/v2/DV90"
	}
	return "https://acme-v02.api.letsencrypt.org/directory"
}
func certificateIssuer(r certificateRequest, preview bool) map[string]any {
	if preview {
		return map[string]any{"module": "internal"}
	}
	dns := map[string]any{"name": r.Provider}
	switch r.Provider {
	case "cloudflare":
		dns["api_token"] = "{env.CF_API_TOKEN}"
	case "alidns":
		dns["access_key_id"] = "{env.ALIYUN_ACCESS_KEY_ID}"
		dns["access_key_secret"] = "{env.ALIYUN_ACCESS_KEY_SECRET}"
	case "tencentcloud":
		dns["SecretId"] = "{env.TENCENTCLOUD_SECRET_ID}"
		dns["SecretKey"] = "{env.TENCENTCLOUD_SECRET_KEY}"
	case "dnspod":
		dns["api_token"] = "{env.DNSPOD_TOKEN}"
	}
	issuer := map[string]any{"module": "acme", "ca": certificateCA(r), "challenges": map[string]any{"dns": map[string]any{"provider": dns}}}
	if r.Email != "" {
		issuer["email"] = r.Email
	}
	return issuer
}

// Standalone names use Caddy's automate loader. This manages the certificates
// even if the HTTP app has no routes or listeners.
func (m *manager) enginePayload(sites []site, requests []certificateRequest) ([]byte, error) {
	return m.enginePayloadFor(sites, m.listeners, requests)
}

func (m *manager) enginePayloadFor(sites []site, groups []listener, requests []certificateRequest) ([]byte, error) {
	sites = activeSites(sites, groups)
	raw, err := adaptEmbedded([]byte(m.configFor(sites, groups)))
	if err != nil {
		return nil, err
	}
	active := []certificateRequest{}
	for _, r := range requests {
		if r.Enabled {
			active = append(active, r)
		}
	}
	reused := map[string]bool{}
	for _, s := range sites {
		if s.Enabled && certificateReuseForSite(s, sites, active) != nil {
			reused[s.Domain] = true
		}
	}
	if len(active) == 0 && len(reused) == 0 {
		return raw, nil
	}
	sort.SliceStable(active, func(i, j int) bool {
		return !strings.HasPrefix(active[i].Domain, "*.") && strings.HasPrefix(active[j].Domain, "*.")
	})
	var config map[string]any
	if err = json.Unmarshal(raw, &config); err != nil {
		return nil, err
	}
	apps := object(config, "apps")
	// Keep HTTPS and HTTP-to-HTTPS redirects, but delegate covered names to
	// their existing wildcard or explicitly managed certificate.
	if len(reused) > 0 {
		covered := make([]string, 0, len(reused))
		for name := range reused {
			covered = append(covered, name)
		}
		sort.Strings(covered)
		httpApp, _ := apps["http"].(map[string]any)
		servers, _ := httpApp["servers"].(map[string]any)
		for _, server := range servers {
			srv, ok := server.(map[string]any)
			if !ok {
				return nil, errors.New("HTTP 服务配置格式无效")
			}
			auto := object(srv, "automatic_https")
			skip, _ := auto["skip_certificates"].([]any)
			for _, name := range covered {
				found := false
				for _, value := range skip {
					if value == name {
						found = true
						break
					}
				}
				if !found {
					skip = append(skip, name)
				}
			}
			auto["skip_certificates"] = skip
		}
	}
	app := object(apps, "tls")
	certs := object(app, "certificates")
	existingNames, _ := certs["automate"].([]any)
	names := []any{}
	for _, value := range existingNames {
		if name, ok := value.(string); !ok || !reused[name] {
			names = append(names, value)
		}
	}
	requested := map[string]bool{}
	policies := []any{}
	for _, r := range active {
		requested[r.Domain] = true
		already := false
		for _, name := range names {
			if name == r.Domain {
				already = true
				break
			}
		}
		if !already {
			names = append(names, r.Domain)
		}
		policies = append(policies, map[string]any{"subjects": []string{r.Domain}, "issuers": []any{certificateIssuer(r, m.certificatePreview())}})
	}
	if len(names) > 0 {
		certs["automate"] = names
	} else {
		delete(certs, "automate")
	}
	automation := object(app, "automation")
	oldPolicies, _ := automation["policies"].([]any)
	for _, value := range oldPolicies {
		policy, ok := value.(map[string]any)
		if !ok {
			return nil, errors.New("证书自动化配置格式无效")
		}
		subjects, _ := policy["subjects"].([]any)
		if len(subjects) > 0 {
			remaining := []any{}
			for _, subject := range subjects {
				if name, ok := subject.(string); !ok || !requested[name] && !reused[name] {
					remaining = append(remaining, subject)
				}
			}
			if len(remaining) == 0 {
				continue
			}
			policy["subjects"] = remaining
		}
		policies = append(policies, policy)
	}
	automation["policies"] = policies
	return json.Marshal(config)
}

func (m *manager) reloadCertificates(requests []certificateRequest, force bool) error {
	if m.skip {
		return nil
	}
	payload, err := m.enginePayload(m.sites, requests)
	if err != nil {
		return err
	}
	return m.applyEngine(payload, force)
}
func (m *manager) commitCertificateRequests(next []certificateRequest) error {
	if err := validateCertificateRequests(next); err != nil {
		return err
	}
	for _, r := range next {
		if r.Enabled && !m.certificatePreview() && !m.skip && !providerConfigured(r.Provider) {
			return errors.New("请先配置对应 DNS 服务商凭据")
		}
	}
	sites := activeSites(m.sites, m.listeners)
	for _, s := range sites {
		if !s.Enabled || s.scheme() != "https" || certificateReuseForSite(s, sites, next) != nil {
			continue
		}
		if strings.HasPrefix(s.Domain, "*.") && s.DNSProvider == "" {
			return errors.New("仍有启用的泛域名代理规则依赖此独立证书，请先配置其 DNS 验证方式或停用规则")
		}
		if !m.skip && !m.certificatePreview() && s.DNSProvider != "" && !providerConfigured(s.DNSProvider) {
			return fmt.Errorf("%s 需要配置 DNS 验证凭据后再解除证书复用", s.Domain)
		}
	}
	if err := m.reloadCertificates(next, false); err != nil {
		return err
	}
	if err := m.saveCertificateRequests(next); err != nil {
		if e := m.reloadCertificates(m.requests, false); e != nil {
			m.markEngineInconsistent()
			return errors.New("证书配置保存失败，代理引擎回滚失败")
		}
		return errors.New("证书配置保存失败")
	}
	m.requests = next
	wake(m.certWake)
	return nil
}

type certificateInput struct {
	Domain      string `json:"domain"`
	Provider    string `json:"provider"`
	Enabled     bool   `json:"enabled"`
	IncludeRoot bool   `json:"includeRoot"`
	Issuer      string `json:"issuer"`
	Email       string `json:"email"`
}

func (m *manager) createCertificateRequest(w http.ResponseWriter, r *http.Request) {
	m.changeCertificateRequest(w, r, "create")
}
func (m *manager) updateCertificateRequest(w http.ResponseWriter, r *http.Request) {
	m.changeCertificateRequest(w, r, "update")
}
func (m *manager) removeCertificateRequest(w http.ResponseWriter, r *http.Request) {
	m.changeCertificateRequest(w, r, "delete")
}
func (m *manager) changeCertificateRequest(w http.ResponseWriter, r *http.Request, op string) {
	var in certificateInput
	if op != "delete" && !body(w, r, &in) {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	next := append([]certificateRequest{}, m.requests...)
	id := r.PathValue("id")
	index := -1
	for i, c := range next {
		if c.ID == id {
			index = i
			break
		}
	}
	if op != "create" && index < 0 {
		fail(w, 404, "证书不存在")
		return
	}
	if op == "delete" {
		next = append(next[:index], next[index+1:]...)
	} else {
		in.Domain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(in.Domain), "."))
		if !validCertificateDomain(in.Domain) || !validProvider(in.Provider) {
			fail(w, 400, "请输入有效的域名与 DNS 服务商")
			return
		}
		created := time.Now().UTC().Format(time.RFC3339Nano)
		if op == "create" {
			id = token()
		} else {
			created = next[index].CreatedAt
		}
		issuer := in.Issuer
		email := strings.TrimSpace(in.Email)
		if issuer == "" && op != "create" {
			issuer, email = next[index].issuer(), next[index].Email
		}
		c := certificateRequest{ID: id, Domain: in.Domain, Provider: in.Provider, Enabled: in.Enabled, CreatedAt: created, Issuer: issuer, Email: email}
		if !validCertificateIssuer(c) {
			fail(w, 400, "请选择有效的签发机构；ZeroSSL 需要有效的联系邮箱")
			return
		}
		if op == "create" {
			next = append(next, c)
		} else {
			next[index] = c
		}
		if op == "create" && in.IncludeRoot && strings.HasPrefix(in.Domain, "*.") {
			root := strings.TrimPrefix(in.Domain, "*.")
			exists := false
			for _, old := range next {
				if old.Domain == root {
					exists = true
					break
				}
			}
			if !exists {
				next = append(next, certificateRequest{ID: token(), Domain: root, Provider: c.Provider, Enabled: c.Enabled, CreatedAt: created, Issuer: c.issuer(), Email: c.Email})
			}
		}
	}
	if err := m.commitCertificateRequests(next); err != nil {
		fail(w, 400, err.Error())
		return
	}
	delete(m.certificateRetries, id)
	jsonResponse(w, 200, map[string]string{"message": "证书管理配置已更新"})
}

const maxCertificateFileSize = 1 << 20

func readCertificateFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxCertificateFileSize {
		return nil, errors.New("证书文件无效")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxCertificateFileSize+1))
	if err != nil || len(data) > maxCertificateFileSize {
		return nil, errors.New("证书文件读取失败或过大")
	}
	return data, nil
}

type storedCert struct {
	leaf     *x509.Certificate
	certPath string
	keyPath  string
	keyValid bool
}

func (c *storedCert) unusableReason(now time.Time) string {
	switch {
	case c.leaf == nil:
		return "证书正在更新，请稍后重试"
	case !now.Before(c.leaf.NotAfter):
		return "证书已到期"
	case now.Before(c.leaf.NotBefore):
		return "证书尚未生效"
	case !c.keyValid:
		return "证书私钥缺失、无效或不匹配"
	default:
		return ""
	}
}

func (c *storedCert) usable(now time.Time) bool {
	return c != nil && c.unusableReason(now) == ""
}

func parseStoredCertificateLeaf(data []byte, domain string) *x509.Certificate {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil
	}
	for _, san := range leaf.DNSNames {
		if strings.EqualFold(san, domain) {
			return leaf
		}
	}
	return nil
}

func (m *manager) findCertificate(request certificateRequest) *storedCert {
	domain := request.Domain
	domainKey := certmagic.StorageKeys.Safe(domain)
	issuerKey := "local"
	if !m.certificatePreview() {
		issuerKey = certmagic.StorageKeys.Safe((&certmagic.ACMEIssuer{CA: certificateCA(request)}).IssuerKey())
	}
	dir := filepath.Join(m.certStorage, "certificates")
	issuers, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	now := time.Now()
	var best *storedCert
	for _, issuer := range issuers {
		if !issuer.IsDir() || issuer.Name() != issuerKey {
			continue
		}
		base := filepath.Join(dir, issuer.Name(), domainKey, domainKey)
		data, err := readCertificateFile(base + ".crt")
		if err != nil {
			continue
		}
		leaf := parseStoredCertificateLeaf(data, domain)
		if leaf == nil {
			continue
		}
		candidate := &storedCert{leaf: leaf, certPath: base + ".crt", keyPath: base + ".key"}
		if keyPEM, err := readCertificateFile(candidate.keyPath); err == nil {
			_, err := tls.X509KeyPair(data, keyPEM)
			candidate.keyValid = err == nil
		}
		usable, bestUsable := candidate.usable(now), best.usable(now)
		if best == nil || (usable && !bestUsable) || (usable == bestUsable && leaf.NotAfter.After(best.leaf.NotAfter)) {
			best = candidate
		}
	}
	return best
}
func certificateDetail(c *storedCert, enabled, preview bool) certificate {
	if c == nil {
		if !enabled {
			return certificate{State: "disabled", Message: "已停用自动管理"}
		}
		if preview {
			return certificate{State: "pending", Message: "正在签发本地预览证书"}
		}
		return certificate{State: "pending", Message: "正在后台申请，失败后自动重试"}
	}
	leaf := c.leaf
	now := time.Now()
	days := int(leaf.NotAfter.Sub(now).Hours() / 24)
	state, message := "active", "自动续期已启用"
	if preview {
		message = "本地预览证书"
	}
	reason := c.unusableReason(now)
	if !enabled {
		state, message = "disabled", "已停用自动管理"
		if reason != "" {
			message += "；证书不可用：" + reason
		}
	} else if reason != "" {
		state, message = "error", reason
	}
	issuer := strings.Join(leaf.Issuer.Organization, " ")
	if issuer != "" {
		issuer += " · "
	}
	issuer += leaf.Issuer.CommonName
	return certificate{State: state, Message: message, StartsAt: leaf.NotBefore.UTC().Format(time.RFC3339), ExpiresAt: leaf.NotAfter.UTC().Format(time.RFC3339), DaysRemaining: days, RenewalSoon: days <= 30, Issuer: issuer, Serial: leaf.SerialNumber.Text(16), Names: leaf.DNSNames}
}
func (m *manager) listCertificateRequests(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	type row struct {
		certificateRequest
		Certificate  certificate `json:"certificate"`
		Downloadable bool        `json:"downloadable"`
	}
	rows := []row{}
	for _, req := range m.requests {
		cert := m.findCertificate(req)
		detail := certificateDetail(cert, req.Enabled, m.certificatePreview())
		if m.skip && req.Enabled && cert == nil {
			detail = certificate{State: "unknown", Message: "开发模式，未申请证书"}
		}
		rows = append(rows, row{req, detail, cert != nil && cert.usable(time.Now())})
	}
	jsonResponse(w, 200, rows)
}
func (m *manager) retryCertificateRequest(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := r.PathValue("id")
	for _, req := range m.requests {
		if req.ID != id {
			continue
		}
		if !req.Enabled {
			fail(w, 400, "请先启用证书自动管理")
			return
		}
		if cert := m.findCertificate(req); cert.usable(time.Now()) {
			jsonResponse(w, 200, map[string]string{"message": "证书仍然有效，Caddy 会按续期窗口自动续期"})
			return
		}
		if last := m.certificateRetries[id]; time.Since(last) < time.Minute {
			fail(w, 429, "请一分钟后再重试")
			return
		}
		if err := m.reloadCertificates(m.requests, true); err != nil {
			fail(w, 400, err.Error())
			return
		}
		m.certificateRetries[id] = time.Now()
		jsonResponse(w, 202, map[string]string{"message": "已重新安排证书申请"})
		return
	}
	fail(w, 404, "证书不存在")
}
func (m *manager) downloadCertificateRequest(w http.ResponseWriter, r *http.Request) {
	var input currentPasswordInput
	if !authBody(w, r, &input) {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.verifyCurrentPassword(w, r, input.CurrentPassword) {
		return
	}
	for _, req := range m.requests {
		if req.ID != r.PathValue("id") {
			continue
		}
		cert := m.findCertificate(req)
		if cert == nil {
			fail(w, 404, "证书尚未签发")
			return
		}
		certPEM, err := readCertificateFile(cert.certPath)
		if err != nil {
			fail(w, 500, "证书读取失败")
			return
		}
		keyPEM, err := readCertificateFile(cert.keyPath)
		if err != nil {
			fail(w, 500, "私钥读取失败")
			return
		}
		if _, err = tls.X509KeyPair(certPEM, keyPEM); err != nil {
			fail(w, 500, "证书正在更新，请稍后重试")
			return
		}
		current := storedCert{leaf: parseStoredCertificateLeaf(certPEM, req.Domain), keyValid: true}
		if reason := current.unusableReason(time.Now()); reason != "" {
			fail(w, 409, reason)
			return
		}
		var buffer bytes.Buffer
		writer := zip.NewWriter(&buffer)
		for name, data := range map[string][]byte{"fullchain.pem": certPEM, "privkey.pem": keyPEM} {
			header := &zip.FileHeader{Name: name, Method: zip.Deflate}
			header.SetMode(0600)
			entry, e := writer.CreateHeader(header)
			if e == nil {
				_, e = entry.Write(data)
			}
			if e != nil {
				fail(w, 500, "证书打包失败")
				return
			}
		}
		if err = writer.Close(); err != nil {
			fail(w, 500, "证书打包失败")
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", certmagic.StorageKeys.Safe(req.Domain)+".zip"))
		_, _ = w.Write(buffer.Bytes())
		return
	}
	fail(w, 404, "证书不存在")
}
