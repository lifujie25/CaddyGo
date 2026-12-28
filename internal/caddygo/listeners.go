package caddygo

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

type listener struct {
	Port           int    `json:"port"`
	Scheme         string `json:"scheme"`
	Name           string `json:"name"`
	Enabled        bool   `json:"enabled"`
	AccessPolicyID string `json:"accessPolicyId,omitempty"`
}

type listenerInput struct {
	Port           int     `json:"port"`
	Scheme         string  `json:"scheme"`
	Name           *string `json:"name"`
	Enabled        *bool   `json:"enabled"`
	AccessPolicyID *string `json:"accessPolicyId"`
}

func validListener(port int, scheme string) bool {
	return port >= 1 && port <= 65535 && (scheme == "http" || scheme == "https") &&
		!(scheme == "https" && port == 80) && !(scheme == "http" && port == 443)
}

func inferListeners(existing []listener, sites []site) []listener {
	next := append([]listener{}, existing...)
	seen := map[int]bool{}
	for _, group := range next {
		seen[group.Port] = true
	}
	for _, s := range sites {
		if !seen[s.port()] {
			next = append(next, listener{Port: s.port(), Scheme: s.scheme(), Enabled: true})
			seen[s.port()] = true
		}
	}
	return next
}

func validateListeners(groups []listener, sites []site) error {
	if len(groups) > 500 {
		return errors.New("监听端口数量超过 500")
	}
	ports := map[int]string{}
	for _, group := range groups {
		if !validListener(group.Port, group.Scheme) {
			return errors.New("监听协议或端口无效，80 用于 HTTP，443 用于 HTTPS")
		}
		if utf8.RuneCountInString(group.Name) > 80 {
			return errors.New("端口名称不能超过 80 个字符")
		}
		if _, exists := ports[group.Port]; exists {
			return errors.New("监听端口已存在")
		}
		ports[group.Port] = group.Scheme
	}
	for _, s := range sites {
		if ports[s.port()] != s.scheme() {
			return fmt.Errorf("%d 端口的规则协议与监听设置不一致", s.port())
		}
	}
	return nil
}

func activeSites(sites []site, groups []listener) []site {
	disabled := map[int]bool{}
	for _, g := range groups {
		if !g.Enabled {
			disabled[g.Port] = true
		}
	}
	next := copySites(sites)
	for i := range next {
		if disabled[next[i].port()] {
			next[i].Enabled = false
		}
	}
	return next
}
func (m *manager) listenerEnabled(port int) bool {
	for _, g := range m.listeners {
		if g.Port == port {
			return g.Enabled
		}
	}
	return false
}

func (m *manager) loadListeners() error {
	rows, err := m.db.Query("SELECT port,scheme,name,enabled,access_policy_id FROM listeners ORDER BY port")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var g listener
		if err = rows.Scan(&g.Port, &g.Scheme, &g.Name, &g.Enabled, &g.AccessPolicyID); err != nil {
			return err
		}
		m.listeners = append(m.listeners, g)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	return validateListeners(m.listeners, m.sites)
}

func replaceListeners(tx *sql.Tx, groups []listener) error {
	if _, err := tx.Exec("DELETE FROM listeners"); err != nil {
		return err
	}
	stmt, err := tx.Prepare("INSERT INTO listeners(port,scheme,name,enabled,access_policy_id) VALUES(?,?,?,?,?)")
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, g := range groups {
		if _, err = stmt.Exec(g.Port, g.Scheme, g.Name, g.Enabled, g.AccessPolicyID); err != nil {
			return err
		}
	}
	return nil
}

func (m *manager) saveProxyConfig(sites []site, groups []listener, jobs []ddnsJob) error {
	return transaction(m.db, func(tx *sql.Tx) error {
		if err := replaceListeners(tx, groups); err != nil {
			return err
		}
		if err := replaceSites(tx, sites); err != nil {
			return err
		}
		if jobs != nil {
			return replaceJobs(tx, jobs)
		}
		return nil
	})
}

func (m *manager) listListeners(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	type row struct {
		listener
		RuleCount   int                        `json:"ruleCount"`
		ActiveRules int                        `json:"activeRules"`
		Listening   bool                       `json:"listening"`
		PortChecks  map[string]portCheckResult `json:"portChecks,omitempty"`
	}
	groups := append([]listener{}, m.listeners...)
	sort.Slice(groups, func(i, j int) bool { return groups[i].Port < groups[j].Port })
	result := make([]row, 0, len(groups))
	for _, g := range groups {
		item := row{listener: g}
		for _, s := range m.sites {
			if s.port() == g.Port {
				item.RuleCount++
				if g.Enabled && s.Enabled {
					item.ActiveRules++
				}
			}
		}
		item.Listening = item.ActiveRules > 0 && m.engineRunning && !m.skip
		item.PortChecks = m.portChecks[g.Port]
		result = append(result, item)
	}
	jsonResponse(w, 200, result)
}

func (m *manager) createListener(w http.ResponseWriter, r *http.Request) {
	m.changeListener(w, r, "create")
}
func (m *manager) updateListener(w http.ResponseWriter, r *http.Request) {
	m.changeListener(w, r, "update")
}
func (m *manager) deleteListener(w http.ResponseWriter, r *http.Request) {
	m.changeListener(w, r, "delete")
}

func (m *manager) changeListener(w http.ResponseWriter, r *http.Request, op string) {
	var in listenerInput
	if op != "delete" && !body(w, r, &in) {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	nextGroups := append([]listener{}, m.listeners...)
	nextSites := copySites(m.sites)
	idx := -1
	oldPort := 0
	if op != "create" {
		var err error
		oldPort, err = strconv.Atoi(r.PathValue("port"))
		if err != nil {
			fail(w, 400, "监听端口无效")
			return
		}
		for i, g := range nextGroups {
			if g.Port == oldPort {
				idx = i
				break
			}
		}
		if idx < 0 {
			fail(w, 404, "监听端口不存在")
			return
		}
	}
	if op == "delete" {
		nextGroups = append(nextGroups[:idx], nextGroups[idx+1:]...)
		kept := []site{}
		for _, s := range nextSites {
			if s.port() != oldPort {
				kept = append(kept, s)
			}
		}
		nextSites = kept
	} else {
		var g listener
		if op == "create" {
			g = listener{Port: in.Port, Scheme: in.Scheme, Enabled: true}
		} else {
			g = nextGroups[idx]
		}
		if in.Port != 0 {
			g.Port = in.Port
		}
		if in.Scheme != "" {
			g.Scheme = in.Scheme
		}
		if in.Name != nil {
			g.Name = strings.TrimSpace(*in.Name)
		}
		if in.Enabled != nil {
			g.Enabled = *in.Enabled
		}
		if in.AccessPolicyID != nil {
			g.AccessPolicyID = *in.AccessPolicyID
		}
		if strconv.Itoa(g.Port) == m.panelPort && (op == "create" || g.Port != oldPort) {
			fail(w, 400, "监听端口与管理面板端口冲突")
			return
		}
		for i, other := range nextGroups {
			if i != idx && other.Port == g.Port {
				fail(w, 409, "监听端口已存在")
				return
			}
		}
		if op == "create" {
			nextGroups = append(nextGroups, g)
		} else {
			nextGroups[idx] = g
			for i, s := range nextSites {
				if s.port() == oldPort {
					nextSites[i].ListenPort = g.Port
					nextSites[i].ListenScheme = g.Scheme
				}
			}
		}
	}
	if err := m.commitProxyConfig(nextSites, nextGroups); err != nil {
		fail(w, 400, err.Error())
		return
	}
	status := 200
	if op == "create" {
		status = 201
	}
	jsonResponse(w, status, map[string]string{"message": "监听端口已更新"})
}
