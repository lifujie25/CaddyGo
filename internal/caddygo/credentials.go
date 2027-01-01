package caddygo

import (
	"database/sql"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
)

type dnsCredential struct {
	KeyID  string `json:"keyId"`
	Secret string `json:"secret"`
}

func credentialKeys(provider string) (string, string) {
	switch provider {
	case "cloudflare":
		return "", "CF_API_TOKEN"
	case "alidns":
		return "ALIYUN_ACCESS_KEY_ID", "ALIYUN_ACCESS_KEY_SECRET"
	case "tencentcloud":
		return "TENCENTCLOUD_SECRET_ID", "TENCENTCLOUD_SECRET_KEY"
	case "dnspod":
		return "", "DNSPOD_TOKEN"
	}
	return "", ""
}
func validateCredential(provider string, c dnsCredential) error {
	if !validProvider(provider) || len(c.Secret) < 1 || len(c.Secret) > 1024 || strings.ContainsAny(c.Secret, "\r\n\x00") || len(c.KeyID) > 256 || strings.ContainsAny(c.KeyID, "\r\n\x00") {
		return errors.New("请输入有效 API 凭据")
	}
	if provider == "cloudflare" && !cfTokenPattern.MatchString(c.Secret) {
		return errors.New("请输入有效的 Cloudflare API Token")
	}
	if provider != "cloudflare" && c.KeyID == "" {
		return errors.New("请输入 API 密钥 ID")
	}
	if provider == "dnspod" && !validLegacyDNSPodToken(c.KeyID+","+c.Secret) {
		return errors.New("请输入 DNSPod.CN API Token 的数字 ID 和 Token")
	}
	return nil
}

func validLegacyDNSPodToken(value string) bool {
	id, key, ok := strings.Cut(value, ",")
	number, err := strconv.ParseUint(id, 10, 64)
	return ok && err == nil && number > 0 && key != "" && !strings.ContainsAny(key, ", \t\r\n\x00")
}

func applyCredential(provider string, c dnsCredential) error {
	id, secret := credentialKeys(provider)
	if id != "" {
		if err := os.Setenv(id, c.KeyID); err != nil {
			return err
		}
	}
	value := c.Secret
	if provider == "dnspod" {
		value = c.KeyID + "," + value
	}
	return os.Setenv(secret, value)
}
func (m *manager) loadCredentials() error {
	m.credentialEnvironment = map[string]string{}
	for _, provider := range providerNames {
		id, secret := credentialKeys(provider)
		for _, key := range []string{id, secret} {
			if value, ok := os.LookupEnv(key); key != "" && ok {
				m.credentialEnvironment[key] = value
			}
		}
	}
	rows, err := m.db.Query("SELECT provider,key_id,secret FROM dns_credentials")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var c dnsCredential
		if err = rows.Scan(&name, &c.KeyID, &c.Secret); err != nil {
			return err
		}
		if err = validateCredential(name, c); err != nil {
			return errors.New("数据库中的 DNS 凭据无效")
		}
		if err = applyCredential(name, c); err != nil {
			return err
		}
		m.credentialSources[name] = true
	}
	return rows.Err()
}
func (m *manager) updateProvider(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var c dnsCredential
	if !body(w, r, &c) {
		return
	}
	c.KeyID, c.Secret = strings.TrimSpace(c.KeyID), strings.TrimSpace(c.Secret)
	if err := validateCredential(name, c); err != nil {
		fail(w, 400, err.Error())
		return
	}
	m.ddnsMu.Lock()
	defer m.ddnsMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	idKey, secretKey := credentialKeys(name)
	keys := []string{secretKey}
	if idKey != "" {
		keys = append(keys, idKey)
	}
	old := map[string]*string{}
	for _, key := range keys {
		if value, ok := os.LookupEnv(key); ok {
			v := value
			old[key] = &v
		} else {
			old[key] = nil
		}
	}
	restore := func() {
		for key, value := range old {
			if value == nil {
				_ = os.Unsetenv(key)
			} else {
				_ = os.Setenv(key, *value)
			}
		}
	}
	if err := applyCredential(name, c); err != nil {
		restore()
		fail(w, 500, "DNS 凭据设置失败")
		return
	}
	// Re-provision the DNS issuers so active and future renewal jobs use the
	// new credential. The old configuration remains active on a load failure.
	if !m.skip && !m.certificatePreview() {
		if err := m.reloadCertificates(m.requests, true); err != nil {
			restore()
			fail(w, 400, "DNS 凭据无法应用，请检查配置")
			return
		}
	}
	err := transaction(m.db, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO dns_credentials(provider,key_id,secret) VALUES(?,?,?) ON CONFLICT(provider) DO UPDATE SET key_id=excluded.key_id, secret=excluded.secret", name, c.KeyID, c.Secret)
		return err
	})
	if err != nil {
		restore()
		if !m.skip && !m.certificatePreview() {
			if e := m.reloadCertificates(m.requests, true); e != nil {
				m.markEngineInconsistent()
				fail(w, 500, "DNS 凭据保存失败，代理引擎回滚失败")
				return
			}
		}
		fail(w, 500, "DNS 凭据保存失败")
		return
	}
	m.credentialSources[name] = true
	for _, j := range m.jobs {
		if j.Enabled && j.Provider == name {
			m.ddnsPending[j.ID] = true
			wake(m.ddnsWake)
		}
	}
	jsonResponse(w, 200, map[string]any{"name": name, "configured": true, "source": "database"})
}
