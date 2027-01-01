package caddygo

import (
	"database/sql"
	"errors"
	"net/http"
	"os"
	"sort"
	"time"
)

const configurationFormat = "caddygo-config"

type configurationBackup struct {
	Format              string                   `json:"format"`
	Version             int                      `json:"version"`
	Administrator       *account                 `json:"administrator"`
	Listeners           []listener               `json:"listeners"`
	Sites               []site                   `json:"sites"`
	DDNSJobs            []ddnsJob                `json:"ddnsJobs"`
	CertificateRequests []certificateRequest     `json:"certificateRequests"`
	AccessPolicies      []accessPolicy           `json:"accessPolicies"`
	DNSCredentials      map[string]dnsCredential `json:"dnsCredentials"`
}

// Match the SQLite load order so the same configuration produces the same
// backup before and after a restart. Site and DDNS lists retain their saved
// positions; only tables loaded in key order are sorted.
func (b *configurationBackup) canonicalize() {
	sort.Slice(b.Listeners, func(i, j int) bool { return b.Listeners[i].Port < b.Listeners[j].Port })
	sort.Slice(b.CertificateRequests, func(i, j int) bool {
		a, z := b.CertificateRequests[i], b.CertificateRequests[j]
		if a.CreatedAt != z.CreatedAt {
			return a.CreatedAt < z.CreatedAt
		}
		return a.ID < z.ID
	})
	for i := range b.CertificateRequests {
		b.CertificateRequests[i].Issuer = b.CertificateRequests[i].issuer()
	}
	sort.Slice(b.AccessPolicies, func(i, j int) bool { return b.AccessPolicies[i].Name < b.AccessPolicies[j].Name })
	for i := range b.AccessPolicies {
		// Backups hold shallow copies of the live policies. Copy their network
		// slices before sorting to avoid changing live state during export.
		networks := append([]string{}, b.AccessPolicies[i].Networks...)
		sort.Strings(networks)
		b.AccessPolicies[i].Networks = networks
	}
	for i := range b.Sites {
		s := &b.Sites[i]
		s.ListenPort, s.ListenScheme, s.Kind = s.port(), s.scheme(), s.kind()
	}
}

func (m *manager) exportConfiguration(w http.ResponseWriter, r *http.Request) {
	var input currentPasswordInput
	if !authBody(w, r, &input) {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.verifyCurrentPassword(w, r, input.CurrentPassword) {
		return
	}
	backup := configurationBackup{
		Format: configurationFormat, Version: 1, Administrator: m.auth,
		Listeners: append([]listener{}, m.listeners...), Sites: copySites(m.sites),
		DDNSJobs: append([]ddnsJob{}, m.jobs...), CertificateRequests: append([]certificateRequest{}, m.requests...),
		AccessPolicies: append([]accessPolicy{}, m.accessPolicies...), DNSCredentials: map[string]dnsCredential{},
	}
	// Older panels must reject a protected backup rather than silently
	// discarding rules they cannot enforce.
	for _, s := range backup.Sites {
		if s.Guard != (siteGuard{}) {
			backup.Version = 2
			break
		}
	}
	backup.canonicalize()
	rows, err := m.db.Query("SELECT provider,key_id,secret FROM dns_credentials")
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var provider string
			var credential dnsCredential
			if err = rows.Scan(&provider, &credential.KeyID, &credential.Secret); err != nil {
				break
			}
			backup.DNSCredentials[provider] = credential
		}
		if err == nil {
			err = rows.Err()
		}
	}
	if err != nil {
		fail(w, 500, "配置导出失败")
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="caddygo-config-`+time.Now().Format("20060102-150405")+`.json"`)
	jsonResponse(w, 200, backup)
}

func (b *configurationBackup) validate() error {
	if b.Format != configurationFormat || (b.Version != 1 && b.Version != 2) || b.Administrator == nil || !b.Administrator.valid() || b.Listeners == nil || b.Sites == nil || b.DDNSJobs == nil || b.CertificateRequests == nil || b.AccessPolicies == nil || b.DNSCredentials == nil {
		return errors.New("配置文件格式、版本或必需数据无效")
	}
	for i, policy := range b.AccessPolicies {
		normalized, err := normalizeAccessPolicy(policy)
		if err != nil {
			return err
		}
		b.AccessPolicies[i] = normalized
	}
	for _, err := range []error{
		validateSites(b.Sites), validateListeners(b.Listeners, b.Sites), validateJobs(b.DDNSJobs),
		validateCertificateRequests(b.CertificateRequests), validateAccessPolicies(b.AccessPolicies),
		validateAccessReferences(b.Sites, b.Listeners, b.AccessPolicies),
	} {
		if err != nil {
			return err
		}
	}
	for provider, credential := range b.DNSCredentials {
		if err := validateCredential(provider, credential); err != nil {
			return err
		}
	}
	b.canonicalize()
	return nil
}

func (b configurationBackup) save(tx *sql.Tx) error {
	for _, replace := range []func() error{
		func() error { return replaceAccessPolicies(tx, b.AccessPolicies) },
		func() error { return replaceListeners(tx, b.Listeners) },
		func() error { return replaceSites(tx, b.Sites) },
		func() error { return replaceJobs(tx, b.DDNSJobs) },
		func() error { return replaceCertificateRequests(tx, b.CertificateRequests) },
	} {
		if err := replace(); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("UPDATE administrator SET username=?, salt=?, password_hash=?, algorithm=? WHERE id=1", b.Administrator.Username, b.Administrator.Salt, b.Administrator.Hash, b.Administrator.Algorithm); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM dns_credentials"); err != nil {
		return err
	}
	for provider, credential := range b.DNSCredentials {
		if _, err := tx.Exec("INSERT INTO dns_credentials(provider,key_id,secret) VALUES(?,?,?)", provider, credential.KeyID, credential.Secret); err != nil {
			return err
		}
	}
	return nil
}

// Apply imported database credentials while retaining deployment-provided values
// for providers removed from the database. The returned closure restores the
// exact previous process environment if validation or persistence fails.
func (m *manager) applyBackupCredentials(credentials map[string]dnsCredential) (func(), error) {
	previous := map[string]*string{}
	for _, provider := range providerNames {
		id, secret := credentialKeys(provider)
		for _, key := range []string{id, secret} {
			if key == "" {
				continue
			}
			if value, ok := os.LookupEnv(key); ok {
				previous[key] = &value
			} else {
				previous[key] = nil
			}
		}
	}
	restore := func() {
		for key, value := range previous {
			if value == nil {
				_ = os.Unsetenv(key)
			} else {
				_ = os.Setenv(key, *value)
			}
		}
	}
	for _, provider := range providerNames {
		if credential, ok := credentials[provider]; ok {
			if err := applyCredential(provider, credential); err != nil {
				return restore, err
			}
		} else if m.credentialSources[provider] {
			id, secret := credentialKeys(provider)
			for _, key := range []string{id, secret} {
				if key == "" {
					continue
				}
				var err error
				if value, ok := m.credentialEnvironment[key]; ok {
					err = os.Setenv(key, value)
				} else {
					err = os.Unsetenv(key)
				}
				if err != nil {
					return restore, err
				}
			}
		}
	}
	return restore, nil
}

func (m *manager) importConfiguration(w http.ResponseWriter, r *http.Request) {
	var input struct {
		configurationBackup
		currentPasswordInput
	}
	if err := decode(http.MaxBytesReader(w, r.Body, 16<<20), &input); err != nil {
		fail(w, 400, "配置文件无效或超过 16 MB")
		return
	}
	next := input.configurationBackup
	if err := next.validate(); err != nil {
		fail(w, 400, err.Error())
		return
	}
	m.ddnsMu.Lock()
	defer m.ddnsMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.verifyCurrentPassword(w, r, input.CurrentPassword) {
		return
	}

	// Keep the existing configuration and credentials until the new engine
	// configuration and the SQLite transaction have both succeeded.
	restoreCredentials, err := m.applyBackupCredentials(next.DNSCredentials)
	if err != nil {
		restoreCredentials()
		fail(w, 500, "DNS 凭据无法应用")
		return
	}
	oldPolicies, oldRequests := m.accessPolicies, m.requests
	m.accessPolicies, m.requests = next.AccessPolicies, next.CertificateRequests
	applied := false
	err = transaction(m.db, func(tx *sql.Tx) error {
		if err := next.save(tx); err != nil {
			return errors.New("配置保存失败")
		}
		for _, request := range next.CertificateRequests {
			if request.Enabled && !m.skip && !m.certificatePreview() && !providerConfigured(request.Provider) {
				return errors.New("启用的证书申请缺少 DNS API 凭据")
			}
		}
		for _, job := range next.DDNSJobs {
			if job.Enabled && m.ddnsEnabled() && !providerConfigured(job.Provider) {
				return errors.New("启用的 DDNS 任务缺少 DNS API 凭据")
			}
		}
		if err := m.applyProxyConfigAndJobs(next.Sites, next.Listeners, false, nil, true); err != nil {
			return err
		}
		applied = true
		return nil
	})
	if err != nil {
		m.accessPolicies, m.requests = oldPolicies, oldRequests
		restoreCredentials()
		if applied && !m.skip && m.reloadCertificates(oldRequests, true) != nil {
			m.markEngineInconsistent()
			fail(w, 500, "导入配置保存失败，代理引擎回滚失败")
			return
		}
		fail(w, 400, "配置导入失败："+err.Error())
		return
	}
	m.sites, m.listeners = next.Sites, next.Listeners
	m.credentialSources = map[string]bool{}
	for provider := range next.DNSCredentials {
		m.credentialSources[provider] = true
	}
	m.setJobs(next.DDNSJobs)
	clear(m.ddnsStatus)
	for _, job := range m.jobs {
		if job.Enabled {
			m.ddnsPending[job.ID] = true
		}
	}
	clear(m.certificates)
	clear(m.certificateRetries)
	clear(m.portChecks)
	m.proxyGeneration++
	wake(m.certWake)
	wake(m.ddnsWake)
	if *m.auth != *next.Administrator {
		m.auth = next.Administrator
		clear(m.sessions)
		m.setSession(w, r)
	}
	jsonResponse(w, 200, map[string]string{"message": "全部管理配置已恢复", "username": m.auth.Username})
}
