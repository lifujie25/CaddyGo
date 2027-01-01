package caddygo

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"unicode/utf8"
)

// Trusted proxies are explicit networks controlled by the administrator.
// Caddy resolves the real client using only forwarding headers from those peers.
func parseTrustedProxies(value string) ([]string, error) {
	entries := strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
	if len(entries) > 256 {
		return nil, errors.New("可信代理网段数量超过 256")
	}
	var networks []string
	for _, entry := range entries {
		prefix, err := netip.ParsePrefix(entry)
		if err != nil {
			addr, addrErr := netip.ParseAddr(entry)
			if addrErr != nil || addr.Zone() != "" {
				return nil, errors.New("可信代理必须是明确的 IP 或 CIDR 网段")
			}
			prefix = netip.PrefixFrom(addr, addr.BitLen())
		}
		if prefix.Bits() == 0 || prefix.Addr().Is4In6() {
			return nil, errors.New("可信代理不能信任所有地址或使用 IPv4 映射地址")
		}
		networks = append(networks, prefix.Masked().String())
	}
	return networks, nil
}

type accessPolicy struct {
	ID         string        `json:"id"`
	Name       string        `json:"name"`
	Mode       string        `json:"mode"`
	Networks   []string      `json:"networks"`
	Automation *AutomaticBan `json:"automation,omitempty"`
}

func normalizeAccessPolicy(p accessPolicy) (accessPolicy, error) {
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" || utf8.RuneCountInString(p.Name) > 80 || (p.Mode != "allow" && p.Mode != "deny") {
		return p, errors.New("请输入有效的名单名称，并选择黑名单或白名单")
	}
	if p.Automation != nil {
		if p.Mode != "deny" {
			return p, errors.New("自动封禁仅用于黑名单")
		}
		rule, err := normalizeAutomaticBan(*p.Automation)
		if err != nil {
			return p, err
		}
		p.Automation = &rule
	}
	if (p.Automation == nil && len(p.Networks) == 0) || len(p.Networks) > 500 {
		return p, errors.New("每个名单需要 1 至 500 个 IP 地址或 CIDR 网段")
	}
	seen := map[string]bool{}
	networks := []string{}
	for _, entry := range p.Networks {
		entry = strings.TrimSpace(entry)
		var normalized string
		if ip, err := netip.ParseAddr(entry); err == nil && ip.Zone() == "" && !ip.Is4In6() {
			normalized = ip.String()
		} else if prefix, err := netip.ParsePrefix(entry); err == nil && !prefix.Addr().Is4In6() {
			normalized = prefix.Masked().String()
		} else {
			return p, errors.New("名单中存在无效的 IPv4、IPv6 地址或 CIDR 网段")
		}
		if !seen[normalized] {
			networks = append(networks, normalized)
			seen[normalized] = true
		}
	}
	p.Networks = networks
	return p, nil
}

func validateAccessPolicies(policies []accessPolicy) error {
	if len(policies) > 200 {
		return errors.New("访问控制名单数量超过 200")
	}
	ids, names := map[string]bool{}, map[string]bool{}
	for _, rule := range policies {
		if _, err := normalizeAccessPolicy(rule); err != nil {
			return err
		}
		if rule.ID == "" || ids[rule.ID] || names[rule.Name] {
			return errors.New("访问控制名单名称或 ID 重复")
		}
		ids[rule.ID], names[rule.Name] = true, true
	}
	return nil
}

func validateAccessReferences(sites []site, groups []listener, policies []accessPolicy) error {
	ids := map[string]bool{"": true}
	for _, p := range policies {
		ids[p.ID] = true
	}
	for _, g := range groups {
		if !ids[g.AccessPolicyID] {
			return errors.New("监听端口引用的黑白名单不存在")
		}
	}
	for _, s := range sites {
		if !ids[s.AccessPolicyID] {
			return errors.New("子规则引用的黑白名单不存在")
		}
	}
	return nil
}

// The port policy and the individual rule policy both apply to the request.
func accessForSite(s site, groups []listener, policies []accessPolicy) []accessPolicy {
	groupID := ""
	for _, g := range groups {
		if g.Port == s.port() {
			groupID = g.AccessPolicyID
			break
		}
	}
	next := []accessPolicy{}
	for _, id := range []string{groupID, s.AccessPolicyID} {
		if id == "" || (len(next) > 0 && next[0].ID == id) {
			continue
		}
		for _, p := range policies {
			if p.ID == id {
				next = append(next, p)
				break
			}
		}
	}
	return next
}

func (m *manager) loadAccessPolicies() error {
	rows, err := m.db.Query("SELECT id,name,mode FROM access_policies ORDER BY name")
	if err != nil {
		return err
	}
	defer rows.Close()
	m.accessPolicies = []accessPolicy{}
	for rows.Next() {
		var p accessPolicy
		if err = rows.Scan(&p.ID, &p.Name, &p.Mode); err != nil {
			return err
		}
		m.accessPolicies = append(m.accessPolicies, p)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for i := range m.accessPolicies {
		p := &m.accessPolicies[i]
		entries, err := m.db.Query("SELECT network FROM access_policy_entries WHERE policy_id=? ORDER BY network", p.ID)
		if err != nil {
			return err
		}
		for entries.Next() {
			var network string
			if err = entries.Scan(&network); err != nil {
				entries.Close()
				return err
			}
			p.Networks = append(p.Networks, network)
		}
		err = entries.Err()
		entries.Close()
		if err != nil {
			return err
		}
		var settings string
		err = m.db.QueryRow("SELECT settings FROM access_policy_automation WHERE policy_id=?", p.ID).Scan(&settings)
		if err == nil {
			var rule AutomaticBan
			if err = json.Unmarshal([]byte(settings), &rule); err != nil {
				return errors.New("数据库中的自动封禁规则无效")
			}
			p.Automation = &rule
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		normalized, err := normalizeAccessPolicy(*p)
		if err != nil {
			return err
		}
		*p = normalized
	}
	return validateAccessPolicies(m.accessPolicies)
}

func saveAccessPolicies(db *sql.DB, policies []accessPolicy) error {
	return transaction(db, func(tx *sql.Tx) error { return replaceAccessPolicies(tx, policies) })
}

func replaceAccessPolicies(tx *sql.Tx, policies []accessPolicy) error {
	if _, err := tx.Exec("DELETE FROM access_policies"); err != nil {
		return err
	}
	for _, p := range policies {
		if _, err := tx.Exec("INSERT INTO access_policies(id,name,mode) VALUES(?,?,?)", p.ID, p.Name, p.Mode); err != nil {
			return err
		}
		if p.Automation != nil {
			settings, err := json.Marshal(p.Automation)
			if err != nil {
				return err
			}
			if _, err = tx.Exec("INSERT INTO access_policy_automation(policy_id,settings) VALUES(?,?)", p.ID, string(settings)); err != nil {
				return err
			}
		}
		for _, network := range p.Networks {
			if _, err := tx.Exec("INSERT INTO access_policy_entries(policy_id,network) VALUES(?,?)", p.ID, network); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m *manager) listAccessPolicies(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	type row struct {
		accessPolicy
		ActiveBans int `json:"activeBans"`
	}
	list := make([]row, 0, len(m.accessPolicies))
	for _, p := range m.accessPolicies {
		count := 0
		if p.Automation != nil {
			count = len(activeBans(p.ID))
		}
		list = append(list, row{p, count})
	}
	jsonResponse(w, 200, list)
}

func (m *manager) existingAutomaticPolicy(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range m.accessPolicies {
		if p.ID == id && p.Automation != nil {
			return true
		}
	}
	return false
}
func (m *manager) listAutoBans(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !m.existingAutomaticPolicy(id) {
		fail(w, 404, "自动封禁规则不存在")
		return
	}
	jsonResponse(w, 200, activeBans(id))
}
func (m *manager) removeAutoBan(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !m.existingAutomaticPolicy(id) {
		fail(w, 404, "自动封禁规则不存在")
		return
	}
	ip, err := netip.ParseAddr(r.PathValue("ip"))
	if err != nil || ip.Zone() != "" {
		fail(w, 400, "IP 地址无效")
		return
	}
	unblockIP(id, ip.Unmap())
	jsonResponse(w, 200, map[string]string{"message": "IP 已解封"})
}
func (m *manager) createAccessPolicy(w http.ResponseWriter, r *http.Request) {
	m.changeAccessPolicy(w, r, "create")
}
func (m *manager) updateAccessPolicy(w http.ResponseWriter, r *http.Request) {
	m.changeAccessPolicy(w, r, "update")
}
func (m *manager) deleteAccessPolicy(w http.ResponseWriter, r *http.Request) {
	m.changeAccessPolicy(w, r, "delete")
}
func (m *manager) changeAccessPolicy(w http.ResponseWriter, r *http.Request, op string) {
	var input accessPolicy
	if op != "delete" && !body(w, r, &input) {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	policies := append([]accessPolicy{}, m.accessPolicies...)
	id := r.PathValue("id")
	index := -1
	for i, p := range policies {
		if p.ID == id {
			index = i
			break
		}
	}
	if op != "create" && index < 0 {
		fail(w, 404, "访问控制名单不存在")
		return
	}
	if op == "delete" {
		policies = append(policies[:index], policies[index+1:]...)
	} else {
		if op == "create" {
			id = token()
		}
		input.ID = id
		p, err := normalizeAccessPolicy(input)
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		if op == "create" {
			policies = append(policies, p)
		} else {
			policies[index] = p
		}
	}
	if err := validateAccessPolicies(policies); err != nil {
		fail(w, 400, err.Error())
		return
	}
	if err := validateAccessReferences(m.sites, m.listeners, policies); err != nil {
		fail(w, 409, "名单正在被监听端口或子规则引用，请先解除关联")
		return
	}
	old := m.accessPolicies
	m.accessPolicies = policies
	if err := m.reloadCertificates(m.requests, false); err != nil {
		m.accessPolicies = old
		fail(w, 400, err.Error())
		return
	}
	if err := saveAccessPolicies(m.db, policies); err != nil {
		m.accessPolicies = old
		if err := m.reloadCertificates(m.requests, false); err != nil {
			m.markEngineInconsistent()
			fail(w, 500, "访问控制保存失败，代理引擎回滚失败")
			return
		}
		fail(w, 500, "访问控制保存失败")
		return
	}
	m.proxyGeneration++
	status := 200
	if op == "create" {
		status = 201
	}
	jsonResponse(w, status, map[string]string{"message": "访问控制已更新"})
}
