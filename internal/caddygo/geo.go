package caddygo

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	mmdb "github.com/oschwald/maxminddb-golang/v2"
)

var geoKinds = []string{"Country", "ASN", "City"}

const geoMax = 192 << 20
const geoDBIPCompressedMax = 96 << 20

// geoHTTPClient is only overridden by tests to inject a controlled transport.
var geoHTTPClient *http.Client

type geoLocation struct{ Country, City, ASN string }
type geoStatus struct {
	Mode, Source, State, Version, Error string
	Bytes, Total, Size, Updated         int64
	Busy                                bool
}
type geoSlot struct {
	geoStatus
	reader    *mmdb.Reader
	cancel    context.CancelFunc
	dbipMonth string
	task      uint64
}
type geoState struct {
	mu      sync.Mutex
	slots   map[string]*geoSlot
	cache   map[netip.Addr]geoLocation
	wg      sync.WaitGroup
	closing bool
}

func (m *manager) geoDir() string             { return filepath.Join(m.data, "geoip") }
func (m *manager) geoPath(kind string) string { return filepath.Join(m.geoDir(), kind+".mmdb") }
func (g *geoState) closeReader(s *geoSlot) {
	if s.reader != nil {
		s.reader.Close()
		s.reader = nil
	}
	clear(g.cache)
}
func geoValidMode(mode string) bool {
	return slices.Contains([]string{"off", "local", "auto", "dbip"}, mode)
}

const geoDBIPOfficialASNType = "DBIP-ASN-Lite (compat=GeoLite2-ASN)"

func geoAllowedDatabaseType(kind, mode, databaseType string) bool {
	dbipType := "DBIP-" + kind + "-Lite"
	if kind == "ASN" && databaseType == geoDBIPOfficialASNType {
		dbipType = databaseType
	}
	switch mode {
	case "dbip":
		return databaseType == dbipType
	case "auto":
		return databaseType == "GeoLite2-"+kind
	case "local":
		return databaseType == "GeoLite2-"+kind || databaseType == "GeoIP2-"+kind || databaseType == dbipType
	default:
		return true
	}
}
func geoDatabaseSource(mode, databaseType string) string {
	source := "MaxMind"
	if strings.HasPrefix(databaseType, "DBIP-") {
		source = "DB-IP Lite"
	}
	if mode == "local" {
		return "本地上传 · " + source
	}
	return source
}
func (s *geoSlot) status() geoStatus {
	st := s.geoStatus
	if st.Source == "" {
		switch st.Mode {
		case "dbip":
			st.Source = "DB-IP Lite"
		case "auto":
			st.Source = "MaxMind GeoLite2"
		case "local":
			st.Source = "本地 MMDB"
		}
	}
	switch {
	case st.Busy:
		st.State = "下载中"
	case st.Size > 0 && st.Error != "":
		st.State = "更新失败，保留旧库"
	case st.Size > 0:
		st.State = "已成功"
	case strings.HasPrefix(st.Error, "旧版已清理"):
		st.State = "已过期清理"
	case st.Error != "":
		st.State = "更新失败"
	default:
		st.State = "未下载"
	}
	return st
}
func (m *manager) initGeo() {
	g := &m.geo
	g.cache = map[netip.Addr]geoLocation{}
	g.slots = map[string]*geoSlot{}
	for _, kind := range geoKinds {
		s := &geoSlot{}
		g.slots[kind] = s
		s.Mode = "off"
		raw, err := os.ReadFile(filepath.Join(m.geoDir(), kind+".mode"))
		if err == nil && geoValidMode(string(raw)) {
			s.Mode = string(raw)
		}
		s.dbipMonth = m.readDBIPMonth(kind)
		m.openGeo(kind, s)
	}
}
func (m *manager) openGeo(kind string, s *geoSlot) {
	p := m.geoPath(kind)
	info, err := os.Lstat(p)
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	db, err := mmdb.Open(p)
	if err != nil {
		s.Error = "无法打开数据库"
		s.Source = ""
		return
	}
	name := db.Metadata.DatabaseType
	if !geoAllowedDatabaseType(kind, s.Mode, name) {
		db.Close()
		s.Error = "数据库类型与当前模式不匹配"
		s.Source = ""
		return
	}
	s.Size = info.Size()
	s.Updated = info.ModTime().Unix()
	s.Source = geoDatabaseSource(s.Mode, name)
	build := db.Metadata.BuildTime().UTC()
	if strings.HasPrefix(name, "DBIP-") {
		month := build.Format("2006-01")
		if saved := m.readDBIPMonth(kind); geoValidMonth(saved) {
			month = saved
		}
		s.dbipMonth = month
		s.Version = name + " · " + month
	} else {
		s.Version = name + " · " + build.Format("2006-01-02")
	}
	if s.Mode != "off" {
		s.reader = db
	} else {
		db.Close()
	}
}
func (m *manager) geoLoop(ctx context.Context) {
	g := &m.geo
	tick := time.NewTicker(6 * time.Hour)
	defer tick.Stop()
	for {
		g.mu.Lock()
		for _, kind := range geoKinds {
			s := g.slots[kind]
			// Expire even a disabled GeoLite file. A build-based cutoff is more
			// conservative than the deadline measured from the next release.
			if strings.HasPrefix(s.Version, "GeoLite2-") {
				_, date, _ := strings.Cut(s.Version, " · ")
				build, err := time.Parse("2006-01-02", date)
				if err == nil && time.Since(build) >= 29*24*time.Hour {
					g.closeReader(s)
					if err = os.Remove(m.geoPath(kind)); err == nil || os.IsNotExist(err) {
						s.Version = ""
						s.Size = 0
						s.Updated = 0
						s.Source = ""
						s.Error = "旧版已清理，请更新数据库"
					} else {
						s.Error = "过期库清理失败"
					}
				}
			}
			if (s.Mode == "auto" || s.Mode == "dbip" && m.dbipNeedsUpdate(kind, s)) && !s.Busy {
				m.startGeo(kind, s)
			}
		}
		g.mu.Unlock()
		select {
		case <-ctx.Done():
			g.mu.Lock()
			g.closing = true
			for _, s := range g.slots {
				if s.cancel != nil {
					s.cancel()
				}
				g.closeReader(s)
			}
			g.mu.Unlock()
			g.wg.Wait()
			return
		case <-tick.C:
		}
	}
}
func (g *geoState) lookup(ip netip.Addr) geoLocation {
	var loc geoLocation
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return loc
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if cached, ok := g.cache[ip]; ok {
		return cached
	}
	active := false
	for _, kind := range geoKinds {
		s := g.slots[kind]
		if s == nil || s.reader == nil || s.Mode == "off" {
			continue
		}
		active = true
		result := s.reader.Lookup(ip)
		switch kind {
		case "Country":
			_ = result.DecodePath(&loc.Country, "country", "iso_code")
		case "City":
			if loc.Country == "" {
				_ = result.DecodePath(&loc.Country, "country", "iso_code")
			}
			if result.DecodePath(&loc.City, "city", "names", "zh-CN") != nil || loc.City == "" {
				_ = result.DecodePath(&loc.City, "city", "names", "en")
			}
		case "ASN":
			var number uint
			if result.DecodePath(&number, "autonomous_system_number") == nil && number != 0 {
				loc.ASN = fmt.Sprintf("AS%d", number)
			}
		}
	}
	if active {
		if len(g.cache) >= 4096 {
			clear(g.cache)
		}
		g.cache[ip] = loc
	}
	return loc
}
func (m *manager) geoInfo(w http.ResponseWriter, r *http.Request) {
	g := &m.geo
	g.mu.Lock()
	defer g.mu.Unlock()
	result := map[string]geoStatus{}
	for kind, s := range g.slots {
		result[kind] = s.status()
	}
	jsonResponse(w, 200, result)
}
func (m *manager) geoSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind, Mode string
		Clean      bool
	}
	if !body(w, r, &in) {
		return
	}
	if !slices.Contains(geoKinds, in.Kind) || !geoValidMode(in.Mode) || (in.Clean && in.Mode != "off") {
		fail(w, 400, "无效的数据库选项")
		return
	}
	if in.Mode == "auto" && (configValue("MAXMIND_ACCOUNT_ID") == "" || configValue("MAXMIND_LICENSE_KEY") == "") {
		fail(w, 400, "请在服务端配置 MaxMind 账号 ID 和许可密钥")
		return
	}
	g := &m.geo
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.slots[in.Kind]
	if g.closing || s.Busy && in.Mode != "off" {
		fail(w, 409, "任务进行中")
		return
	}
	if err := os.MkdirAll(m.geoDir(), 0700); err != nil {
		fail(w, 500, "无法创建目录")
		return
	}
	tmp, err := os.CreateTemp(m.geoDir(), ".mode-*")
	if err != nil {
		fail(w, 500, "无法保存设置")
		return
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(in.Mode)
	if errors.Join(err, tmp.Close()) != nil || os.Rename(tmp.Name(), filepath.Join(m.geoDir(), in.Kind+".mode")) != nil {
		fail(w, 500, "保存设置失败")
		return
	}
	if s.cancel != nil {
		s.cancel()
	}
	s.task++
	s.Busy = false
	s.cancel = nil
	g.closeReader(s)
	s.Mode = in.Mode
	s.Error = ""
	s.Source = ""
	if in.Clean {
		err := os.Remove(m.geoPath(in.Kind))
		if err != nil && !os.IsNotExist(err) {
			fail(w, 500, "已关闭，文件清理失败")
			return
		}
		if err = os.Remove(m.geoDBIPMonthPath(in.Kind)); err != nil && !os.IsNotExist(err) {
			fail(w, 500, "已关闭，文件清理失败")
			return
		}
		s.Size = 0
		s.Updated = 0
		s.Version = ""
		s.Source = ""
		s.dbipMonth = ""
	} else if s.Mode != "off" {
		m.openGeo(in.Kind, s)
	}
	if s.Mode == "auto" || s.Mode == "dbip" {
		m.startGeo(in.Kind, s)
	}
	jsonResponse(w, 200, s.status())
}

func (m *manager) startGeo(kind string, s *geoSlot) {
	g := &m.geo
	if s.Busy || g.closing {
		return
	}
	if s.Mode == "dbip" && !m.dbipNeedsUpdate(kind, s) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	s.cancel = cancel
	s.task++
	task := s.task
	mode := s.Mode
	s.Busy = true
	s.Error = ""
	s.Bytes = 0
	s.Total = 0
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		defer cancel()
		var err error
		if mode == "dbip" {
			err = m.downloadDBIPForTask(ctx, kind, s, task)
		} else {
			err = m.downloadGeoForTask(ctx, kind, s, task)
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		if s.task != task {
			return
		}
		s.Busy = false
		s.cancel = nil
		if err != nil && s.Mode == mode {
			if mode == "dbip" {
				s.Error = "DB-IP 更新失败，请检查网络或稍后重试"
				if s.reader != nil {
					s.Error += "，已保留旧库"
				}
			} else {
				s.Error = "官方更新失败，请检查凭据、网络、磁盘或数据库版本"
			}
		}
	}()
}

type geoProgress struct {
	io.Reader
	g    *geoState
	s    *geoSlot
	task uint64
}

func (p geoProgress) Read(buf []byte) (int, error) {
	n, e := p.Reader.Read(buf)
	p.g.mu.Lock()
	if p.s.task == p.task {
		p.s.Bytes += int64(n)
	}
	p.g.mu.Unlock()
	return n, e
}

func (m *manager) currentGeoTask(s *geoSlot) uint64 {
	m.geo.mu.Lock()
	defer m.geo.mu.Unlock()
	return s.task
}

func geoTaskCurrent(s *geoSlot, task uint64, mode string) bool {
	return s != nil && s.task == task && s.Mode == mode
}

func (m *manager) downloadGeo(ctx context.Context, kind string, s *geoSlot) error {
	return m.downloadGeoForTask(ctx, kind, s, m.currentGeoTask(s))
}

func (m *manager) downloadGeoForTask(ctx context.Context, kind string, s *geoSlot, task uint64) error {
	id, key := configValue("MAXMIND_ACCOUNT_ID"), configValue("MAXMIND_LICENSE_KEY")
	if id == "" || key == "" {
		return errors.New("missing credentials")
	}
	var client *http.Client
	if geoHTTPClient != nil {
		client = geoHTTPClient
	} else {
		client = &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > 3 || req.URL.Scheme != "https" || req.URL.Hostname() != "mm-prod-geoip-databases.a2649acb697e2c09b632799562c076f2.r2.cloudflarestorage.com" {
				return errors.New("unexpected download location")
			}
			req.Header.Del("Authorization")
			return nil
		}}
	}
	endpoint := "https://download.maxmind.com/geoip/databases/GeoLite2-" + kind + "/download?suffix=tar.gz"
	for _, method := range []string{"HEAD", "GET"} {
		req, err := http.NewRequestWithContext(ctx, method, endpoint, nil)
		if err != nil {
			return err
		}
		req.SetBasicAuth(id, key)
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		if resp.StatusCode != 200 || resp.ContentLength > geoMax {
			resp.Body.Close()
			return errors.New("download rejected")
		}
		if method == "HEAD" {
			resp.Body.Close()
			modified, err := http.ParseTime(resp.Header.Get("Last-Modified"))
			m.geo.mu.Lock()
			current := err == nil && s.reader != nil && s.reader.Metadata.DatabaseType == "GeoLite2-"+kind && s.reader.Metadata.BuildTime().Unix()/86400 >= modified.Unix()/86400
			m.geo.mu.Unlock()
			if current {
				return nil
			}
			continue
		}
		defer resp.Body.Close()
		m.geo.mu.Lock()
		if geoTaskCurrent(s, task, "auto") {
			s.Total = resp.ContentLength
		}
		m.geo.mu.Unlock()
		z, err := gzip.NewReader(geoProgress{Reader: io.LimitReader(resp.Body, geoMax), g: &m.geo, s: s, task: task})
		if err != nil {
			return err
		}
		defer z.Close()
		tr := tar.NewReader(io.LimitReader(z, geoMax+1<<20))
		for {
			h, err := tr.Next()
			if err != nil {
				return err
			}
			if h.Typeflag == tar.TypeReg && filepath.Base(h.Name) == "GeoLite2-"+kind+".mmdb" {
				return m.installGeoForTask(ctx, kind, s, tr, "auto", task)
			}
		}
	}
	return nil
}
func (m *manager) installGeo(ctx context.Context, kind string, s *geoSlot, src io.Reader, mode string) error {
	return m.installGeoForTask(ctx, kind, s, src, mode, m.currentGeoTask(s))
}

func (m *manager) installGeoForTask(ctx context.Context, kind string, s *geoSlot, src io.Reader, mode string, task uint64) error {
	g := &m.geo
	g.mu.Lock()
	current := geoTaskCurrent(s, task, mode) && !g.closing
	g.mu.Unlock()
	if !current {
		return errors.New("cancelled")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(m.geoDir(), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(m.geoDir(), ".mmdb-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	n, err := io.Copy(f, geoContextReader{ctx, io.LimitReader(src, geoMax+1)})
	if errors.Join(err, f.Sync(), f.Close()) != nil || n > geoMax || n == 0 {
		return errors.New("invalid database size")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	db, err := mmdb.Open(f.Name())
	if err != nil {
		return err
	}
	g.mu.Lock()
	var oldBuild time.Time
	if s.reader != nil && strings.HasPrefix(s.reader.Metadata.DatabaseType, "DBIP-") {
		oldBuild = s.reader.Metadata.BuildTime()
	}
	g.mu.Unlock()
	if err = geoValidateDatabase(db, kind, mode, oldBuild); err != nil {
		db.Close()
		return err
	}
	db.Close()
	g.mu.Lock()
	defer g.mu.Unlock()
	if ctx.Err() != nil || !geoTaskCurrent(s, task, mode) || g.closing {
		return errors.New("cancelled")
	}
	// Close the mmap reader before replacing the file so Windows releases its handle.
	g.closeReader(s)
	if err = os.Rename(f.Name(), m.geoPath(kind)); err != nil {
		m.openGeo(kind, s)
		return err
	}
	m.openGeo(kind, s)
	if s.reader == nil {
		return errors.New("open failed")
	}
	s.Error = ""
	return nil
}

type geoContextReader struct {
	ctx context.Context
	io.Reader
}

func (r geoContextReader) Read(buf []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(buf)
}

func geoValidateDatabase(db *mmdb.Reader, kind, mode string, oldBuild time.Time) error {
	name := db.Metadata.DatabaseType
	if !geoAllowedDatabaseType(kind, mode, name) {
		return errors.New("invalid database type")
	}
	build := db.Metadata.BuildTime()
	if build.After(time.Now().Add(time.Hour)) {
		return errors.New("invalid build time")
	}
	if strings.HasPrefix(name, "DBIP-") {
		if build.Before(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)) || !oldBuild.IsZero() && build.Before(oldBuild) {
			return errors.New("invalid build time")
		}
	} else if strings.HasPrefix(name, "GeoLite2-") && time.Since(build) > 29*24*time.Hour {
		return errors.New("expired database")
	}
	if db.Verify() != nil || !geoProbeSchema(db, kind) {
		return errors.New("invalid database")
	}
	return nil
}

func geoProbeSchema(db *mmdb.Reader, kind string) bool {
	count := 0
	for result := range db.Networks() {
		count++
		if count > 256 {
			break
		}
		switch kind {
		case "Country":
			var code string
			if result.DecodePath(&code, "country", "iso_code") == nil && code != "" {
				return true
			}
		case "City":
			var name string
			if result.DecodePath(&name, "city", "names", "en") == nil && name != "" ||
				result.DecodePath(&name, "city", "names", "zh-CN") == nil && name != "" {
				return true
			}
		case "ASN":
			var number uint
			if result.DecodePath(&number, "autonomous_system_number") == nil && number != 0 {
				return true
			}
		}
	}
	return false
}

func (m *manager) uploadGeo(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	g := &m.geo
	g.mu.Lock()
	s := g.slots[kind]
	if s == nil || s.Mode != "local" || s.Busy || g.closing {
		g.mu.Unlock()
		fail(w, 409, "请先开启对应数据库的本地上传模式")
		return
	}
	if r.ContentLength > geoMax {
		g.mu.Unlock()
		fail(w, 413, "MMDB 超过 192 MiB")
		return
	}
	// The panel normally has a short read deadline. Allow large authenticated
	// MMDB uploads without changing the timeout for other endpoints.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(5 * time.Minute))
	_ = rc.SetWriteDeadline(time.Now().Add(6 * time.Minute))
	ctx, cancel := context.WithCancel(r.Context())
	stop := context.AfterFunc(ctx, func() { r.Body.Close() })
	defer cancel()
	defer stop()
	s.task++
	task := s.task
	s.Busy = true
	s.cancel = cancel
	s.Total = r.ContentLength
	s.Bytes = 0
	g.mu.Unlock()
	err := m.installGeoForTask(ctx, kind, s, geoProgress{Reader: r.Body, g: g, s: s, task: task}, "local", task)
	g.mu.Lock()
	defer g.mu.Unlock()
	if s.task == task {
		s.Busy = false
		s.cancel = nil
	}
	if err != nil {
		if s.task == task && s.Mode != "off" {
			s.Error = "校验失败，请核对类型、版本、文件完整性和容量"
		}
		fail(w, 400, "无法安装该 MMDB")
		return
	}
	jsonResponse(w, 200, s.status())
}
