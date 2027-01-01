package caddygo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

type portCheckTestTransport func(*http.Request) (*http.Response, error)

func (f portCheckTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func portCheckTestResponse(r *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    r,
	}
}

type portCheckTestPoll struct {
	status int
	body   string
	err    error
}

func runPortCheckTestProbe(t *testing.T, ip netip.Addr, start string, polls []portCheckTestPoll) (portCheckResult, error, int) {
	t.Helper()
	pollCount := 0
	client := &http.Client{Transport: portCheckTestTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost {
			return portCheckTestResponse(r, http.StatusAccepted, start), nil
		}
		if r.Method != http.MethodGet || r.URL.Path != "/abc" {
			return nil, fmt.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if pollCount >= len(polls) {
			return nil, context.DeadlineExceeded
		}
		poll := polls[pollCount]
		pollCount++
		if poll.err != nil {
			return nil, poll.err
		}
		status := poll.status
		if status == 0 {
			status = http.StatusOK
		}
		return portCheckTestResponse(r, status, poll.body), nil
	})}
	result := portCheckResult{Family: "ipv4"}
	if ip.Is6() {
		result.Family = "ipv6"
	}
	err := probeTCP(context.Background(), client, "https://globalping.test", ip, 8899, time.Millisecond, &result)
	summarizePortCheck(&result, err)
	return result, err, pollCount
}

func TestPortCheckRequiresExplicitStats(t *testing.T) {
	ip := netip.MustParseAddr("203.0.113.10")
	start := `{"id":"abc","probesCount":1}`
	tests := []struct {
		name  string
		stats string
	}{
		{"missing total", `{"rcv":0,"drop":1}`},
		{"null total", `{"total":null,"rcv":0,"drop":1}`},
		{"missing rcv", `{"total":1,"drop":1}`},
		{"null rcv", `{"total":1,"rcv":null,"drop":1}`},
		{"missing drop", `{"total":1,"rcv":0}`},
		{"null drop", `{"total":1,"rcv":0,"drop":null}`},
		{"success missing drop", `{"total":1,"rcv":1}`},
		{"success null drop", `{"total":1,"rcv":1,"drop":null}`},
		{"null stats", `null`},
		{"wrong total", `{"total":2,"rcv":0,"drop":1}`},
		{"wrong rcv", `{"total":1,"rcv":2,"drop":0}`},
		{"wrong drop", `{"total":1,"rcv":0,"drop":2}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := `{"status":"finished","results":[{"result":{"status":"finished","resolvedAddress":"203.0.113.10","stats":` + tt.stats + `}}]}`
			got, err, polls := runPortCheckTestProbe(t, ip, start, []portCheckTestPoll{{body: body}})
			if got.State != "unknown" || got.Reachable != 0 || got.Failed != 0 || got.complete || !errors.Is(err, errInvalidPortCheckResponse) || polls != 1 {
				t.Fatalf("got %+v, err=%v, polls=%d; want unknown with no verified results and an invalid-response error after one poll", got, err, polls)
			}
		})
	}
}

func TestPortCheckFinishedPartialAndInvalidPeers(t *testing.T) {
	ip := netip.MustParseAddr("203.0.113.10")
	start := `{"id":"abc","probesCount":2}`
	failed := `{"result":{"status":"finished","resolvedAddress":"203.0.113.10","stats":{"total":1,"rcv":0,"drop":1}}}`
	success := `{"result":{"status":"finished","resolvedAddress":"203.0.113.10","stats":{"total":1,"rcv":1,"drop":0}}}`
	wrongAddress := strings.Replace(success, "203.0.113.10", "203.0.113.11", 1)
	malformed := strings.Replace(failed, `"rcv":0,`, "", 1)
	stringRcv := strings.Replace(failed, `"rcv":0`, `"rcv":"0"`, 1)
	tests := []struct {
		name          string
		entries       string
		wantState     string
		wantReachable int
		wantFailed    int
	}{
		{"partial success", success, "reachable", 1, 0},
		{"partial failure", failed, "unknown", 0, 1},
		{"wrong address before success", wrongAddress + `,` + success, "reachable", 1, 0},
		{"wrong address after success", success + `,` + wrongAddress, "reachable", 1, 0},
		{"failure with malformed peer", failed + `,` + malformed, "unknown", 0, 1},
		{"string rcv before success", stringRcv + `,` + success, "reachable", 1, 0},
		{"string rcv after success", success + `,` + stringRcv, "reachable", 1, 0},
		{"failure with string rcv peer", failed + `,` + stringRcv, "unknown", 0, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := `{"status":"finished","results":[` + tt.entries + `]}`
			got, err, polls := runPortCheckTestProbe(t, ip, start, []portCheckTestPoll{{body: body}})
			if got.State != tt.wantState || got.Reachable != tt.wantReachable || got.Failed != tt.wantFailed || got.complete || polls != 1 {
				t.Fatalf("got %+v, err=%v, polls=%d; want %s with %d reachable and %d failed after one poll, without a completed negative", got, err, polls, tt.wantState, tt.wantReachable, tt.wantFailed)
			}
			if tt.wantState == "unknown" {
				if !errors.Is(err, errInvalidPortCheckResponse) {
					t.Fatalf("got err=%v; want an invalid-response error", err)
				}
			} else if err != nil {
				t.Fatalf("got err=%v; want nil for a verified success", err)
			}
		})
	}
}

func TestPortCheckRejectsTrailingOrOversizedJSON(t *testing.T) {
	ip := netip.MustParseAddr("203.0.113.10")
	start := `{"id":"abc","probesCount":1}`
	valid := `{"status":"finished","results":[{"result":{"status":"finished","resolvedAddress":"203.0.113.10","stats":{"total":1,"rcv":0,"drop":1}}}]}`
	atLimit := valid + strings.Repeat(" ", (128<<10)-len(valid))
	tests := []struct {
		name      string
		poll      portCheckTestPoll
		wantState string
		wantErr   error
	}{
		{"trailing junk", portCheckTestPoll{body: valid + `junk`}, "unknown", errInvalidPortCheckResponse},
		{"trailing JSON value", portCheckTestPoll{body: valid + ` {}`}, "unknown", errInvalidPortCheckResponse},
		{"over size limit", portCheckTestPoll{body: atLimit + " "}, "unknown", errInvalidPortCheckResponse},
		{"exactly at size limit", portCheckTestPoll{body: atLimit}, "unreachable", nil},
		{"network timeout", portCheckTestPoll{err: context.DeadlineExceeded}, "unavailable", context.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err, polls := runPortCheckTestProbe(t, ip, start, []portCheckTestPoll{tt.poll})
			if got.State != tt.wantState || !errors.Is(err, tt.wantErr) || polls != 1 {
				t.Fatalf("got %+v, err=%v, polls=%d; want state=%s, err=%v, polls=1", got, err, polls, tt.wantState, tt.wantErr)
			}
		})
	}
}

func TestPortCheckResponseClassification(t *testing.T) {
	ip := netip.MustParseAddr("203.0.113.10")
	start := `{"id":"abc","probesCount":3}`
	failed := `{"result":{"status":"finished","resolvedAddress":"203.0.113.10","stats":{"total":1,"rcv":0,"drop":1}}}`
	reachable := `{"result":{"status":"finished","resolvedAddress":"203.0.113.10","stats":{"total":1,"rcv":1,"drop":0}}}`
	pending := `{"result":{"status":"in-progress"}}`
	tests := []struct {
		name      string
		polls     []portCheckTestPoll
		wantState string
		wantErr   bool
		wantPolls int
	}{
		{
			name:      "complete failure",
			polls:     []portCheckTestPoll{{body: `{"status":"finished","results":[` + failed + `,` + failed + `,` + failed + `]}`}},
			wantState: "unreachable",
			wantPolls: 1,
		},
		{
			name:      "finished partial response",
			polls:     []portCheckTestPoll{{body: `{"status":"finished","results":[` + failed + `,` + failed + `]}`}},
			wantState: "unknown",
			wantErr:   true,
			wantPolls: 1,
		},
		{
			name:      "partial failure then timeout",
			polls:     []portCheckTestPoll{{body: `{"status":"in-progress","results":[` + failed + `,` + failed + `,` + pending + `]}`}},
			wantState: "unknown",
			wantErr:   true,
			wantPolls: 1,
		},
		{
			name:      "all failed but still running",
			polls:     []portCheckTestPoll{{body: `{"status":"in-progress","results":[` + failed + `,` + failed + `,` + failed + `]}`}},
			wantState: "unknown",
			wantErr:   true,
			wantPolls: 1,
		},
		{
			name: "wrong target address",
			polls: []portCheckTestPoll{{body: `{"status":"finished","results":[` + failed + `,` + failed + `,` +
				`{"result":{"status":"finished","resolvedAddress":"198.51.100.9","stats":{"total":1,"rcv":0,"drop":1}}}]}`}},
			wantState: "unknown",
			wantErr:   true,
			wantPolls: 1,
		},
		{
			name: "missing statistics",
			polls: []portCheckTestPoll{{body: `{"status":"finished","results":[` + failed + `,` + failed + `,` +
				`{"result":{"status":"finished","resolvedAddress":"203.0.113.10"}}]}`}},
			wantState: "unknown",
			wantErr:   true,
			wantPolls: 1,
		},
		{
			name: "inconsistent statistics",
			polls: []portCheckTestPoll{{body: `{"status":"finished","results":[` + failed + `,` + failed + `,` +
				`{"result":{"status":"finished","resolvedAddress":"203.0.113.10","stats":{"total":1,"rcv":1,"drop":1}}}]}`}},
			wantState: "unknown",
			wantErr:   true,
			wantPolls: 1,
		},
		{
			name:      "too many results",
			polls:     []portCheckTestPoll{{body: `{"status":"in-progress","results":[` + failed + `,` + failed + `,` + failed + `,` + failed + `]}`}},
			wantState: "unknown",
			wantErr:   true,
			wantPolls: 1,
		},
		{
			name:      "invalid measurement status",
			polls:     []portCheckTestPoll{{body: `{"status":"unexpected","results":[]}`}},
			wantState: "unknown",
			wantErr:   true,
			wantPolls: 1,
		},
		{
			name:      "malformed JSON",
			polls:     []portCheckTestPoll{{body: `{`}},
			wantState: "unknown",
			wantErr:   true,
			wantPolls: 1,
		},
		{
			name:      "polling rate limit",
			polls:     []portCheckTestPoll{{status: http.StatusTooManyRequests, body: `{}`}},
			wantState: "unavailable",
			wantErr:   true,
			wantPolls: 1,
		},
		{
			name:      "early positive with pending probes",
			polls:     []portCheckTestPoll{{body: `{"status":"in-progress","results":[` + reachable + `,` + pending + `,` + pending + `]}`}},
			wantState: "reachable",
			wantPolls: 1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result, err, polls := runPortCheckTestProbe(t, ip, start, tc.polls)
			if result.State != tc.wantState || (err != nil) != tc.wantErr || polls != tc.wantPolls {
				t.Fatalf("state=%q err=%v polls=%d, want %q err=%t polls=%d; result=%+v", result.State, err, polls, tc.wantState, tc.wantErr, tc.wantPolls, result)
			}
			if result.State == "unreachable" && (!result.complete || result.Failed != 3) {
				t.Fatalf("closed result was not complete: %+v", result)
			}
		})
	}
}

func TestPortCheckIPv6EarlyPositiveAndWrongFamily(t *testing.T) {
	ip := netip.MustParseAddr("2001:db8::10")
	start := `{"id":"abc","probesCount":3}`
	positive := `{"status":"in-progress","results":[{"result":{"status":"finished","resolvedAddress":"2001:db8::10","stats":{"total":1,"rcv":1,"drop":0}}},{"result":{"status":"in-progress"}}]}`
	result, err, polls := runPortCheckTestProbe(t, ip, start, []portCheckTestPoll{{body: positive}})
	if err != nil || polls != 1 || result.State != "reachable" || result.Reachable != 1 || result.Failed != 0 || result.Total != 3 {
		t.Fatalf("IPv6 early positive: %+v err=%v polls=%d", result, err, polls)
	}
	wrongFamily := `{"status":"finished","results":[{"result":{"status":"finished","resolvedAddress":"203.0.113.10","stats":{"total":1,"rcv":0,"drop":1}}},{"result":{"status":"finished","resolvedAddress":"2001:db8::10","stats":{"total":1,"rcv":0,"drop":1}}},{"result":{"status":"finished","resolvedAddress":"2001:db8::10","stats":{"total":1,"rcv":0,"drop":1}}}]}`
	result, err, _ = runPortCheckTestProbe(t, ip, start, []portCheckTestPoll{{body: wrongFamily}})
	if err == nil || result.State != "unknown" {
		t.Fatalf("wrong address family accepted: %+v err=%v", result, err)
	}
}

func TestPortCheckRejectsInvalidAcceptedResponse(t *testing.T) {
	for _, start := range []string{
		`{"id":"abc","probesCount":0}`,
		`{"id":"abc","probesCount":4}`,
		`{"id":"bad id","probesCount":3}`,
		`{`,
	} {
		result, err, polls := runPortCheckTestProbe(t, netip.MustParseAddr("203.0.113.10"), start, nil)
		if err == nil || polls != 0 || result.State == "unreachable" {
			t.Fatalf("invalid accepted response %q: %+v err=%v polls=%d", start, result, err, polls)
		}
	}
}

func TestPortCheckIPHedgedLookupCancelsSlowSource(t *testing.T) {
	slowCanceled := make(chan struct{})
	var mu sync.Mutex
	var requests []string
	active, maxActive := 0, 0
	client := &http.Client{Transport: portCheckTestTransport(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		requests = append(requests, r.URL.Path)
		active++
		if active > maxActive {
			maxActive = active
		}
		mu.Unlock()
		defer func() {
			mu.Lock()
			active--
			mu.Unlock()
		}()
		switch r.URL.Path {
		case "/slow":
			<-r.Context().Done()
			close(slowCanceled)
			return nil, r.Context().Err()
		case "/fast":
			return portCheckTestResponse(r, http.StatusOK, "198.51.100.8\n"), nil
		default:
			return nil, fmt.Errorf("unexpected source %s", r.URL.Path)
		}
	})}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ip, err := portCheckIPFromSources(ctx, client, "A", []string{
		"https://example.test/slow", "https://example.test/fast", "https://example.test/unused",
	}, 5*time.Millisecond)
	if err != nil || ip != netip.MustParseAddr("198.51.100.8") {
		t.Fatalf("hedged lookup returned %s, %v", ip, err)
	}
	select {
	case <-slowCanceled:
	default:
		t.Fatal("slow source was not canceled before lookup returned")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 2 || requests[0] != "/slow" || requests[1] != "/fast" || maxActive != 2 || active != 0 {
		t.Fatalf("requests=%v maxActive=%d active=%d", requests, maxActive, active)
	}
}

func TestPortCheckIPLookupTimeoutAndCancellation(t *testing.T) {
	var mu sync.Mutex
	active, maxActive, requests := 0, 0, 0
	client := &http.Client{Transport: portCheckTestTransport(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		requests++
		active++
		if active > maxActive {
			maxActive = active
		}
		mu.Unlock()
		<-r.Context().Done()
		mu.Lock()
		active--
		mu.Unlock()
		return nil, r.Context().Err()
	})}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	ip, err := portCheckIPFromSources(ctx, client, "A", []string{
		"https://example.test/one", "https://example.test/two", "https://example.test/three",
	}, time.Millisecond)
	if ip.IsValid() || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout returned %s, %v", ip, err)
	}
	mu.Lock()
	if requests != 2 || maxActive != 2 || active != 0 {
		t.Fatalf("requests=%d maxActive=%d active=%d", requests, maxActive, active)
	}
	mu.Unlock()

	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	requests = 0
	_, err = portCheckIPFromSources(ctx, client, "A", []string{"https://example.test/one"}, time.Millisecond)
	if !errors.Is(err, context.Canceled) || requests != 0 {
		t.Fatalf("pre-canceled lookup made requests: %v, %d", err, requests)
	}
}

func TestPortCheckIPLookupRejectsUnsafeAddresses(t *testing.T) {
	tests := []struct {
		name       string
		recordType string
		body       string
	}{
		{"private IPv4", "A", "192.168.1.8"},
		{"CGNAT", "A", "100.64.0.8"},
		{"wrong IPv4 family", "A", "2400::8"},
		{"mapped address", "A", "::ffff:198.51.100.8"},
		{"wrong IPv6 family", "AAAA", "198.51.100.8"},
		{"overlong response", "A", "198.51.100.8" + strings.Repeat(" ", 128)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: portCheckTestTransport(func(r *http.Request) (*http.Response, error) {
				return portCheckTestResponse(r, http.StatusOK, tc.body), nil
			})}
			ip, err := portCheckIPFromSources(context.Background(), client, tc.recordType, []string{"https://example.test/ip"}, time.Millisecond)
			if err == nil || ip.IsValid() {
				t.Fatalf("unsafe address accepted: %s, %v", ip, err)
			}
		})
	}
	client := &http.Client{Transport: portCheckTestTransport(func(r *http.Request) (*http.Response, error) {
		return portCheckTestResponse(r, http.StatusOK, "2400::7"), nil
	})}
	ip, err := portCheckIPFromSources(context.Background(), client, "AAAA", []string{"https://example.test/ip"}, time.Millisecond)
	if err != nil || ip != netip.MustParseAddr("2400::7") {
		t.Fatalf("valid IPv6 rejected: %s, %v", ip, err)
	}
}

func activePortCheckManager(t *testing.T) (*manager, *http.Cookie) {
	t.Helper()
	m := testManager(t)
	setup := requestTest(t, m, "POST", "/api/auth/setup", `{"username":"admin","password":"test-only-password","confirmPassword":"test-only-password"}`, nil, "")
	cookie := setup.Result().Cookies()[0]
	if w := requestTest(t, m, "POST", "/api/listeners", `{"port":8899,"scheme":"http"}`, cookie, ""); w.Code != http.StatusCreated {
		t.Fatalf("listener create: %s", w.Body)
	}
	proxy := `{"domain":"portcheck.example.net","listenScheme":"http","listenPort":8899,"upstream":"localhost:8080","enabled":true}`
	if w := requestTest(t, m, "POST", "/api/sites", proxy, cookie, ""); w.Code != http.StatusCreated {
		t.Fatalf("site create: %s", w.Body)
	}
	m.mu.Lock()
	m.skip = false
	m.engineRunning = true
	m.mu.Unlock()
	return m, cookie
}

func mockPortCheckBackend(t *testing.T, probe func(context.Context, *http.Client, string, netip.Addr, int, time.Duration, *portCheckResult) error) {
	t.Helper()
	oldLookup, oldProbe := portCheckIPLookup, portCheckTCPProbe
	portCheckIPLookup = func(context.Context, string) (netip.Addr, error) {
		return netip.MustParseAddr("198.51.100.8"), nil
	}
	portCheckTCPProbe = probe
	t.Cleanup(func() {
		portCheckIPLookup, portCheckTCPProbe = oldLookup, oldProbe
	})
}

func TestPortCheckEndpointBusyAndCooldown(t *testing.T) {
	m, cookie := activePortCheckManager(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	mockPortCheckBackend(t, func(ctx context.Context, _ *http.Client, _ string, _ netip.Addr, _ int, _ time.Duration, result *portCheckResult) error {
		close(entered)
		select {
		case <-release:
			result.Total = 3
			result.Reachable = 1
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		first <- requestTest(t, m, "POST", "/api/listeners/8899/check", `{"family":"ipv4"}`, cookie, "")
	}()
	<-entered
	if w := requestTest(t, m, "POST", "/api/listeners/8899/check", `{"family":"ipv4"}`, cookie, ""); w.Code != http.StatusTooManyRequests {
		t.Fatalf("concurrent check was not rejected: %d %s", w.Code, w.Body)
	}
	close(release)
	if w := <-first; w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"state":"reachable"`) {
		t.Fatalf("first check failed: %d %s", w.Code, w.Body)
	}
	if w := requestTest(t, m, "POST", "/api/listeners/8899/check", `{"family":"ipv4"}`, cookie, ""); w.Code != http.StatusTooManyRequests {
		t.Fatalf("cooldown was not enforced: %d %s", w.Code, w.Body)
	}
}

func TestPortCheckEndpointCancellationAndGenerationChange(t *testing.T) {
	t.Run("request cancellation", func(t *testing.T) {
		m, cookie := activePortCheckManager(t)
		entered := make(chan struct{})
		mockPortCheckBackend(t, func(ctx context.Context, _ *http.Client, _ string, _ netip.Addr, _ int, _ time.Duration, _ *portCheckResult) error {
			close(entered)
			<-ctx.Done()
			return ctx.Err()
		})
		ctx, cancel := context.WithCancel(context.Background())
		r := httptest.NewRequest(http.MethodPost, "http://localhost/api/listeners/8899/check", strings.NewReader(`{"family":"ipv4"}`)).WithContext(ctx)
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			m.handler().ServeHTTP(w, r)
			close(done)
		}()
		<-entered
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("canceled request did not return")
		}
		m.mu.Lock()
		busy := m.portCheckBusy
		m.mu.Unlock()
		if busy {
			t.Fatal("canceled request left the checker busy")
		}
	})

	t.Run("configuration generation", func(t *testing.T) {
		m, cookie := activePortCheckManager(t)
		entered := make(chan struct{})
		release := make(chan struct{})
		mockPortCheckBackend(t, func(_ context.Context, _ *http.Client, _ string, _ netip.Addr, _ int, _ time.Duration, result *portCheckResult) error {
			close(entered)
			<-release
			result.Total = 3
			result.Reachable = 1
			return nil
		})
		response := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response <- requestTest(t, m, "POST", "/api/listeners/8899/check", `{"family":"ipv4"}`, cookie, "")
		}()
		<-entered
		m.mu.Lock()
		m.proxyGeneration++
		m.mu.Unlock()
		close(release)
		w := <-response
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"state":"unknown"`) || !strings.Contains(w.Body.String(), "配置已变化") {
			t.Fatalf("configuration change was not rejected: %d %s", w.Code, w.Body)
		}
	})
}

func TestPortCheckEndpointRejectsDisabledListener(t *testing.T) {
	m, cookie := activePortCheckManager(t)
	m.mu.Lock()
	m.listeners[0].Enabled = false
	m.mu.Unlock()
	if w := requestTest(t, m, "POST", "/api/listeners/8899/check", `{"family":"ipv4"}`, cookie, ""); w.Code != http.StatusConflict {
		t.Fatalf("disabled listener was checked: %d %s", w.Code, w.Body)
	}
}
