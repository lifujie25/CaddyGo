package caddygo

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	_ "github.com/caddyserver/caddy/v2/modules/caddyhttp/logging"
	_ "github.com/caddyserver/caddy/v2/modules/logging"
)

const trafficSchema = `
CREATE TABLE traffic_config(id INTEGER PRIMARY KEY,options TEXT NOT NULL,secret BLOB NOT NULL);
CREATE TABLE traffic_position(file TEXT PRIMARY KEY,offset INTEGER NOT NULL,discard INTEGER NOT NULL);
CREATE TABLE traffic_hours(hour INTEGER,domain TEXT,port INTEGER,data BLOB NOT NULL,PRIMARY KEY(hour,domain,port));
PRAGMA user_version=7;`

type trafficOptions struct {
	Enabled bool     `json:"enabled"`
	Sites   []string `json:"sites"`
	Days    int      `json:"days"`
	MB      int      `json:"mb"`
}

func (o trafficOptions) matches(s site) bool {
	return o.Enabled && (len(o.Sites) == 0 || slices.Contains(o.Sites, s.ID))
}

type trafficState struct {
	Options trafficOptions
	key     [32]byte
	dropped atomic.Uint64
	fault   atomic.Bool
	size    atomic.Int64
	wake    chan struct{}
	logs    trafficLogState
}

func (m *manager) loadTraffic() error {
	t := &m.traffic
	t.wake = make(chan struct{}, 1)
	var options, secret []byte
	err := m.db.QueryRow("SELECT options,secret FROM traffic_config WHERE id=1").Scan(&options, &secret)
	if errors.Is(err, sql.ErrNoRows) {
		t.Options = trafficOptions{Days: 7, MB: 64}
		_, err = rand.Read(t.key[:])
		return err
	}
	if err != nil {
		return err
	}
	if len(secret) != 32 || json.Unmarshal(options, &t.Options) != nil || !t.Options.valid() {
		return errors.New("访问统计配置无效")
	}
	copy(t.key[:], secret)
	return nil
}
func (o trafficOptions) valid() bool {
	return o.Days >= 1 && o.Days <= 90 && o.MB >= 4 && o.MB <= 4096 && len(o.Sites) <= 500
}
func (m *manager) setTraffic(w http.ResponseWriter, r *http.Request) {
	var opt trafficOptions
	if !body(w, r, &opt) {
		return
	}
	if !opt.valid() {
		fail(w, 400, "保留 1–90 天，容量 4–4096 MiB")
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range opt.Sites {
		if !slices.ContainsFunc(m.sites, func(s site) bool { return s.ID == id }) {
			fail(w, 400, "站点不存在，请刷新")
			return
		}
	}
	if opt.Enabled {
		if m.skip {
			fail(w, 400, "未运行内置引擎")
			return
		}
		if err := os.MkdirAll(m.logDir(), 0700); err != nil {
			fail(w, 500, "无法创建日志目录")
			return
		}
	}
	old := m.traffic.Options
	m.traffic.Options = opt
	if err := m.applyProxyConfig(m.sites, m.listeners, false); err != nil {
		m.traffic.Options = old
		fail(w, 400, err.Error())
		return
	}
	data, _ := json.Marshal(opt)
	if _, err := m.db.Exec("INSERT OR REPLACE INTO traffic_config VALUES(1,?,?)", string(data), m.traffic.key[:]); err != nil {
		m.traffic.Options = old
		if m.applyProxyConfig(m.sites, m.listeners, false) != nil {
			m.markEngineInconsistent()
			fail(w, 500, "统计配置保存失败，代理引擎回滚失败")
			return
		}
		fail(w, 500, "统计配置保存失败")
		return
	}
	wake(m.traffic.wake)
	jsonResponse(w, 200, opt)
}

// One embedded Caddy instance per process. No file, lock or database access
// on the proxy's Write path. A full queue sacrifices metrics, never traffic.
type trafficWriter struct {
	Port   int
	Domain string
}

func init() { caddy.RegisterModule(trafficWriter{}) }
func (trafficWriter) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "caddy.logging.writers.caddygo", New: func() caddy.Module { return new(trafficWriter) }}
}
func (a *trafficWriter) UnmarshalCaddyfile(d *caddyfile.Dispenser) error {
	d.Next()
	var port string
	if !d.AllArgs(&port, &a.Domain) {
		return d.ArgErr()
	}
	n, err := strconv.Atoi(port)
	a.Port = n
	return err
}
func (a trafficWriter) String() string                      { return fmt.Sprintf("caddygo:%s:%d", a.Domain, a.Port) }
func (a trafficWriter) WriterKey() string                   { return a.String() }
func (a trafficWriter) OpenWriter() (io.WriteCloser, error) { return a, nil }
func (trafficWriter) Close() error                          { return nil }

type queuedLog struct {
	trafficWriter
	line []byte
}
type logSink struct {
	q     chan queuedLog
	state *trafficState
}

var currentSink atomic.Pointer[logSink]

func (a trafficWriter) Write(p []byte) (int, error) {
	sink := currentSink.Load()
	if sink != nil {
		if len(p) <= 64<<10 && len(sink.q) < cap(sink.q) {
			select {
			case sink.q <- queuedLog{a, bytes.Clone(p)}:
				return len(p), nil
			default:
			}
		}
		sink.state.dropped.Add(1)
	}
	return len(p), nil
}

const trafficLogDirName = "access-logs"

func (m *manager) logDir() string { return filepath.Join(m.data, trafficLogDirName) }
func (m *manager) trafficLoop(ctx context.Context) {
	t := &m.traffic
	sink := &logSink{q: make(chan queuedLog, 256), state: t}
	currentSink.Store(sink)
	defer currentSink.CompareAndSwap(sink, nil)
	clock := time.NewTicker(3 * time.Second)
	defer clock.Stop()
	var batch bytes.Buffer
	var opts trafficOptions
	var lastClean time.Time
	flush := func() {
		if opts.Enabled {
			err := m.persistTraffic(batch.Bytes(), opts)
			t.fault.Store(err != nil)
		}
		batch.Reset()
		if time.Since(lastClean) >= time.Hour {
			if err := m.cleanTraffic(opts); err != nil {
				t.fault.Store(true)
			}
			lastClean = time.Now()
		}
	}
	refresh := func() {
		// Commit samples collected before the engine was switched off.
		if opts.Enabled && batch.Len() > 0 {
			flush()
		}
		m.mu.Lock()
		opts = t.Options
		m.mu.Unlock()
		lastClean = time.Time{}
		flush()
	}
	refresh()
	for {
		select {
		case <-ctx.Done():
			flush()
			return
		case <-t.wake:
			refresh()
		case <-clock.C:
			if batch.Len() > 0 || t.fault.Load() || time.Since(lastClean) >= time.Hour {
				flush()
			}
		case entry := <-sink.q:
			if !opts.Enabled {
				continue
			}
			sample, ok := parseAccessLine(entry.line, entry.Port, t.key, &m.geo)
			if !ok {
				t.dropped.Add(1)
				continue
			}
			if sample.Domain != entry.Domain && entry.Domain != wildcardForDomain(sample.Domain) {
				t.dropped.Add(1)
				continue
			}
			// Bucket wildcard traffic by the configured site to bound hostile cardinality.
			sample.Domain = entry.Domain
			if err := json.NewEncoder(&batch).Encode(sample); err != nil {
				t.dropped.Add(1)
			}
			if batch.Len() >= 256<<10 {
				flush()
			}
		}
	}
}
