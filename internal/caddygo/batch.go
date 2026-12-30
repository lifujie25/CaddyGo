package caddygo

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

type batchInput struct {
	Port   int               `json:"listenPort"`
	Scheme string            `json:"listenScheme"`
	Rules  []json.RawMessage `json:"rules"`
}
type batchRule struct {
	Domain      string `json:"domain"`
	Upstream    string `json:"upstream"`
	Protocol    string `json:"upstreamProtocol"`
	Enabled     *bool  `json:"enabled"`
	Note        string `json:"note"`
	DNSProvider string `json:"dnsProvider"`
}

func (m *manager) batchSites(w http.ResponseWriter, r *http.Request) {
	var in batchInput
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	d.DisallowUnknownFields()
	if d.Decode(&in) != nil || d.Decode(new(any)) != io.EOF || len(in.Rules) == 0 || len(in.Rules) > 500 {
		fail(w, 400, "请使用批量模板，仅支持 1–500 条规则、1 MB 以内，不接受额外字段")
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	found := false
	for _, g := range m.listeners {
		if g.Port == in.Port && g.Scheme == in.Scheme {
			found = true
			break
		}
	}
	if !found {
		fail(w, 409, "监听端口或协议不匹配，请刷新后重试")
		return
	}
	next := copySites(m.sites)
	seen := make(map[string]string, len(next))
	for _, s := range next {
		seen[s.key()] = "已有规则"
	}
	var issues []string
	for i, raw := range in.Rules {
		var row batchRule
		decoder := json.NewDecoder(strings.NewReader(string(raw)))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&row) != nil || row.Enabled == nil || row.Protocol == "" {
			issues = append(issues, fmt.Sprintf("第 %d 条：字段不支持、类型错误或缺少 enabled / upstreamProtocol", i+1))
			continue
		}
		candidate := site{
			Domain: row.Domain, Upstream: row.Upstream, Protocol: row.Protocol,
			Note: row.Note, DNSProvider: row.DNSProvider,
			ListenPort: in.Port, ListenScheme: in.Scheme,
		}
		s, err := (siteInput{site: candidate, Enabled: row.Enabled}).normalized(token())
		if err == nil {
			if previous, ok := seen[s.key()]; ok {
				err = fmt.Errorf("%s 与%s重复", s.key(), previous)
			} else {
				seen[s.key()] = fmt.Sprintf("第 %d 条", i+1)
			}
		}
		if err != nil {
			issues = append(issues, fmt.Sprintf("第 %d 条：%s", i+1, err))
			continue
		}
		next = append(next, s)
	}
	if len(issues) > 0 {
		fail(w, 400, strings.Join(issues, "\n"))
		return
	}
	if err := m.validateProxyPlan(next, m.listeners); err != nil {
		fail(w, 400, err.Error())
		return
	}
	added := next[len(m.sites):]
	if r.URL.Query().Get("apply") == "true" {
		if err := m.commitProxyConfig(next, m.listeners); err != nil {
			fail(w, 400, err.Error())
			return
		}
	}
	jsonResponse(w, 200, added)
}
