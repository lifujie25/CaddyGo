package caddygo

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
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

// AliDNS DDNS queries the exact subdomain and record type, independent of the
// zone-wide record count. All RPC calls share the caller's bounded context.
type aliDNS struct {
	job           ddnsJob
	keyID, secret string
	queried       bool
	record        *aliDNSRecord
}

type aliDNSRecord struct {
	ID     string `json:"RecordId"`
	Name   string `json:"RR"`
	Domain string `json:"DomainName"`
	Type   string `json:"Type"`
	Value  string `json:"Value"`
	TTL    int    `json:"TTL"`
	Line   string `json:"Line"`
	Status string `json:"Status"`
	Locked bool   `json:"Locked"`
}

type aliDNSResponse struct {
	Code          string `json:"Code"`
	RecordID      string `json:"RecordId"`
	Total         *int   `json:"TotalCount"`
	DomainRecords struct {
		Record []aliDNSRecord `json:"Record"`
	} `json:"DomainRecords"`
}

func aliEscape(s string) string { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") }

// Alibaba Cloud RPC signature version 1.0 signs the sorted, RFC 3986 encoded
// parameters with the AccessKey secret followed by an ampersand.
func (p *aliDNS) call(ctx context.Context, action string, params url.Values) (aliDNSResponse, error) {
	params.Set("Action", action)
	params.Set("Version", "2015-01-09")
	params.Set("Format", "JSON")
	params.Set("AccessKeyId", p.keyID)
	params.Set("SignatureMethod", "HMAC-SHA1")
	params.Set("SignatureVersion", "1.0")
	params.Set("SignatureNonce", token())
	params.Set("Timestamp", time.Now().UTC().Format("2006-01-02T15:04:05Z"))
	canonical := strings.ReplaceAll(params.Encode(), "+", "%20")
	mac := hmac.New(sha1.New, []byte(p.secret+"&"))
	_, _ = mac.Write([]byte("POST&%2F&" + aliEscape(canonical)))
	params.Set("Signature", base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://alidns.aliyuncs.com/", strings.NewReader(params.Encode()))
	if err != nil {
		return aliDNSResponse{}, err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	client := http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return aliDNSResponse{}, err
	}
	defer response.Body.Close()
	var result aliDNSResponse
	if err := decode(io.LimitReader(response.Body, 1<<20), &result); err != nil {
		return result, errors.New("AliDNS API 返回无效")
	}
	if response.StatusCode != http.StatusOK || result.Code != "" {
		return result, fmt.Errorf("AliDNS API error: HTTP %d %s", response.StatusCode, result.Code)
	}
	return result, nil
}

func (p *aliDNS) GetRecords(ctx context.Context, zone string) ([]libdns.Record, error) {
	p.record, p.queried = nil, false
	zone = strings.TrimSuffix(zone, ".")
	name := libdns.RelativeName(p.job.Domain, zone)
	result, err := p.call(ctx, "DescribeSubDomainRecords", url.Values{
		"DomainName": {zone}, "SubDomain": {p.job.Domain}, "Type": {p.job.Type}, "PageNumber": {"1"}, "PageSize": {"2"},
	})
	if err != nil {
		return nil, err
	}
	if result.Total == nil || *result.Total < 0 {
		return nil, errors.New("AliDNS 未返回记录总数")
	}
	if *result.Total > 1 {
		return nil, errors.New("存在多个同名同类型记录，请先手动处理")
	}
	if *result.Total != len(result.DomainRecords.Record) {
		return nil, errors.New("AliDNS 记录查询结果不完整")
	}
	if *result.Total == 0 {
		p.queried = true
		return nil, nil
	}
	r := result.DomainRecords.Record[0]
	if r.ID == "" || !strings.EqualFold(r.Domain, zone) || !strings.EqualFold(r.Name, name) || r.Type != p.job.Type || r.TTL <= 0 || r.Locked || r.Status != "Enable" {
		return nil, errors.New("AliDNS 目标记录异常、停用或锁定")
	}
	p.record = &r
	p.queried = true
	return []libdns.Record{libdns.RR{Name: r.Name, Type: r.Type, Data: r.Value, TTL: time.Duration(r.TTL) * time.Second}}, nil
}

func (p *aliDNS) SetRecords(ctx context.Context, zone string, records []libdns.Record) ([]libdns.Record, error) {
	if !p.queried || len(records) != 1 {
		return nil, errors.New("请先查询唯一目标 DDNS 记录")
	}
	zone = strings.TrimSuffix(zone, ".")
	rr := records[0].RR()
	name := libdns.RelativeName(p.job.Domain, zone)
	if !strings.EqualFold(rr.Name, name) || rr.Type != p.job.Type {
		return nil, errors.New("AliDNS 更新目标不一致")
	}
	params := url.Values{"RR": {name}, "Type": {rr.Type}, "Value": {rr.Data}, "TTL": {strconv.FormatInt(int64(rr.TTL.Seconds()), 10)}}
	action := "AddDomainRecord"
	if p.record != nil {
		action = "UpdateDomainRecord"
		params.Set("RecordId", p.record.ID)
		if p.record.Line != "" {
			params.Set("Line", p.record.Line)
		}
	} else {
		params.Set("DomainName", zone)
	}
	result, err := p.call(ctx, action, params)
	if err != nil {
		return nil, err
	}
	if result.RecordID == "" || (p.record != nil && result.RecordID != p.record.ID) {
		return nil, errors.New("AliDNS 未确认目标记录 ID")
	}
	return records, nil
}
