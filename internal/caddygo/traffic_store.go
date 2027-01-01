package caddygo

import (
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math"
	"math/bits"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type bucketID struct {
	Hour   int64
	Domain string
	Port   int
}
type counts map[string]int64
type totals struct {
	Requests, In, Out, ClientErrors, ServerErrors int64
	Seconds                                       float64
	P95, Visitors                                 int64
}
type trafficBucket struct {
	totals
	SecurityKnown               int64 `json:",omitempty"`
	SecurityBlocked             int64 `json:",omitempty"`
	Paths, Sources, Codes       counts
	Countries, Cities, Networks counts
	Delays                      [33]int64
	Registers                   [1024]byte
}

func addCount(c *counts, k string, n int64, limit int) {
	if *c == nil {
		*c = counts{}
	}
	if _, ok := (*c)[k]; !ok && len(*c) >= limit {
		// Space-Saving heavy hitters: bounded memory under high-cardinality URLs.
		var min string
		for name, v := range *c {
			if min == "" || v < (*c)[min] {
				min = name
			}
		}
		n += (*c)[min]
		delete(*c, min)
	}
	(*c)[k] += n
}
func (b *trafficBucket) add(s accessSample) {
	if l := s.Location; l != nil {
		if l.Country != "" {
			addCount(&b.Countries, l.Country, 1, 256)
		}
		if l.City != "" {
			addCount(&b.Cities, l.City, 1, 32)
		}
		if l.ASN != "" {
			addCount(&b.Networks, l.ASN, 1, 32)
		}
	}
	b.Requests++
	switch s.Security {
	case securityPassed:
		b.SecurityKnown++
	case securityBlocked:
		b.SecurityKnown++
		b.SecurityBlocked++
	}
	b.In += s.In
	b.Out += s.Out
	b.Seconds += s.Seconds
	if s.Status >= 500 {
		b.ServerErrors++
	} else if s.Status >= 400 {
		b.ClientErrors++
	}
	addCount(&b.Paths, s.Method+" "+s.Path, 1, 64)
	if s.Source != "" {
		addCount(&b.Sources, s.Source, 1, 32)
	}
	addCount(&b.Codes, strconv.Itoa(s.Status), 1, 500)
	b.Delays[min(32, bits.Len64(uint64(s.Seconds*1000)))]++
	if s.HasVisitor {
		i := int(s.Visitor[0])<<2 | int(s.Visitor[1]>>6)
		rank := uint8(1)
		for _, x := range s.Visitor[2:] {
			rank += uint8(bits.LeadingZeros8(x))
			if x != 0 {
				break
			}
		}
		b.Registers[i] = max(b.Registers[i], rank)
	}
}
func (b *trafficBucket) merge(x *trafficBucket) {
	for k, n := range x.Countries {
		addCount(&b.Countries, k, n, 256)
	}
	for k, n := range x.Cities {
		addCount(&b.Cities, k, n, 128)
	}
	for k, n := range x.Networks {
		addCount(&b.Networks, k, n, 128)
	}
	b.Requests += x.Requests
	b.SecurityKnown += x.SecurityKnown
	b.SecurityBlocked += x.SecurityBlocked
	b.In += x.In
	b.Out += x.Out
	b.Seconds += x.Seconds
	b.ClientErrors += x.ClientErrors
	b.ServerErrors += x.ServerErrors
	for k, n := range x.Sources {
		addCount(&b.Sources, k, n, 128)
	}
	for k, n := range x.Codes {
		addCount(&b.Codes, k, n, 500)
	}
	for i, n := range x.Delays {
		b.Delays[i] += n
	}
	for i, n := range x.Registers {
		b.Registers[i] = max(b.Registers[i], n)
	}
}
func (b *trafficBucket) summary() totals {
	r := b.totals
	if r.Requests == 0 {
		return r
	}
	var n int64
	for i, v := range b.Delays {
		n += v
		if n*100 >= r.Requests*95 {
			r.P95 = 1 << i
			break
		}
	}
	const m = 1024.0
	var sum, empty float64
	for _, v := range b.Registers {
		sum += math.Ldexp(1, -int(v))
		if v == 0 {
			empty++
		}
	}
	estimate := 0.7213 / (1 + 1.079/m) * m * m / sum
	if estimate < 2.5*m && empty > 0 {
		estimate = m * math.Log(m/empty)
	}
	r.Visitors = int64(math.Round(estimate))
	return r
}

func (m *manager) consumeTraffic(path string) error {
	name := filepath.Base(path)
	var cur logCursor
	err := m.db.QueryRow("SELECT offset,discard FROM traffic_position WHERE file=?", name).Scan(&cur.Offset, &cur.Discard)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if cur.Offset > info.Size() {
		cur = logCursor{}
	}
	if _, err = f.Seek(cur.Offset, 0); err != nil {
		return err
	}
	for cur.Offset < info.Size() {
		samples, next, skipped, err := readAccessBatch(f, cur, 0, [32]byte{})
		if err != nil {
			return err
		}
		if next == cur {
			// The single writer appends only complete JSON lines. Discard a torn
			// last line after a crash before accepting further appends.
			return os.Truncate(path, cur.Offset)
		}
		grouped := map[bucketID][]accessSample{}
		for _, s := range samples {
			id := bucketID{s.Second / 3600 * 3600, s.Domain, s.Port}
			grouped[id] = append(grouped[id], s)
		}
		err = transaction(m.db, func(tx *sql.Tx) error {
			for id, rows := range grouped {
				var b trafficBucket
				var data []byte
				e := tx.QueryRow("SELECT data FROM traffic_hours WHERE hour=? AND domain=? AND port=?", id.Hour, id.Domain, id.Port).Scan(&data)
				if e == nil {
					if e = json.Unmarshal(data, &b); e != nil {
						return e
					}
				} else if !errors.Is(e, sql.ErrNoRows) {
					return e
				}
				for _, s := range rows {
					b.add(s)
				}
				data, e = json.Marshal(b)
				if e != nil {
					return e
				}
				if _, e = tx.Exec("INSERT OR REPLACE INTO traffic_hours VALUES(?,?,?,?)", id.Hour, id.Domain, id.Port, data); e != nil {
					return e
				}
			}
			_, e := tx.Exec("INSERT OR REPLACE INTO traffic_position VALUES(?,?,?)", name, next.Offset, next.Discard)
			return e
		})
		if err != nil {
			return err
		}
		m.traffic.dropped.Add(uint64(skipped))
		cur = next
		if _, err = f.Seek(cur.Offset, 0); err != nil {
			return err
		}
	}
	return nil
}

func archiveTraffic(path string) error {
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	dst, err := os.CreateTemp(filepath.Dir(path), ".compress-*")
	if err != nil {
		src.Close()
		return err
	}
	tmp := dst.Name()
	defer os.Remove(tmp)
	z, _ := gzip.NewWriterLevel(dst, gzip.BestSpeed)
	_, copyErr := io.Copy(z, src)
	err = errors.Join(copyErr, z.Close(), dst.Close(), src.Close())
	if err != nil {
		return err
	}
	if err = os.Rename(tmp, path+".gz"); err != nil {
		return err
	}
	return os.Remove(path)
}

const logNameFormat = "20060102-150405.000000000"

// ReadDir returns names in chronological order. Only operate on this
// application's segments, never follow links or glob a user data path.
func (m *manager) trafficFiles(archives bool) ([]string, error) {
	dir := m.logDir()
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("invalid log directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() {
			continue
		}
		if archives && strings.HasPrefix(name, ".compress-") {
			files = append(files, filepath.Join(dir, name))
			continue
		}
		if archives {
			name = strings.TrimSuffix(name, ".gz")
		}
		if !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		if _, err := time.Parse(logNameFormat, strings.TrimSuffix(name, ".jsonl")); err == nil {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	return files, nil
}

// Single background writer. Only archive files whose final cursor and
// aggregate values have committed together. Never replay compressed files.
func (m *manager) persistTraffic(data []byte, opt trafficOptions) error {
	dir := m.logDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	files, err := m.trafficFiles(false)
	if err != nil {
		return err
	}
	var active string
	rotated := false
	for _, path := range files {
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if info.Size()+int64(len(data)) > 1<<20 || !strings.HasPrefix(filepath.Base(path), time.Now().UTC().Format("20060102")) || active != "" {
			if err = m.consumeTraffic(path); err != nil {
				return err
			}
			if err = archiveTraffic(path); err != nil {
				return err
			}
			if _, err = m.db.Exec("DELETE FROM traffic_position WHERE file=?", filepath.Base(path)); err != nil {
				return err
			}
			rotated = true
		} else {
			active = path
		}
	}
	if active == "" && len(data) > 0 {
		active = filepath.Join(dir, time.Now().UTC().Format(logNameFormat)+".jsonl")
	}
	if active != "" {
		if len(data) > 0 {
			// Recover a previously interrupted batch before appending.
			if len(files) > 0 && !rotated {
				if err = m.consumeTraffic(active); err != nil {
					return err
				}
			}
			f, err := os.OpenFile(active, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				return err
			}
			_, e := f.Write(data)
			if err = errors.Join(e, f.Sync(), f.Close()); err != nil {
				return err
			}
			m.traffic.size.Add(int64(len(data)))
		}
		if err = m.consumeTraffic(active); err != nil {
			return err
		}
	}
	if rotated || m.traffic.size.Load() > int64(opt.MB)<<20 {
		return m.cleanTraffic(opt)
	}
	return nil
}

func (m *manager) cleanTraffic(o trafficOptions) error {
	cutoff := time.Now().Add(-time.Duration(o.Days) * 24 * time.Hour)
	if _, err := m.db.Exec("DELETE FROM traffic_hours WHERE hour<?", cutoff.Unix()/3600*3600); err != nil {
		return err
	}
	files, err := m.trafficFiles(true)
	if err != nil {
		return err
	}
	var size int64
	for i := len(files) - 1; i >= 0; i-- {
		p := files[i]
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if info.ModTime().Before(cutoff) || size+info.Size() > int64(o.MB)<<20 || strings.HasPrefix(filepath.Base(p), ".compress-") {
			if err = os.Remove(p); err != nil {
				return err
			}
			if _, err = m.db.Exec("DELETE FROM traffic_position WHERE file=?", filepath.Base(p)); err != nil {
				return err
			}
		} else {
			size += info.Size()
		}
	}
	m.traffic.size.Store(size)
	return nil
}

func (m *manager) getTraffic(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	opt := m.traffic.Options
	m.mu.Unlock()
	result := map[string]any{"options": opt, "dropped": m.traffic.dropped.Load(), "fault": m.traffic.fault.Load(), "size": m.traffic.size.Load()}
	if !opt.Enabled {
		jsonResponse(w, 200, result)
		return
	}
	q := r.URL.Query()
	hours, _ := strconv.Atoi(q.Get("hours"))
	if hours != 168 && hours != 720 {
		hours = 24
	}
	start, end, step := trafficWindow(time.Now(), hours)
	query := "SELECT hour,domain,data FROM traffic_hours WHERE hour>=? AND hour<?"
	args := []any{start, end}
	for _, field := range []string{"domain", "port"} {
		if q.Get(field) != "" {
			query += " AND " + field + "=?"
			args = append(args, q.Get(field))
		}
	}
	rows, err := m.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		fail(w, 500, "统计查询失败")
		return
	}
	defer rows.Close()
	var all trafficBucket
	points := make([]trafficBucket, (end-start)/step)
	domains := counts{}
	paths := counts{}
	for rows.Next() {
		var hour int64
		var domain string
		var data []byte
		var b trafficBucket
		if rows.Scan(&hour, &domain, &data) != nil || json.Unmarshal(data, &b) != nil {
			fail(w, 500, "统计数据异常")
			return
		}
		all.merge(&b)
		points[(hour-start)/step].merge(&b)
		if trafficDomainValid(domain) {
			domains[trafficDomainLabel(domain)] += b.Requests
			for path, count := range b.Paths {
				method, name, ok := strings.Cut(path, " ")
				if !trafficMethodValid(method) || !ok || !trafficPathValid(name) {
					continue
				}
				addCount(&paths, trafficDomainLabel(domain)+" · "+path, count, 256)
			}
		}
	}
	if rows.Err() != nil {
		fail(w, 500, "统计查询中断")
		return
	}
	series := make([]totals, len(points))
	for i := range points {
		series[i] = points[i].summary()
	}
	result["start"] = start
	result["step"] = step
	result["series"] = series
	result["summary"] = all.summary()
	result["security"] = map[string]any{
		"known": all.SecurityKnown, "blocked": all.SecurityBlocked, "activeBannedIPs": activeBanIPCount(),
	}
	result["countries"] = all.Countries
	result["cities"] = all.Cities
	result["networks"] = all.Networks
	result["codes"] = all.Codes
	result["domains"] = topTrafficCounts(domains)
	result["paths"] = topTrafficCounts(paths)
	result["sources"] = all.Sources
	jsonResponse(w, 200, result)
}

func trafficWindow(now time.Time, hours int) (start, end, step int64) {
	step = 3600
	if hours > 24 {
		step *= 24
	}
	end = now.Unix()/step*step + step
	return end - int64(hours)*3600, end, step
}

func trafficDomainValid(domain string) bool {
	if strings.HasPrefix(domain, "*.") {
		return domainValid(strings.TrimPrefix(domain, "*."))
	}
	return domainValid(domain)
}

func trafficDomainLabel(domain string) string {
	if strings.HasPrefix(domain, "*.") {
		return domain + "（泛域名汇总）"
	}
	return domain
}

func topTrafficCounts(values counts) counts {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		if values[names[i]] != values[names[j]] {
			return values[names[i]] > values[names[j]]
		}
		return names[i] < names[j]
	})
	result := counts{}
	for _, name := range names[:min(10, len(names))] {
		result[name] = values[name]
	}
	return result
}
