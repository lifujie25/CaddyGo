package caddygo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"time"
)

const portCheckService = "https://api.globalping.io/v1/measurements"
const portCheckCooldown = 10 * time.Second

type portCheckResult struct {
	State     string    `json:"state"`
	Family    string    `json:"family"`
	Address   string    `json:"address,omitempty"`
	CheckedAt time.Time `json:"checkedAt"`
	Reachable int       `json:"reachable"`
	Failed    int       `json:"failed"`
	Total     int       `json:"total"`
	Message   string    `json:"message"`
}

type tcpProbeResult struct {
	Status          string `json:"status"`
	ResolvedAddress string `json:"resolvedAddress"`
	Stats           struct {
		Total int `json:"total"`
		Rcv   int `json:"rcv"`
		Drop  int `json:"drop"`
	} `json:"stats"`
}

var checkRequestID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

type portCheckHTTPError struct{ status int }

func (e *portCheckHTTPError) Error() string {
	return fmt.Sprintf("公网探测服务返回 HTTP %d", e.status)
}

func checkJSON(ctx context.Context, client *http.Client, method, endpoint string, body []byte, status int, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != status {
		return &portCheckHTTPError{status: resp.StatusCode}
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 128<<10)).Decode(out)
}

// Globalping TCP ping opens a TCP connection from the external probe.
func probeTCP(ctx context.Context, client *http.Client, service string, ip netip.Addr, port int, interval time.Duration, result *portCheckResult) error {
	payload, err := json.Marshal(map[string]any{
		"target": ip.String(), "type": "ping", "limit": 3, "locations": []map[string]string{{"magic": "world"}},
		"measurementOptions": map[string]any{"protocol": "TCP", "port": port, "packets": 1},
	})
	if err != nil {
		return err
	}
	var start struct {
		ID          string `json:"id"`
		ProbesCount int    `json:"probesCount"`
	}
	if err := checkJSON(ctx, client, http.MethodPost, service, payload, http.StatusAccepted, &start); err != nil {
		return err
	}
	if !checkRequestID.MatchString(start.ID) || start.ProbesCount < 1 || start.ProbesCount > 3 {
		return errors.New("公网探测服务未接受检测")
	}
	result.Total = start.ProbesCount
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		var measurement struct {
			Status  string `json:"status"`
			Results []struct {
				Result tcpProbeResult `json:"result"`
			} `json:"results"`
		}
		if err := checkJSON(ctx, client, http.MethodGet, service+"/"+start.ID, nil, http.StatusOK, &measurement); err != nil {
			return err
		}
		if len(measurement.Results) > result.Total {
			return errors.New("公网探测响应无效")
		}
		result.Reachable, result.Failed = 0, 0
		for _, probe := range measurement.Results {
			entry := probe.Result
			if entry.Status != "finished" {
				continue
			}
			address, addrErr := netip.ParseAddr(entry.ResolvedAddress)
			if addrErr != nil || address.Unmap() != ip.Unmap() {
				continue
			}
			if entry.Stats.Total == 1 && entry.Stats.Rcv == 1 && entry.Stats.Drop == 0 {
				result.Reachable++
			} else if entry.Stats.Total == 1 && entry.Stats.Rcv == 0 && entry.Stats.Drop == 1 {
				result.Failed++
			}
		}
		if measurement.Status != "in-progress" || result.Reachable+result.Failed == result.Total {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// Report service failures separately from a completed TCP probe that failed to connect.
func portCheckErrorMessage(err error) string {
	var response *portCheckHTTPError
	if errors.As(err, &response) {
		switch response.status {
		case http.StatusTooManyRequests:
			return "公网探测服务已限流，请稍后重试（HTTP 429）"
		case http.StatusUnprocessableEntity:
			return "公网探测服务暂时没有可用的探测节点（HTTP 422）"
		default:
			return fmt.Sprintf("公网探测服务请求失败（HTTP %d），请稍后重试", response.status)
		}
	}
	var networkError net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &networkError) && networkError.Timeout()) {
		return "公网探测服务响应超时，请重新检测"
	}
	return "公网探测服务连接或响应异常，请稍后重试"
}

func summarizePortCheck(result *portCheckResult, err error) {
	result.CheckedAt = time.Now()
	switch {
	case result.Reachable > 0:
		result.State = "reachable"
		result.Message = fmt.Sprintf("公网端口已开放，%d 个探测节点连接成功", result.Reachable)
	case result.Total > 0 && result.Failed == result.Total:
		result.State = "unreachable"
		result.Message = fmt.Sprintf("公网端口未开放，%d 个探测节点均未连接成功，请检查端口转发及防火墙", result.Failed)
	case err != nil && result.Failed == 0:
		result.State = "unavailable"
		result.Message = portCheckErrorMessage(err)
	default:
		result.State = "unknown"
		result.Message = "探测结果不完整，无法确认端口是否开放，请重新检测"
		if err != nil {
			result.Message += "。" + portCheckErrorMessage(err)
		}
	}
}

func (m *manager) portListening(port int) bool {
	if m.skip || !m.engineRunning || !m.listenerEnabled(port) {
		return false
	}
	for _, s := range m.sites {
		if s.port() == port && s.Enabled {
			return true
		}
	}
	return false
}

func (m *manager) checkPort(w http.ResponseWriter, r *http.Request) {
	port, err := strconv.Atoi(r.PathValue("port"))
	if err != nil || port < 1 || port > 65535 {
		fail(w, 400, "监听端口无效")
		return
	}
	var in struct {
		Family string `json:"family"`
	}
	if !body(w, r, &in) {
		return
	}
	if in.Family != "ipv4" && in.Family != "ipv6" {
		fail(w, 400, "请选择 IPv4 或 IPv6")
		return
	}
	m.mu.Lock()
	found := false
	for _, g := range m.listeners {
		if g.Port == port {
			found = true
			break
		}
	}
	if !found {
		m.mu.Unlock()
		fail(w, 404, "监听端口不存在")
		return
	}
	if m.skip {
		m.mu.Unlock()
		jsonResponse(w, 200, portCheckResult{State: "unavailable", Family: in.Family, Message: "本地预览已跳过代理引擎，无法检测公网端口"})
		return
	}
	if !m.portListening(port) {
		m.mu.Unlock()
		fail(w, 409, "请先启用监听端口及至少一条子规则")
		return
	}
	if m.portCheckBusy || time.Since(m.portCheckLast) < portCheckCooldown {
		m.mu.Unlock()
		fail(w, 429, "已有公网检测或检测过于频繁，请稍后重试")
		return
	}
	m.portCheckBusy = true
	generation := m.proxyGeneration
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.portCheckBusy = false
		m.portCheckLast = time.Now()
		m.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(r.Context(), 42*time.Second)
	defer cancel()
	result := portCheckResult{Family: in.Family}
	recordType := "A"
	if in.Family == "ipv6" {
		recordType = "AAAA"
	}
	ip, err := publicIP(ctx, recordType)
	if err != nil {
		result.State = "unavailable"
		result.Message = "未取得该地址类型的公网出口 IP，无法开始检测"
		result.CheckedAt = time.Now()
	} else {
		result.Address = net.JoinHostPort(ip.String(), strconv.Itoa(port))
		transport := &http.Transport{DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext}
		defer transport.CloseIdleConnections()
		client := &http.Client{Timeout: 6 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		err = probeTCP(ctx, client, portCheckService, ip, port, 2*time.Second, &result)
		summarizePortCheck(&result, err)
	}
	m.mu.Lock()
	if m.proxyGeneration == generation && m.portListening(port) && r.Context().Err() == nil {
		if m.portChecks[port] == nil {
			m.portChecks[port] = map[string]portCheckResult{}
		}
		m.portChecks[port][in.Family] = result
	} else {
		result.State = "unknown"
		result.Message = "检测期间监听配置已变化，请重新检测"
	}
	m.mu.Unlock()
	jsonResponse(w, 200, result)
}

// Keep the most recent result only for the current, active listener.
func (m *manager) prunePortChecks() {
	for port := range m.portChecks {
		if !m.portListening(port) {
			delete(m.portChecks, port)
		}
	}
}
