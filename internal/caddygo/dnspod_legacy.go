package caddygo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/libdns/libdns"
)

type legacyDNSPod struct {
	job      ddnsJob
	token    string
	recordID string
	client   *http.Client
}

type legacyDNSPodResponse struct {
	Status struct {
		Code string `json:"code"`
	} `json:"status"`
	Record struct {
		ID string `json:"id"`
	} `json:"record"`
	Records []struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Type   string `json:"type"`
		Value  string `json:"value"`
		TTL    string `json:"ttl"`
		Line   string `json:"line"`
		LineID string `json:"line_id"`
	} `json:"records"`
}

func (p *legacyDNSPod) call(ctx context.Context, action, zone string, params url.Values) (legacyDNSPodResponse, error) {
	var result legacyDNSPodResponse
	params.Set("login_token", p.token)
	params.Set("format", "json")
	params.Set("domain", strings.TrimSuffix(zone, "."))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://dnsapi.cn/"+action, strings.NewReader(params.Encode()))
	if err != nil {
		return result, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "CaddyGo DDNS")
	client := p.client
	if client == nil {
		client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	res, err := client.Do(req)
	if err != nil {
		return result, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return result, fmt.Errorf("DNSPod.CN API HTTP %d", res.StatusCode)
	}
	if err := decode(io.LimitReader(res.Body, 128<<10), &result); err != nil {
		return result, errors.New("DNSPod.CN API 返回无效")
	}
	switch result.Status.Code {
	case "1":
		return result, nil
	case "10":
		if action == "Record.List" {
			return result, nil
		}
	case "-1", "-2", "-3":
		return result, errors.New("DNSPod.CN unauthorized")
	case "6", "7", "8":
		return result, errors.New("DNSPod.CN DomainNotFound")
	}
	return result, errors.New("DNSPod.CN API 请求失败")
}

func (p *legacyDNSPod) GetRecords(ctx context.Context, zone string) ([]libdns.Record, error) {
	p.recordID = ""
	name := libdns.RelativeName(p.job.Domain+".", zone)
	result, err := p.call(ctx, "Record.List", zone, url.Values{
		"sub_domain": {name}, "record_type": {p.job.Type}, "record_line_id": {"0"}, "length": {"2"},
	})
	if err != nil {
		return nil, err
	}
	if result.Status.Code == "10" {
		return nil, nil
	}
	if result.Records == nil {
		return nil, errors.New("DNSPod.CN 未返回记录列表")
	}
	var records []libdns.Record
	for _, r := range result.Records {
		defaultLine := r.LineID == "0" || (r.LineID == "" && r.Line == "默认")
		if r.ID == "" || !strings.EqualFold(r.Name, name) || r.Type != p.job.Type || !defaultLine {
			return nil, errors.New("DNSPod.CN 返回非目标记录")
		}
		p.recordID = r.ID
		ttl, err := strconv.Atoi(r.TTL)
		if err != nil || ttl <= 0 {
			return nil, errors.New("DNSPod.CN 返回无效 TTL")
		}
		records = append(records, libdns.RR{Name: r.Name, Type: r.Type, Data: r.Value, TTL: time.Duration(ttl) * time.Second})
	}
	return records, nil
}

func (p *legacyDNSPod) SetRecords(ctx context.Context, zone string, records []libdns.Record) ([]libdns.Record, error) {
	if len(records) != 1 {
		return nil, errors.New("每次仅允许更新单个 DDNS 记录")
	}
	rr := records[0].RR()
	params := url.Values{
		"sub_domain": {rr.Name}, "record_type": {rr.Type}, "record_line_id": {"0"},
		"value": {rr.Data}, "ttl": {strconv.FormatInt(int64(rr.TTL.Seconds()), 10)},
	}
	action := "Record.Create"
	if p.recordID != "" {
		action = "Record.Modify"
		params.Set("record_id", p.recordID)
	}
	result, err := p.call(ctx, action, zone, params)
	if err != nil {
		return nil, err
	}
	if result.Record.ID == "" || (p.recordID != "" && result.Record.ID != p.recordID) {
		return nil, errors.New("DNS 服务商未确认目标记录更新")
	}
	return records, nil
}
