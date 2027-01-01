package caddygo

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func syntheticTrafficRecord(second int64, domain string, port, status int, path string) map[string]any {
	return map[string]any{
		"Second": second, "Domain": domain, "Port": port, "Status": status,
		"Method": "GET", "Path": path, "Seconds": 0.042,
		"Source": "private-source.invalid", "VisitorHash": "PRIVATE-VISITOR",
		"Request": map[string]any{"client_ip": "192.0.2.10", "uri": path + "?token=PRIVATE-QUERY", "headers": map[string]any{"Authorization": []string{"PRIVATE-HEADER"}}},
		"Body":    "PRIVATE-BODY",
	}
}

func writeSyntheticTrafficLog(t *testing.T, m *manager, name string, records []map[string]any, compressed bool, suffix string) string {
	t.Helper()
	if err := os.MkdirAll(m.logDir(), 0700); err != nil {
		t.Fatal(err)
	}
	var data bytes.Buffer
	for _, record := range records {
		if err := json.NewEncoder(&data).Encode(record); err != nil {
			t.Fatal(err)
		}
	}
	data.WriteString(suffix)
	path := filepath.Join(m.logDir(), name)
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if compressed {
		writer := gzip.NewWriter(file)
		if _, err = writer.Write(data.Bytes()); err == nil {
			err = writer.Close()
		}
	} else {
		_, err = file.Write(data.Bytes())
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func trafficLogCookie(t *testing.T, m *manager) *http.Cookie {
	t.Helper()
	response := requestTest(t, m, "POST", "/api/auth/setup", `{"username":"admin","password":"test-only-password","confirmPassword":"test-only-password"}`, nil, "")
	if response.Code != http.StatusCreated {
		t.Fatal(response.Code, response.Body.String())
	}
	return response.Result().Cookies()[0]
}

func decodeTrafficLogResponse(t *testing.T, response *httptest.ResponseRecorder) trafficLogResponse {
	t.Helper()
	var result trafficLogResponse
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err, response.Body.String())
	}
	return result
}

func testTrafficLogDiscovery(t *testing.T, root *os.Root, info os.FileInfo) *trafficLogCursor {
	t.Helper()
	handle, err := root.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	cursor := &trafficLogCursor{Directory: info, Discovery: handle}
	t.Cleanup(cursor.closeDiscovery)
	return cursor
}

func TestTrafficRankingsKeepHistoricalDomainIdentity(t *testing.T) {
	m := testManager(t)
	m.traffic.Options.Enabled = true
	hour := time.Now().Unix() / 3600 * 3600
	insert := func(domain string, port int, requests int64, paths counts) {
		t.Helper()
		bucket := trafficBucket{totals: totals{Requests: requests}, Paths: paths}
		data, err := json.Marshal(bucket)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = m.db.Exec("INSERT INTO traffic_hours VALUES(?,?,?,?)", hour, domain, port, data); err != nil {
			t.Fatal(err)
		}
	}
	insert("a.example.org", 443, 100, counts{"GET /api": 100})
	insert("a.example.org", 8443, 20, counts{"GET /api": 20})
	insert("b.example.org", 443, 80, counts{"GET /api": 80})
	insert("*.example.net", 443, 40, counts{"GET /api": 40, "bad path": 1})
	insert("unattributable", 443, 5, counts{"GET /hidden": 5})

	response := httptest.NewRecorder()
	m.getTraffic(response, httptest.NewRequest("GET", "/api/traffic?hours=24", nil))
	var report struct {
		Summary totals
		Series  []totals
		Domains counts
		Paths   counts
	}
	if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if response.Code != 200 || report.Summary.Requests != 245 || len(report.Series) != 24 {
		t.Fatal(response.Code, response.Body.String())
	}
	if report.Domains["a.example.org"] != 120 || report.Domains["b.example.org"] != 80 || report.Domains["*.example.net（泛域名汇总）"] != 40 {
		t.Fatal(report.Domains)
	}
	if report.Paths["a.example.org · GET /api"] != 120 || report.Paths["b.example.org · GET /api"] != 80 || report.Paths["*.example.net（泛域名汇总） · GET /api"] != 40 || len(report.Paths) != 3 {
		t.Fatal(report.Paths)
	}

	response = httptest.NewRecorder()
	m.getTraffic(response, httptest.NewRequest("GET", "/api/traffic?hours=24&port=443", nil))
	if json.Unmarshal(response.Body.Bytes(), &report) != nil || report.Domains["a.example.org"] != 100 || report.Paths["a.example.org · GET /api"] != 100 || report.Summary.Requests != 225 {
		t.Fatal(response.Body.String())
	}
}

func TestTopTrafficCountsDeterministicAndBounded(t *testing.T) {
	values := counts{}
	for index := 0; index < 20; index++ {
		values[fmt.Sprintf("%02d", index)] = 1
	}
	for repeat := 0; repeat < 5; repeat++ {
		top := topTrafficCounts(values)
		if len(top) != 10 {
			t.Fatal(len(top))
		}
		for index := 0; index < 10; index++ {
			if top[fmt.Sprintf("%02d", index)] != 1 {
				t.Fatal(top)
			}
		}
	}
}

func TestTrafficLogsAuthenticationFilteringPrivacyAndPagination(t *testing.T) {
	m := testManager(t)
	m.traffic.Options.Enabled = true
	cookie := trafficLogCookie(t, m)
	now := time.Now().Unix()
	name := time.Now().UTC().Format(logNameFormat) + ".jsonl"
	writeSyntheticTrafficLog(t, m, name, []map[string]any{
		syntheticTrafficRecord(now-1, "a.example.org", 443, 502, "/api/one"),
		syntheticTrafficRecord(now-2, "a.example.org", 443, 200, "/api/other"),
		syntheticTrafficRecord(now-3, "a.example.org", 443, 502, "/api/two"),
		syntheticTrafficRecord(now-3, "a.example.org", 443, 502, "/api/leak?token=PRIVATE-PATH"),
		syntheticTrafficRecord(now-4, "b.example.org", 443, 502, "/api/other-domain"),
	}, false, "{malformed\n"+`{"Second":123,"Domain":"a.example.org"}`)

	unauthenticated := requestTest(t, m, "GET", "/api/traffic/logs?hours=24", "", nil, "")
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatal(unauthenticated.Code)
	}
	base := "/api/traffic/logs?hours=24&domain=a.example.org&port=443&status=502&limit=1"
	firstResponse := requestTest(t, m, "GET", base, "", cookie, "")
	if firstResponse.Code != 200 || firstResponse.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(firstResponse.Code, firstResponse.Body.String())
	}
	first := decodeTrafficLogResponse(t, firstResponse)
	if len(first.Items) != 1 || first.Items[0].Path != "/api/one" || first.Items[0].DurationMS != 42 || !first.HasMore || first.NextCursor == "" {
		t.Fatal(firstResponse.Body.String())
	}
	var fields map[string]any
	if json.Unmarshal(firstResponse.Body.Bytes(), &fields) != nil {
		t.Fatal("invalid response")
	}
	items := fields["items"].([]any)[0].(map[string]any)
	if len(items) != 7 {
		t.Fatal(items)
	}
	for _, private := range []string{"PRIVATE", "192.0.2.10", "Visitor", "Source", "Request", "Body", "Authorization", "token="} {
		if strings.Contains(firstResponse.Body.String(), private) {
			t.Fatal("private field exposed:", private)
		}
	}
	secondResponse := requestTest(t, m, "GET", base+"&cursor="+first.NextCursor, "", cookie, "")
	second := decodeTrafficLogResponse(t, secondResponse)
	if secondResponse.Code != 200 || len(second.Items) != 1 || second.Items[0].Path != "/api/two" || second.HasMore || second.NextCursor != "" {
		t.Fatal(secondResponse.Body.String())
	}
	if reused := requestTest(t, m, "GET", base+"&cursor="+first.NextCursor, "", cookie, ""); reused.Code != http.StatusBadRequest {
		t.Fatal("cursor reuse:", reused.Code)
	}
}

func TestTrafficLogsRejectInvalidInputsBeforeScanning(t *testing.T) {
	m := testManager(t)
	m.traffic.Options.Enabled = true
	cookie := trafficLogCookie(t, m)
	if err := os.WriteFile(m.logDir(), []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	invalid := []string{
		"hours=24&hours=168", "unknown=1", "hours=25", "domain=*", "domain=bad",
		"port=%2B443", "port=65536", "status=99", "status=600", "limit=0", "limit=101", "cursor=bad",
	}
	for _, query := range invalid {
		if response := requestTest(t, m, "GET", "/api/traffic/logs?"+query, "", cookie, ""); response.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", query, response.Code, response.Body.String())
		}
	}
	m.traffic.Options.Enabled = false
	disabled := requestTest(t, m, "GET", "/api/traffic/logs?hours=24", "", cookie, "")
	if disabled.Code != 200 || !decodeTrafficLogResponse(t, disabled).Disabled {
		t.Fatal(disabled.Code, disabled.Body.String())
	}
}

func TestTrafficLogsCursorFilterBindingAndConcurrentScan(t *testing.T) {
	m := testManager(t)
	m.traffic.Options.Enabled = true
	cookie := trafficLogCookie(t, m)
	now := time.Now().Unix()
	writeSyntheticTrafficLog(t, m, time.Now().UTC().Format(logNameFormat)+".jsonl", []map[string]any{
		syntheticTrafficRecord(now-1, "a.example.org", 443, 502, "/one"),
		syntheticTrafficRecord(now-2, "a.example.org", 443, 502, "/two"),
	}, false, "")
	base := "/api/traffic/logs?hours=24&domain=a.example.org&port=443&status=502&limit=1"
	first := decodeTrafficLogResponse(t, requestTest(t, m, "GET", base, "", cookie, ""))
	if first.NextCursor == "" {
		t.Fatal("missing cursor")
	}
	changed := "/api/traffic/logs?hours=24&domain=a.example.org&port=443&status=200&limit=1&cursor=" + first.NextCursor
	if response := requestTest(t, m, "GET", changed, "", cookie, ""); response.Code != http.StatusBadRequest {
		t.Fatal(response.Code, response.Body.String())
	}
	m.traffic.logs.scan.Lock()
	response := requestTest(t, m, "GET", "/api/traffic/logs?hours=24", "", cookie, "")
	m.traffic.logs.scan.Unlock()
	if response.Code != http.StatusTooManyRequests {
		t.Fatal(response.Code, response.Body.String())
	}
}

func TestTrafficLogsMalformedActiveGzipAndDeletedSegments(t *testing.T) {
	m := testManager(t)
	m.traffic.Options.Enabled = true
	now := time.Now()
	activeName := now.UTC().Format(logNameFormat) + ".jsonl"
	active := writeSyntheticTrafficLog(t, m, activeName, nil, false, "not-json\n"+strings.Repeat("x", trafficLogLineMax+1)+"\n"+`{"Second":1,"Domain":"a.example.org","Port":443,"Status":200,"Method":"GET","Path":"/partial","Seconds":1}`)
	oldName := now.Add(-time.Second).UTC().Format(logNameFormat) + ".jsonl.gz"
	writeSyntheticTrafficLog(t, m, oldName, []map[string]any{syntheticTrafficRecord(now.Unix()-1, "a.example.org", 443, 200, "/archive")}, true, "")
	root, info, err := m.openTrafficLogDirectory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	discovery := testTrafficLogDiscovery(t, root, info)
	discovery.discoverBatch(context.Background(), root, trafficLogDirectoryBatch)
	root.Close()
	if discovery.Incomplete != "" || len(discovery.Files) != 2 || discovery.Discovery != nil {
		t.Fatal("batch", len(discovery.Files), discovery.Incomplete)
	}
	line, _ := json.Marshal(syntheticTrafficRecord(now.Unix()-1, "a.example.org", 443, 200, "/archive"))
	if _, ok := trafficLogItemFromLine(line); !ok {
		t.Fatal("synthetic record rejected")
	}
	response := httptest.NewRecorder()
	m.getTrafficLogs(response, httptest.NewRequest("GET", "/api/traffic/logs?hours=24", nil))
	result := decodeTrafficLogResponse(t, response)
	if response.Code != 200 || len(result.Items) != 1 || result.Items[0].Path != "/archive" {
		t.Fatal(response.Code, response.Body.String())
	}

	writeSyntheticTrafficLog(t, m, activeName, []map[string]any{
		syntheticTrafficRecord(now.Unix(), "a.example.org", 443, 200, "/one"),
		syntheticTrafficRecord(now.Unix()-1, "a.example.org", 443, 200, "/two"),
	}, false, "")
	firstResponse := httptest.NewRecorder()
	m.getTrafficLogs(firstResponse, httptest.NewRequest("GET", "/api/traffic/logs?hours=24&limit=1", nil))
	first := decodeTrafficLogResponse(t, firstResponse)
	if first.NextCursor == "" {
		t.Fatal(firstResponse.Body.String())
	}
	if err := os.Remove(active); err != nil {
		t.Fatal(err)
	}
	secondResponse := httptest.NewRecorder()
	m.getTrafficLogs(secondResponse, httptest.NewRequest("GET", "/api/traffic/logs?hours=24&limit=1&cursor="+first.NextCursor, nil))
	second := decodeTrafficLogResponse(t, secondResponse)
	if secondResponse.Code != 200 || !second.Incomplete || !second.HasMore || second.Reason != "logs_changed" {
		t.Fatal(secondResponse.Code, secondResponse.Body.String())
	}
	third := httptest.NewRecorder()
	m.getTrafficLogs(third, httptest.NewRequest("GET", "/api/traffic/logs?hours=24&limit=1&cursor="+second.NextCursor, nil))
	last := decodeTrafficLogResponse(t, third)
	if len(last.Items) != 1 || last.Items[0].Path != "/archive" || !last.Partial || !last.Incomplete || last.HasMore {
		t.Fatal(third.Body.String())
	}
}

func TestTrafficLogsSegmentAndResponseBudgets(t *testing.T) {
	m := testManager(t)
	m.traffic.Options.Enabled = true
	now := time.Now()
	for index := 0; index < 9; index++ {
		name := now.Add(-time.Duration(index)*time.Second).UTC().Format(logNameFormat) + ".jsonl.gz"
		writeSyntheticTrafficLog(t, m, name, []map[string]any{syntheticTrafficRecord(now.Unix()-int64(index), "a.example.org", 443, 200, fmt.Sprintf("/%d", index))}, true, "")
	}
	response := httptest.NewRecorder()
	m.getTrafficLogs(response, httptest.NewRequest("GET", "/api/traffic/logs?hours=24&limit=100", nil))
	first := decodeTrafficLogResponse(t, response)
	if len(first.Items) != trafficLogSegmentsMax || !first.HasMore || !first.Partial || first.Reason != "scan_budget" || first.NextCursor == "" {
		t.Fatal(response.Body.String())
	}
	response = httptest.NewRecorder()
	m.getTrafficLogs(response, httptest.NewRequest("GET", "/api/traffic/logs?hours=24&limit=100&cursor="+first.NextCursor, nil))
	second := decodeTrafficLogResponse(t, response)
	if len(second.Items) != 1 || second.HasMore || second.Partial || second.Incomplete {
		t.Fatal(response.Body.String())
	}

	m = testManager(t)
	m.traffic.Options.Enabled = true
	records := []map[string]any{}
	for index := 0; index < trafficLogPageMax; index++ {
		records = append(records, syntheticTrafficRecord(now.Unix()-int64(index), "a.example.org", 443, 200, "/"+strings.Repeat("<", 511)))
	}
	writeSyntheticTrafficLog(t, m, now.UTC().Format(logNameFormat)+".jsonl", records, false, "")
	response = httptest.NewRecorder()
	m.getTrafficLogs(response, httptest.NewRequest("GET", "/api/traffic/logs?hours=24&limit=100", nil))
	if response.Code != 200 || response.Body.Len() > trafficLogResponseMax {
		t.Fatal(response.Code, response.Body.Len())
	}
	paged := decodeTrafficLogResponse(t, response)
	if len(paged.Items) == 0 || len(paged.Items) >= trafficLogPageMax || !paged.HasMore {
		t.Fatal(len(paged.Items), paged.HasMore)
	}
}

func testTrafficLogCursorState(t *testing.T, m *manager) *trafficLogState {
	t.Helper()
	state := &m.traffic.logs
	t.Cleanup(func() {
		state.mu.Lock()
		defer state.mu.Unlock()
		for raw := range state.cursors {
			state.dropCursorLocked(raw)
		}
	})
	return state
}

type trafficLogDeadlineAfter struct {
	context.Context
	checks int
}

func (ctx *trafficLogDeadlineAfter) Err() error {
	ctx.checks--
	if ctx.checks <= 0 {
		return context.DeadlineExceeded
	}
	return ctx.Context.Err()
}

func TestTrafficLogsContinueDirectoryDiscovery(t *testing.T) {
	m := testManager(t)
	state := testTrafficLogCursorState(t, m)
	now := time.Now()
	for index := range 7 {
		name := now.Add(-time.Duration(index)*time.Second).UTC().Format(logNameFormat) + ".jsonl"
		records := []map[string]any{syntheticTrafficRecord(now.Unix(), "a.example.org", 443, 200, fmt.Sprintf("/%d", index))}
		writeSyntheticTrafficLog(t, m, name+".gz", records, true, "")
		if index == 3 {
			writeSyntheticTrafficLog(t, m, name, records, false, "")
		}
	}
	query := trafficLogQuery{Hours: 24, Limit: 50}
	ctx := context.Background()
	// Expire immediately after one directory entry has been discovered.
	first, ok, err := m.trafficLogPage(&trafficLogDeadlineAfter{Context: ctx, checks: 5}, "", query, now, 2)
	if err != nil || !ok || !first.HasMore || !first.Partial || first.Incomplete || first.Reason != "scan_budget" || len(first.Items) != 0 {
		t.Fatal(first, ok, err)
	}
	state.mu.Lock()
	saved := state.cursors[first.NextCursor]
	iterator := saved.Discovery
	state.mu.Unlock()
	if iterator == nil {
		t.Fatal("deadline lost the directory iterator")
	}
	seen := map[string]bool{}
	page := first
	for turn := 0; page.HasMore && turn < 8; turn++ {
		previous := page.NextCursor
		page, ok, err = m.trafficLogPage(ctx, previous, query, now, 2)
		if err != nil || !ok || page.Incomplete || page.Partial != page.HasMore || page.NextCursor == previous || len(page.Items) > 2 {
			t.Fatal(turn, page, ok, err)
		}
		for _, item := range page.Items {
			if seen[item.Path] {
				t.Fatal("repeated record", item.Path)
			}
			seen[item.Path] = true
		}
	}
	if page.HasMore || len(seen) != 7 {
		t.Fatal(page, seen)
	}
	if iterator.Fd() != ^uintptr(0) {
		t.Fatal("iterator still open at end of discovery")
	}
}

func TestTrafficLogsDirectoryMutationEndsDiscovery(t *testing.T) {
	m := testManager(t)
	state := testTrafficLogCursorState(t, m)
	now := time.Now()
	name := now.UTC().Format(logNameFormat) + ".jsonl"
	records := []map[string]any{syntheticTrafficRecord(now.Unix(), "a.example.org", 443, 200, "/rotated")}
	plain := writeSyntheticTrafficLog(t, m, name, records, false, "")
	ctx := context.Background()
	query := trafficLogQuery{Hours: 24, Limit: 50}
	first, ok, err := m.trafficLogPage(ctx, "", query, now, 1)
	if err != nil || !ok || !first.HasMore || first.Incomplete || len(first.Items) != 1 {
		t.Fatal(first, ok, err)
	}
	iterator := state.cursors[first.NextCursor].Discovery
	writeSyntheticTrafficLog(t, m, name+".gz", records, true, "")
	if err := os.Remove(plain); err != nil {
		t.Fatal(err)
	}
	// Make the namespace change distinguishable on coarse timestamp filesystems.
	if err := os.Chtimes(m.logDir(), now.Add(time.Minute), now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	last, ok, err := m.trafficLogPage(ctx, first.NextCursor, query, now, 1)
	if err != nil || !ok || last.HasMore || !last.Partial || !last.Incomplete || last.Reason != "logs_changed" || len(last.Items) != 0 {
		t.Fatal(last, ok, err)
	}
	if iterator.Fd() != ^uintptr(0) {
		t.Fatal("iterator still open after rotation")
	}
}

func TestTrafficLogsDirectoryIteratorEvictionAndExpiry(t *testing.T) {
	m := testManager(t)
	state := testTrafficLogCursorState(t, m)
	now := time.Now()
	writeSyntheticTrafficLog(t, m, now.UTC().Format(logNameFormat)+".jsonl", nil, false, "")
	query := trafficLogQuery{Hours: 24, Limit: 50}
	iterators := map[string]*os.File{}
	var latest string
	for range trafficLogCursorMax + 1 {
		page, ok, err := m.trafficLogPage(context.Background(), "", query, now, 1)
		if err != nil || !ok || !page.HasMore || !page.Partial || page.Incomplete {
			t.Fatal(page, ok, err)
		}
		latest = page.NextCursor
		iterators[latest] = state.cursors[latest].Discovery
	}
	if len(state.cursors) != trafficLogCursorMax {
		t.Fatal("wrong number of cursors", len(state.cursors))
	}
	for raw, iterator := range iterators {
		if state.cursors[raw] == nil {
			if iterator.Fd() != ^uintptr(0) {
				t.Fatal("evicted iterator still open")
			}
		}
	}
	// Let the real expiry callback run without waiting five minutes or making another request.
	state.mu.Lock()
	state.cursors[latest].expiry.Reset(0)
	state.mu.Unlock()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		state.mu.Lock()
		expired := state.cursors[latest] == nil
		state.mu.Unlock()
		if expired {
			if iterators[latest].Fd() != ^uintptr(0) {
				t.Fatal("expired iterator still open")
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("cursor did not expire")
}

func TestTrafficLogsFreezeWindowAndActiveFileSize(t *testing.T) {
	for _, hours := range []int{24, 168} {
		t.Run(fmt.Sprint(hours), func(t *testing.T) {
			m := testManager(t)
			ctx := context.Background()
			now := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
			start, end, _ := trafficWindow(now, hours)
			path := writeSyntheticTrafficLog(t, m, now.UTC().Format(logNameFormat)+".jsonl", []map[string]any{
				syntheticTrafficRecord(end-1, "*.example.org", 443, 200, "/recent"),
				syntheticTrafficRecord(start+1, "*.example.org", 443, 200, "/pending"),
				syntheticTrafficRecord(start, "*.example.org", 443, 200, "/at-start"),
				syntheticTrafficRecord(start-1, "*.example.org", 443, 200, "/too-old"),
				syntheticTrafficRecord(end, "*.example.org", 443, 200, "/too-new"),
			}, false, "")
			query := trafficLogQuery{Hours: hours, Limit: 1, Domain: "*.example.org"}
			first, ok, err := m.trafficLogPage(ctx, "", query, now, trafficLogDirectoryBatch)
			if err != nil || !ok || !first.HasMore || len(first.Items) != 1 || first.Items[0].Path != "/recent" {
				t.Fatal(first, ok, err)
			}
			file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			writeErr := json.NewEncoder(file).Encode(syntheticTrafficRecord(end-1, "*.example.org", 443, 200, "/appended"))
			if err := file.Close(); err != nil || writeErr != nil {
				t.Fatal(err, writeErr)
			}
			for _, want := range []string{"/pending", "/at-start"} {
				first, ok, err = m.trafficLogPage(ctx, first.NextCursor, query, now.Add(2*time.Second), trafficLogDirectoryBatch)
				if err != nil || !ok || first.Partial || len(first.Items) != 1 || first.Items[0].Path != want || first.HasMore != (want == "/pending") {
					t.Fatal(first, ok, err)
				}
			}
		})
	}
}

func TestTrafficLogsDeferHealthySegmentsAndSeekActiveFile(t *testing.T) {
	for _, compressed := range []bool{false, true} {
		t.Run(fmt.Sprint("gzip=", compressed), func(t *testing.T) {
			m := testManager(t)
			now := time.Now()
			name := now.UTC().Format(logNameFormat) + ".jsonl"
			if compressed {
				name += ".gz"
			}
			head := strings.Repeat(strings.Repeat("x", 255)+"\n", 4095)
			line, err := json.Marshal(syntheticTrafficRecord(now.Unix(), "a.example.org", 443, 200, "/segment-tail"))
			if err != nil {
				t.Fatal(err)
			}
			writeSyntheticTrafficLog(t, m, name, nil, compressed, head+string(line)+"\n")
			ctx := context.Background()
			root, info, err := m.openTrafficLogDirectory(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			discovery := testTrafficLogDiscovery(t, root, info)
			discovery.discoverBatch(ctx, root, trafficLogDirectoryBatch)
			files := discovery.Files
			if len(files) != 1 || discovery.Incomplete != "" {
				t.Fatal(files, discovery.Incomplete)
			}
			cursor := trafficLogCursor{Query: trafficLogQuery{Limit: 50}, Start: now.Unix(), End: now.Unix() + 1}
			var response trafficLogResponse
			budget := trafficLogBudget{decoded: 1 << 19, compressed: trafficLogCompressedMax}
			result := readTrafficLogSegment(ctx, root, files[0], &cursor, &response, &budget)
			if result != trafficLogSegmentDeferred || cursor.Offset != 0 || len(response.Items) != 0 || budget.decoded != 1<<19 {
				t.Fatal(result, cursor.Offset, budget, response)
			}
			// A continuation starts at the last complete line on either format.
			cursor.Offset = int64(len(head))
			budget.decoded = trafficLogDecodedMax
			result = readTrafficLogSegment(ctx, root, files[0], &cursor, &response, &budget)
			if result != trafficLogSegmentDone || len(response.Items) != 1 || response.Items[0].Path != "/segment-tail" {
				t.Fatal(result, response)
			}
			if !compressed && trafficLogDecodedMax-budget.decoded != int64(len(line)+1) {
				t.Fatal("plain continuation read previously scanned bytes", budget.decoded)
			}
		})
	}
}

func TestTrafficLogsOversizeAndCorruptArchivesStayIncomplete(t *testing.T) {
	for _, oversized := range []bool{false, true} {
		t.Run(fmt.Sprint("oversized=", oversized), func(t *testing.T) {
			m := testManager(t)
			now := time.Now()
			name := func(age int) string {
				return now.Add(-time.Duration(age)*time.Second).UTC().Format(logNameFormat) + ".jsonl.gz"
			}
			suffix := ""
			if oversized {
				suffix = strings.Repeat("x", trafficLogSegmentMax+1)
			}
			path := writeSyntheticTrafficLog(t, m, name(0), nil, true, suffix)
			if !oversized {
				if err := os.WriteFile(path, []byte("invalid gzip"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			writeSyntheticTrafficLog(t, m, name(1), []map[string]any{
				syntheticTrafficRecord(now.Unix()-1, "a.example.org", 443, 200, "/one"),
				syntheticTrafficRecord(now.Unix()-1, "a.example.org", 443, 200, "/two"),
			}, true, "")
			query := trafficLogQuery{Hours: 24, Limit: 1}
			ctx := context.Background()
			first, ok, err := m.trafficLogPage(ctx, "", query, now, trafficLogDirectoryBatch)
			if err != nil || !ok || !first.Incomplete || !first.HasMore || len(first.Items) != 1 || first.Items[0].Path != "/one" {
				t.Fatal(first, ok, err)
			}
			last, ok, err := m.trafficLogPage(ctx, first.NextCursor, query, now, trafficLogDirectoryBatch)
			if err != nil || !ok || !last.Incomplete || last.HasMore || last.Reason != first.Reason || len(last.Items) != 1 || last.Items[0].Path != "/two" {
				t.Fatal(last, ok, err)
			}
		})
	}
}

func TestTrafficLogsRejectReplacedSegments(t *testing.T) {
	for _, symlink := range []bool{false, true} {
		t.Run(fmt.Sprint("symlink=", symlink), func(t *testing.T) {
			if symlink && runtime.GOOS == "windows" {
				t.Skip("file symlinks require Windows privileges")
			}
			m := testManager(t)
			now := time.Now()
			older := now.Add(-time.Second).UTC().Format(logNameFormat) + ".jsonl"
			newer := now.UTC().Format(logNameFormat) + ".jsonl"
			record := func(path string) map[string]any {
				return syntheticTrafficRecord(now.Unix(), "a.example.org", 443, 200, path)
			}
			writeSyntheticTrafficLog(t, m, newer, []map[string]any{record("/one"), record("/two")}, false, "")
			target := writeSyntheticTrafficLog(t, m, older, []map[string]any{record("/good")}, false, "")
			info, err := os.Stat(target)
			if err != nil {
				t.Fatal(err)
			}
			query := trafficLogQuery{Hours: 24, Limit: 1}
			ctx := context.Background()
			first, ok, err := m.trafficLogPage(ctx, "", query, now, trafficLogDirectoryBatch)
			if err != nil || !ok || !first.HasMore {
				t.Fatal(first, ok, err)
			}
			outside := t.TempDir()
			if err := os.Rename(target, filepath.Join(outside, "original")); err != nil {
				t.Fatal(err)
			}
			if symlink {
				external := filepath.Join(outside, "external")
				line, _ := json.Marshal(record("/leak"))
				if err := os.WriteFile(external, append(line, '\n'), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(external, target); err != nil {
					t.Skipf("OS could not create a symlink: %v", err)
				}
			} else {
				writeSyntheticTrafficLog(t, m, older, []map[string]any{record("/leak")}, false, "")
				if err := os.Chtimes(target, info.ModTime(), info.ModTime()); err != nil {
					t.Fatal(err)
				}
				replaced, err := os.Stat(target)
				if err != nil || replaced.Size() != info.Size() || !replaced.ModTime().Equal(info.ModTime()) {
					t.Fatal("replacement must share snapshot metadata", err)
				}
			}
			last, ok, err := m.trafficLogPage(ctx, first.NextCursor, query, now, trafficLogDirectoryBatch)
			if err != nil || !ok || !last.Incomplete || last.Reason != "logs_changed" || last.HasMore || len(last.Items) != 1 || last.Items[0].Path != "/two" {
				t.Fatal(last, ok, err)
			}
		})
	}
}

type trafficLogCancelAfter struct {
	context.Context
	cancel context.CancelFunc
	checks int
}

func (ctx *trafficLogCancelAfter) Err() error {
	ctx.checks--
	if ctx.checks == 0 {
		ctx.cancel()
	}
	return ctx.Context.Err()
}

func TestTrafficLogsCancelDecompression(t *testing.T) {
	m := testManager(t)
	now := time.Now()
	for index := range 4 {
		name := now.Add(-time.Duration(index)*time.Second).UTC().Format(logNameFormat) + ".jsonl.gz"
		writeSyntheticTrafficLog(t, m, name, []map[string]any{syntheticTrafficRecord(now.Unix(), "a.example.org", 443, 200, "/entry")}, true, "")
	}
	root, info, err := m.openTrafficLogDirectory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	discovery := testTrafficLogDiscovery(t, root, info)
	discovery.discoverBatch(context.Background(), root, trafficLogDirectoryBatch)
	files := discovery.Files
	if len(files) != 4 || discovery.Incomplete != "" {
		t.Fatal(len(files), discovery.Incomplete)
	}
	ctx, cancelRead := context.WithCancel(context.Background())
	defer cancelRead()
	cursor := trafficLogCursor{Query: trafficLogQuery{Limit: 50}, Start: now.Unix(), End: now.Unix() + 1}
	var response trafficLogResponse
	budget := trafficLogBudget{decoded: trafficLogDecodedMax, compressed: trafficLogCompressedMax}
	result := readTrafficLogSegment(&trafficLogCancelAfter{Context: ctx, cancel: cancelRead, checks: 3}, root, files[0], &cursor, &response, &budget)
	if result != trafficLogSegmentDeferred || cursor.Offset != 0 || len(response.Items) != 0 {
		t.Fatal(result, cursor.Offset, response)
	}
	result = readTrafficLogSegment(context.Background(), root, files[0], &cursor, &response, &budget)
	if result != trafficLogSegmentDone || len(response.Items) != 1 {
		t.Fatal(result, response)
	}
}

type trafficLogResponseLockCheck struct {
	*httptest.ResponseRecorder
	m *manager
	t *testing.T
}

func (w trafficLogResponseLockCheck) WriteHeader(code int) {
	w.t.Helper()
	if !w.m.traffic.logs.scan.TryLock() {
		w.t.Fatal("scan lock held while writing response")
	}
	w.m.traffic.logs.scan.Unlock()
	w.ResponseRecorder.WriteHeader(code)
}

func TestTrafficLogsExpiredCursorAndResponseUnlock(t *testing.T) {
	m := testManager(t)
	m.traffic.Options.Enabled = true
	now := time.Now()
	writeSyntheticTrafficLog(t, m, now.UTC().Format(logNameFormat)+".jsonl", []map[string]any{
		syntheticTrafficRecord(now.Unix(), "a.example.org", 443, 200, "/one"),
		syntheticTrafficRecord(now.Unix(), "a.example.org", 443, 200, "/two"),
	}, false, "")
	base := "/api/traffic/logs?limit=1"
	response := trafficLogResponseLockCheck{httptest.NewRecorder(), m, t}
	m.getTrafficLogs(response, httptest.NewRequest("GET", base, nil))
	first := decodeTrafficLogResponse(t, response.ResponseRecorder)
	saved := m.traffic.logs.cursors[first.NextCursor]
	if saved == nil {
		t.Fatal("no cursor was saved")
	}
	saved.Created = time.Now().Add(-6 * time.Minute)
	expired := trafficLogResponseLockCheck{httptest.NewRecorder(), m, t}
	m.getTrafficLogs(expired, httptest.NewRequest("GET", base+"&cursor="+first.NextCursor, nil))
	if expired.Code != http.StatusBadRequest || m.traffic.logs.cursors[first.NextCursor] != nil {
		t.Fatal(expired.Code, expired.Body.String())
	}
}

func TestTrafficLogPanelRegressionHooks(t *testing.T) {
	page, err := os.ReadFile("public/index.html")
	if err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile("public/app.js")
	if err != nil {
		t.Fatal(err)
	}
	styles, err := os.ReadFile("public/styles.css")
	if err != nil {
		t.Fatal(err)
	}
	html := string(page)
	for _, token := range []string{`id="traffic-logs"`, `id="traffic-logs-dialog"`, `aria-labelledby="traffic-logs-title"`, `id="traffic-log-status"`, `id="traffic-log-more"`, `<option value="domains">热门域名</option>`} {
		if !strings.Contains(html, token) {
			t.Fatal("missing panel hook", token)
		}
	}
	if strings.Index(html, `value="domains"`) > strings.Index(html, `value="paths"`) {
		t.Fatal("domain ranking is not first")
	}
	for _, token := range []string{"if(!dialog.open)return", "signal:controller.signal", "trafficLogController?.abort()", "version!==trafficLogVersion", "validTrafficLogResponse(data,cursor)"} {
		if !strings.Contains(string(script), token) {
			t.Fatal("missing stale-response or cancellation guard", token)
		}
	}
	for _, token := range []string{"@media(max-width:650px)", ".traffic-log-row {grid-template-columns:minmax(0,1fr) auto", "overflow-wrap:anywhere", ".traffic-log-list {max-height:52dvh"} {
		if !strings.Contains(string(styles), token) {
			t.Fatal("missing responsive log style", token)
		}
	}
}
