package caddygo

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	trafficLogPageDefault    = 50
	trafficLogPageMax        = 100
	trafficLogDirectoryBatch = 256
	trafficLogSegmentsMax    = 8
	trafficLogCompressedMax  = 8 << 20
	trafficLogSegmentMax     = 2 << 20
	trafficLogDecodedMax     = 8 << 20
	trafficLogLineMax        = 64 << 10
	trafficLogResponseMax    = 256 << 10
	trafficLogCursorMax      = 8
	trafficLogCursorTTL      = 5 * time.Minute
)

type trafficLogState struct {
	scan    sync.Mutex
	mu      sync.Mutex
	cursors map[string]*trafficLogCursor
}

type trafficLogQuery struct {
	Hours  int
	Domain string
	Port   int
	Status int
	Limit  int
}

type trafficLogItem struct {
	Timestamp  int64  `json:"timestamp"`
	Domain     string `json:"domain"`
	Port       int    `json:"port"`
	Status     int    `json:"status"`
	Method     string `json:"method"`
	Path       string `json:"path"`
	DurationMS int64  `json:"durationMs"`
}

type trafficLogResponse struct {
	Items      []trafficLogItem `json:"items"`
	NextCursor string           `json:"nextCursor,omitempty"`
	HasMore    bool             `json:"hasMore"`
	Partial    bool             `json:"partial"`
	Incomplete bool             `json:"incomplete,omitempty"`
	Reason     string           `json:"reason,omitempty"`
	Disabled   bool             `json:"disabled,omitempty"`
}

type trafficLogFile struct {
	Name string
	Info os.FileInfo
	Gzip bool
}

type trafficLogCursor struct {
	Query      trafficLogQuery
	Start, End int64
	Directory  os.FileInfo
	Discovery  *os.File
	Files      []trafficLogFile
	Index      int
	Offset     int64
	Discard    bool
	Pending    *trafficLogItem
	Incomplete string
	Created    time.Time
	expiry     *time.Timer
}

func parseTrafficLogQuery(r *http.Request) (trafficLogQuery, bool) {
	query := trafficLogQuery{Hours: 24, Limit: trafficLogPageDefault}
	if len(r.URL.RawQuery) > 2048 {
		return query, false
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return query, false
	}
	for name, entries := range values {
		if len(entries) != 1 || len(entries[0]) > 256 {
			return trafficLogQuery{}, false
		}
		value := entries[0]
		switch name {
		case "hours":
			query.Hours, err = strconv.Atoi(value)
			if err != nil || (query.Hours != 24 && query.Hours != 168 && query.Hours != 720) {
				return trafficLogQuery{}, false
			}
		case "domain":
			if value != "" && !trafficDomainValid(value) {
				return trafficLogQuery{}, false
			}
			query.Domain = value
		case "port":
			if value != "" {
				query.Port, err = decimalQuery(value, 1, 65535)
			}
		case "status":
			if value != "" {
				query.Status, err = decimalQuery(value, 100, 599)
			}
		case "limit":
			query.Limit, err = decimalQuery(value, 1, trafficLogPageMax)
		case "cursor":
			if len(value) != 64 {
				return trafficLogQuery{}, false
			}
			if _, err = hex.DecodeString(value); err != nil {
				return trafficLogQuery{}, false
			}
		default:
			return trafficLogQuery{}, false
		}
		if err != nil {
			return trafficLogQuery{}, false
		}
	}
	return query, true
}

func decimalQuery(value string, minimum, maximum int) (int, error) {
	if value == "" {
		return 0, errors.New("empty")
	}
	for _, digit := range value {
		if digit < '0' || digit > '9' {
			return 0, errors.New("not decimal")
		}
	}
	number, err := strconv.Atoi(value)
	if err != nil || number < minimum || number > maximum {
		return 0, errors.New("out of range")
	}
	return number, nil
}

func (m *manager) getTrafficLogs(w http.ResponseWriter, r *http.Request) {
	query, ok := parseTrafficLogQuery(r)
	if !ok {
		fail(w, http.StatusBadRequest, "日志筛选或游标无效")
		return
	}
	raw := r.URL.Query().Get("cursor")
	m.mu.Lock()
	enabled := m.traffic.Options.Enabled
	m.mu.Unlock()
	if !enabled {
		m.traffic.logs.dropCursor(raw)
		jsonResponse(w, http.StatusOK, trafficLogResponse{Items: []trafficLogItem{}, Disabled: true})
		return
	}
	if !m.traffic.logs.scan.TryLock() {
		fail(w, http.StatusTooManyRequests, "另一日志查询正在进行")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	response, ok, err := m.trafficLogPage(ctx, raw, query, time.Now(), trafficLogDirectoryBatch)
	cancel()
	m.traffic.logs.scan.Unlock()
	if r.Context().Err() != nil {
		m.traffic.logs.dropCursor(response.NextCursor)
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "日志目录读取失败")
		return
	}
	if !ok {
		fail(w, http.StatusBadRequest, "日志游标无效或已过期")
		return
	}
	encoded, err := json.Marshal(response)
	if err != nil || len(encoded)+1 > trafficLogResponseMax {
		m.traffic.logs.dropCursor(response.NextCursor)
		fail(w, http.StatusInternalServerError, "日志响应无法生成")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(append(encoded, '\n')); err != nil {
		m.traffic.logs.dropCursor(response.NextCursor)
	}
}

func (m *manager) trafficLogPage(ctx context.Context, raw string, query trafficLogQuery, now time.Time, directoryBatch int) (trafficLogResponse, bool, error) {
	cursor := trafficLogCursor{Query: query}
	if raw != "" {
		var ok bool
		cursor, ok = m.takeTrafficLogCursor(raw, query)
		if !ok {
			return trafficLogResponse{}, false, nil
		}
	} else {
		cursor.Start, cursor.End, _ = trafficWindow(now, query.Hours)
	}
	defer cursor.closeDiscovery()
	root, info, err := m.openTrafficLogDirectory(ctx)
	if err == nil {
		defer root.Close()
	}
	switch {
	case ctx.Err() != nil:
		return m.scanTrafficLogs(ctx, nil, &cursor), true, nil
	case cursor.Directory != nil && (err != nil || !os.SameFile(cursor.Directory, info)):
		cursor.Incomplete = "logs_changed"
		cursor.Index = len(cursor.Files)
		cursor.closeDiscovery()
	case errors.Is(err, os.ErrNotExist):
		return trafficLogResponse{Items: []trafficLogItem{}}, true, nil
	case err != nil:
		return trafficLogResponse{}, false, err
	case cursor.Directory == nil:
		m.traffic.logs.reserveDiscovery()
		handle, err := root.Open(".")
		if err != nil {
			return trafficLogResponse{}, false, err
		}
		cursor.Directory = info
		cursor.Discovery = handle
	}
	if cursor.Discovery != nil && cursor.Index == len(cursor.Files) {
		cursor.discoverBatch(ctx, root, directoryBatch)
	}
	return m.scanTrafficLogs(ctx, root, &cursor), true, nil
}

func (c *trafficLogCursor) closeDiscovery() {
	if c.Discovery != nil {
		c.Discovery.Close()
		c.Discovery = nil
	}
}

func (m *manager) takeTrafficLogCursor(raw string, query trafficLogQuery) (trafficLogCursor, bool) {
	state := &m.traffic.logs
	state.mu.Lock()
	defer state.mu.Unlock()
	cursor, ok := state.cursors[raw]
	if !ok {
		return trafficLogCursor{}, false
	}
	delete(state.cursors, raw)
	cursor.expiry.Stop()
	cursor.expiry = nil
	if time.Since(cursor.Created) >= trafficLogCursorTTL || cursor.Query != query {
		cursor.closeDiscovery()
		return trafficLogCursor{}, false
	}
	return *cursor, true
}

func (s *trafficLogState) dropCursor(raw string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropCursorLocked(raw)
}

func (s *trafficLogState) dropCursorLocked(raw string) {
	if cursor := s.cursors[raw]; cursor != nil {
		delete(s.cursors, raw)
		cursor.expiry.Stop()
		cursor.closeDiscovery()
	}
}

func (s *trafficLogState) evictOldestCursor() {
	var oldest string
	for raw, cursor := range s.cursors {
		if oldest == "" || cursor.Created.Before(s.cursors[oldest].Created) {
			oldest = raw
		}
	}
	s.dropCursorLocked(oldest)
}

func (s *trafficLogState) reserveDiscovery() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.cursors) < trafficLogCursorMax {
		return
	}
	for _, cursor := range s.cursors {
		if cursor.Discovery == nil {
			return
		}
	}
	s.evictOldestCursor()
}

func (m *manager) saveTrafficLogCursor(cursor *trafficLogCursor) string {
	state := &m.traffic.logs
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.cursors == nil {
		state.cursors = map[string]*trafficLogCursor{}
	}
	if len(state.cursors) >= trafficLogCursorMax {
		state.evictOldestCursor()
	}
	raw := token()
	saved := *cursor
	cursor.Discovery = nil // Transfer the iterator to the new single-use cursor.
	saved.Created = time.Now()
	saved.expiry = time.AfterFunc(trafficLogCursorTTL, func() {
		state.mu.Lock()
		defer state.mu.Unlock()
		if state.cursors[raw] == &saved {
			state.dropCursorLocked(raw)
		}
	})
	state.cursors[raw] = &saved
	return raw
}

func (m *manager) openTrafficLogDirectory(ctx context.Context) (*os.Root, os.FileInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	data, err := os.OpenRoot(m.data)
	if err != nil {
		return nil, nil, err
	}
	defer data.Close()
	info, err := data.Lstat(trafficLogDirName)
	if err != nil {
		return nil, nil, err
	}
	if info.Mode().Type() != os.ModeDir {
		return nil, nil, errors.New("invalid log directory")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	root, err := data.OpenRoot(trafficLogDirName)
	if err != nil {
		return nil, nil, err
	}
	opened, err := root.Stat(".")
	current, statErr := data.Lstat(trafficLogDirName)
	if err != nil || statErr != nil || current.Mode().Type() != os.ModeDir || !os.SameFile(info, opened) || !os.SameFile(info, current) {
		root.Close()
		return nil, nil, errors.New("log directory changed")
	}
	return root, opened, nil
}

func (c *trafficLogCursor) discoverBatch(ctx context.Context, root *os.Root, limit int) {
	c.Files, c.Index = nil, 0
	var files []trafficLogFile
	for entries := 0; entries < limit && ctx.Err() == nil; entries++ {
		// Read one name at a time from the handle's directory buffer so a
		// deadline never drops names already fetched for the next batch.
		names, readErr := c.Discovery.Readdirnames(1)
		for _, name := range names {
			base, compressed := strings.CutSuffix(name, ".gz")
			stamp, ok := strings.CutSuffix(base, ".jsonl")
			if !ok || len(stamp) != len(logNameFormat) {
				continue
			}
			if _, err := time.Parse(logNameFormat, stamp); err != nil {
				continue
			}
			// Root.Lstat captures identity from the directory handle even on Windows.
			info, err := root.Lstat(name)
			if err != nil || !info.Mode().IsRegular() || info.Size() < 0 {
				c.Incomplete = "logs_changed"
				continue
			}
			if !compressed {
				// Prefer the archive even when the two names straddle a batch.
				if archive, err := root.Lstat(name + ".gz"); err == nil && archive.Mode().IsRegular() {
					continue
				}
			}
			files = append(files, trafficLogFile{Name: name, Info: info, Gzip: compressed})
		}
		if readErr != nil {
			c.closeDiscovery()
			if !errors.Is(readErr, io.EOF) {
				c.Incomplete = "logs_changed"
			}
			break
		}
	}
	// A directory mutation can move entries behind the iterator or expose a
	// new archive for a plain segment already served. Keep verified batches
	// and stop discovery with an explicit incomplete result in that case.
	current, err := root.Stat(".")
	if err != nil || !current.ModTime().Equal(c.Directory.ModTime()) {
		c.Incomplete = "logs_changed"
		c.closeDiscovery()
		return
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name > files[j].Name })
	c.Files = files
}

type trafficLogSegmentResult int

const (
	trafficLogSegmentDone trafficLogSegmentResult = iota
	trafficLogSegmentPage
	trafficLogSegmentDeferred
	trafficLogSegmentChanged
	trafficLogSegmentOversize
)

type trafficLogBudget struct {
	decoded, compressed int64
	responseBytes       int
}

func (m *manager) scanTrafficLogs(ctx context.Context, root *os.Root, cursor *trafficLogCursor) trafficLogResponse {
	response := trafficLogResponse{Items: []trafficLogItem{}}
	budget := trafficLogBudget{decoded: trafficLogDecodedMax, compressed: trafficLogCompressedMax}
	if cursor.Pending != nil {
		response.Items = append(response.Items, *cursor.Pending)
		encoded, _ := json.Marshal(*cursor.Pending)
		budget.responseBytes = len(encoded)
		cursor.Pending = nil
	}

scan:
	for opened := 0; cursor.Index < len(cursor.Files); opened++ {
		if ctx.Err() != nil || opened >= trafficLogSegmentsMax {
			response.Partial = true
			break
		}
		file := cursor.Files[cursor.Index]
		switch readTrafficLogSegment(ctx, root, file, cursor, &response, &budget) {
		case trafficLogSegmentPage:
			break scan
		case trafficLogSegmentDeferred:
			response.Partial = true
			break scan
		case trafficLogSegmentChanged:
			cursor.Incomplete = "logs_changed"
		case trafficLogSegmentOversize:
			if cursor.Incomplete == "" {
				cursor.Incomplete = "scan_budget"
			}
		}
		cursor.Index++
		cursor.Offset = 0
		cursor.Discard = false
	}
	if cursor.Index == len(cursor.Files) && (cursor.Directory == nil || cursor.Discovery != nil) {
		response.Partial = true
	}
	if response.Partial || cursor.Pending != nil || cursor.Index < len(cursor.Files) {
		response.HasMore = true
		response.NextCursor = m.saveTrafficLogCursor(cursor)
	}
	if cursor.Incomplete != "" {
		response.Partial = true
		response.Incomplete = true
		response.Reason = cursor.Incomplete
	} else if response.Partial {
		response.Reason = "scan_budget"
	}
	return response
}

type trafficLogReader struct {
	ctx context.Context
	io.Reader
}

func (r trafficLogReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p[:min(len(p), 32<<10)])
}

func readTrafficLogSegment(ctx context.Context, root *os.Root, file trafficLogFile, cursor *trafficLogCursor, response *trafficLogResponse, budget *trafficLogBudget) trafficLogSegmentResult {
	size := file.Info.Size()
	readMax := size - cursor.Offset
	if file.Gzip {
		// A GZIP continuation replays only the bounded decoded prefix and the
		// current page. Reserve enough budget to finish any healthy segment.
		readMax = trafficLogSegmentMax + 1
		if size > trafficLogSegmentMax+(64<<10) {
			return trafficLogSegmentOversize
		}
	} else if size > trafficLogSegmentMax {
		return trafficLogSegmentOversize
	}
	if readMax > budget.decoded || file.Gzip && size > budget.compressed {
		return trafficLogSegmentDeferred
	}
	handle, err := openTrafficLogFile(root, file.Name, file.Info, file.Gzip)
	if err != nil {
		return trafficLogSegmentChanged
	}
	defer handle.Close()
	var source io.Reader = io.NewSectionReader(handle, cursor.Offset, readMax)
	if file.Gzip {
		budget.compressed -= size
		compressed := trafficLogReader{ctx, io.NewSectionReader(handle, 0, size)}
		archive, err := gzip.NewReader(compressed)
		if err != nil {
			if ctx.Err() != nil {
				return trafficLogSegmentDeferred
			}
			return trafficLogSegmentChanged
		}
		defer archive.Close()
		source = archive
	}
	limited := &io.LimitedReader{R: trafficLogReader{ctx, source}, N: readMax}
	defer func() { budget.decoded -= readMax - limited.N }()
	if file.Gzip && cursor.Offset > 0 {
		if _, err := io.CopyN(io.Discard, limited, cursor.Offset); err != nil {
			if ctx.Err() != nil {
				return trafficLogSegmentDeferred
			}
			return trafficLogSegmentChanged
		}
	}
	reader := bufio.NewReaderSize(limited, trafficLogLineMax)
	for ctx.Err() == nil {
		line, err := reader.ReadSlice('\n')
		if file.Gzip && cursor.Offset+int64(len(line)) > trafficLogSegmentMax {
			return trafficLogSegmentOversize
		}
		switch err {
		case io.EOF:
			// An active segment can end in a partially appended record.
			if !file.Gzip && limited.N == 0 || file.Gzip && len(line) == 0 {
				return trafficLogSegmentDone
			}
			return trafficLogSegmentChanged
		case bufio.ErrBufferFull:
			cursor.Offset += int64(len(line))
			cursor.Discard = true
			continue
		case nil:
			cursor.Offset += int64(len(line))
		default:
			if ctx.Err() != nil {
				return trafficLogSegmentDeferred
			}
			return trafficLogSegmentChanged
		}
		if cursor.Discard {
			cursor.Discard = false
			continue
		}
		item, ok := trafficLogItemFromLine(line[:len(line)-1])
		query := cursor.Query
		if !ok || item.Timestamp < cursor.Start || item.Timestamp >= cursor.End || query.Domain != "" && item.Domain != query.Domain || query.Port != 0 && item.Port != query.Port || query.Status != 0 && item.Status != query.Status {
			continue
		}
		encoded, _ := json.Marshal(item)
		if len(response.Items) >= query.Limit || budget.responseBytes+len(encoded) > trafficLogResponseMax-4096 {
			cursor.Pending = &item
			return trafficLogSegmentPage
		}
		response.Items = append(response.Items, item)
		budget.responseBytes += len(encoded)
	}
	return trafficLogSegmentDeferred
}

func openTrafficLogFile(root *os.Root, name string, saved os.FileInfo, compressed bool) (*os.File, error) {
	check := func(info os.FileInfo) bool {
		if !info.Mode().IsRegular() || !os.SameFile(saved, info) || info.Size() < saved.Size() {
			return false
		}
		if compressed || info.Size() == saved.Size() {
			return info.Size() == saved.Size() && info.ModTime().Equal(saved.ModTime())
		}
		return true // The writer may append to the same file past the snapshot.
	}
	info, err := root.Lstat(name)
	if err != nil || !check(info) {
		return nil, errors.New("log segment changed")
	}
	handle, err := root.OpenFile(name, trafficLogOpenFlags, 0)
	if err != nil {
		return nil, err
	}
	opened, statErr := handle.Stat()
	info, err = root.Lstat(name)
	if statErr != nil || err != nil || !check(opened) || !check(info) {
		handle.Close()
		return nil, errors.New("log segment changed")
	}
	return handle, nil
}

func trafficLogItemFromLine(line []byte) (trafficLogItem, bool) {
	var sample struct {
		Second               int64
		Domain, Method, Path string
		Port, Status         int
		Seconds              float64
	}
	if json.Unmarshal(line, &sample) != nil || sample.Second < 1 || sample.Second >= 253402300800 || !trafficDomainValid(sample.Domain) || sample.Port < 1 || sample.Port > 65535 || sample.Status < 100 || sample.Status > 599 || sample.Seconds < 0 || sample.Seconds > 1e9 || !trafficMethodValid(sample.Method) || !trafficPathValid(sample.Path) {
		return trafficLogItem{}, false
	}
	return trafficLogItem{Timestamp: sample.Second, Domain: sample.Domain, Port: sample.Port, Status: sample.Status, Method: sample.Method, Path: sample.Path, DurationMS: int64(math.Round(sample.Seconds * 1000))}, true
}

func trafficMethodValid(method string) bool {
	switch method {
	case "GET", "POST", "HEAD", "PUT", "PATCH", "DELETE", "OPTIONS", "CONNECT", "TRACE", "OTHER":
		return true
	}
	return false
}

func trafficPathValid(path string) bool {
	if path == "(other)" {
		return true
	}
	return len(path) <= 512 && strings.HasPrefix(path, "/") && !strings.ContainsAny(path, "\r\n\x00?#")
}
