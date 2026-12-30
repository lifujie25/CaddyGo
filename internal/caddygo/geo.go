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

type geoLocation struct{ Country, City, ASN string }
type geoStatus struct {
	Mode, Version, Error        string
	Bytes, Total, Size, Updated int64
	Busy                        bool
}
type geoSlot struct {
	geoStatus
	reader *mmdb.Reader
	cancel context.CancelFunc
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
func (m *manager) initGeo() {
	g := &m.geo
	g.cache = map[netip.Addr]geoLocation{}
	g.slots = map[string]*geoSlot{}
	for _, kind := range geoKinds {
		s := &geoSlot{}
		g.slots[kind] = s
		s.Mode = "off"
		raw, err := os.ReadFile(filepath.Join(m.geoDir(), kind+".mode"))
		if err == nil && (string(raw) == "local" || string(raw) == "auto") {
			s.Mode = string(raw)
		}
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
		return
	}
	s.Size = info.Size()
	s.Updated = info.ModTime().Unix()
	s.Version = db.Metadata.DatabaseType + " · " + db.Metadata.BuildTime().UTC().Format("2006-01-02")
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
						s.Error = "旧版已清理，请更新数据库"
					} else {
						s.Error = "过期库清理失败"
					}
				}
			}
			if s.Mode == "auto" && !s.Busy {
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
		result[kind] = s.geoStatus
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
	if !slices.Contains(geoKinds, in.Kind) || !slices.Contains([]string{"off", "local", "auto"}, in.Mode) || (in.Clean && in.Mode != "off") {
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
	g.closeReader(s)
	s.Mode = in.Mode
	s.Error = ""
	if in.Clean {
		if err := os.Remove(m.geoPath(in.Kind)); err != nil && !os.IsNotExist(err) {
			fail(w, 500, "已关闭，文件清理失败")
			return
		}
		s.Size = 0
		s.Updated = 0
		s.Version = ""
	} else if s.Mode != "off" {
		m.openGeo(in.Kind, s)
	}
	if s.Mode == "auto" {
		m.startGeo(in.Kind, s)
	}
	jsonResponse(w, 200, s.geoStatus)
}

func (m *manager) startGeo(kind string, s *geoSlot) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	s.cancel = cancel
	s.Busy = true
	s.Error = ""
	s.Bytes = 0
	s.Total = 0
	g := &m.geo
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		defer cancel()
		err := m.downloadGeo(ctx, kind, s)
		g.mu.Lock()
		defer g.mu.Unlock()
		s.Busy = false
		s.cancel = nil
		if err != nil && s.Mode != "off" {
			s.Error = "官方更新失败，请检查凭据、网络、磁盘或数据库版本"
		}
	}()
}

type geoProgress struct {
	io.Reader
	g *geoState
	s *geoSlot
}

func (p geoProgress) Read(buf []byte) (int, error) {
	n, e := p.Reader.Read(buf)
	p.g.mu.Lock()
	p.s.Bytes += int64(n)
	p.g.mu.Unlock()
	return n, e
}
func (m *manager) downloadGeo(ctx context.Context, kind string, s *geoSlot) error {
	id, key := configValue("MAXMIND_ACCOUNT_ID"), configValue("MAXMIND_LICENSE_KEY")
	if id == "" || key == "" {
		return errors.New("missing credentials")
	}
	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 3 || req.URL.Scheme != "https" || req.URL.Hostname() != "mm-prod-geoip-databases.a2649acb697e2c09b632799562c076f2.r2.cloudflarestorage.com" {
			return errors.New("unexpected download location")
		}
		req.Header.Del("Authorization")
		return nil
	}}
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
		s.Total = resp.ContentLength
		m.geo.mu.Unlock()
		z, err := gzip.NewReader(geoProgress{io.LimitReader(resp.Body, geoMax), &m.geo, s})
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
				return m.installGeo(ctx, kind, s, tr, "auto")
			}
		}
	}
	return nil
}
func (m *manager) installGeo(ctx context.Context, kind string, s *geoSlot, src io.Reader, mode string) error {
	f, err := os.CreateTemp(m.geoDir(), ".mmdb-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	n, err := io.Copy(f, io.LimitReader(src, geoMax+1))
	if errors.Join(err, f.Sync(), f.Close()) != nil || n > geoMax || n == 0 {
		return errors.New("invalid database size")
	}
	db, err := mmdb.Open(f.Name())
	if err != nil {
		return err
	}
	name := db.Metadata.DatabaseType
	build := db.Metadata.BuildTime()
	valid := name == "GeoLite2-"+kind || mode == "local" && name == "GeoIP2-"+kind
	if !valid || build.After(time.Now().Add(time.Hour)) || strings.HasPrefix(name, "GeoLite2-") && time.Since(build) > 29*24*time.Hour || db.Verify() != nil {
		db.Close()
		return errors.New("invalid database")
	}
	db.Close()
	g := &m.geo
	g.mu.Lock()
	defer g.mu.Unlock()
	if ctx.Err() != nil || s.Mode != mode || g.closing {
		return errors.New("cancelled")
	}
	if err = os.Rename(f.Name(), m.geoPath(kind)); err != nil {
		return err
	}
	g.closeReader(s)
	m.openGeo(kind, s)
	if s.reader == nil {
		return errors.New("open failed")
	}
	s.Error = ""
	return nil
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
	s.Busy = true
	s.cancel = cancel
	s.Total = r.ContentLength
	s.Bytes = 0
	g.mu.Unlock()
	err := m.installGeo(ctx, kind, s, geoProgress{r.Body, g, s}, "local")
	g.mu.Lock()
	defer g.mu.Unlock()
	s.Busy = false
	s.cancel = nil
	if err != nil {
		if s.Mode != "off" {
			s.Error = "校验失败，请核对类型、版本、文件完整性和容量"
		}
		fail(w, 400, "无法安装该 MMDB")
		return
	}
	jsonResponse(w, 200, s.geoStatus)
}
