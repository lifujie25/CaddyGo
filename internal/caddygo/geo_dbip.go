package caddygo

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const geoDBIPHost = "download.db-ip.com"

var errDBIPNotPublished = errors.New("DB-IP release not published")

func geoValidMonth(month string) bool {
	if len(month) != 7 || month[4] != '-' {
		return false
	}
	parsed, err := time.Parse("2006-01", month)
	return err == nil && parsed.UTC().Format("2006-01") == month
}

func geoDBIPURL(kind, month string) (string, error) {
	names := map[string]string{"Country": "country", "ASN": "asn", "City": "city"}
	name, ok := names[kind]
	if !ok || !geoValidMonth(month) {
		return "", errors.New("invalid DB-IP download target")
	}
	return "https://" + geoDBIPHost + "/free/dbip-" + name + "-lite-" + month + ".mmdb.gz", nil
}

func (m *manager) geoDBIPMonthPath(kind string) string {
	return filepath.Join(m.geoDir(), kind+".dbip-month")
}

func (m *manager) readDBIPMonth(kind string) string {
	raw, err := os.ReadFile(m.geoDBIPMonthPath(kind))
	if err != nil {
		return ""
	}
	month := strings.TrimSpace(string(raw))
	if geoValidMonth(month) {
		return month
	}
	return ""
}

func (m *manager) writeDBIPMonth(kind, month string) error {
	g := &m.geo
	g.mu.Lock()
	s := g.slots[kind]
	var task uint64
	if s != nil {
		task = s.task
	}
	g.mu.Unlock()
	return m.writeDBIPMonthForTask(kind, month, s, task)
}

func (m *manager) writeDBIPMonthForTask(kind, month string, s *geoSlot, task uint64) error {
	if !geoValidMonth(month) {
		return errors.New("invalid DB-IP month")
	}
	if err := os.MkdirAll(m.geoDir(), 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(m.geoDir(), ".dbip-month-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.WriteString(month); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	g := &m.geo
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closing || s != nil && !geoTaskCurrent(s, task, "dbip") {
		return errors.New("cancelled")
	}
	if err = os.Rename(tmp.Name(), m.geoDBIPMonthPath(kind)); err != nil {
		return err
	}
	if s != nil {
		s.dbipMonth = month
	}
	return nil
}

// dbipInstalledMonth and dbipNeedsUpdate expect the caller to hold m.geo.mu.
func (m *manager) dbipInstalledMonth(kind string, s *geoSlot) string {
	if s == nil || s.Size <= 0 || !geoValidMonth(s.dbipMonth) {
		return ""
	}
	info, err := os.Lstat(m.geoPath(kind))
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return s.dbipMonth
}

func (m *manager) dbipNeedsUpdate(kind string, s *geoSlot) bool {
	installed := m.dbipInstalledMonth(kind, s)
	current := time.Now().UTC().Format("2006-01")
	return installed == "" || installed < current
}

func (m *manager) dbipHTTPClient() *http.Client {
	client := http.DefaultClient
	if geoHTTPClient != nil {
		client = geoHTTPClient
	}
	copyClient := *client
	copyClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return errors.New("unexpected DB-IP redirect")
	}
	return &copyClient
}

func (m *manager) downloadDBIP(ctx context.Context, kind string, s *geoSlot) error {
	return m.downloadDBIPForTask(ctx, kind, s, m.currentGeoTask(s))
}

func (m *manager) downloadDBIPForTask(ctx context.Context, kind string, s *geoSlot, task uint64) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Minute)
	defer cancel()
	now := time.Now().UTC()
	current, previous := geoDBIPDownloadMonths(now)
	months := []string{current, previous}
	m.geo.mu.Lock()
	installed := m.dbipInstalledMonth(kind, s)
	m.geo.mu.Unlock()
	client := m.dbipHTTPClient()
	for index, month := range months {
		if installed != "" && month <= installed {
			continue
		}
		url, err := geoDBIPURL(kind, month)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		if resp.StatusCode == http.StatusNotFound {
			resp.Body.Close()
			if index == 0 {
				continue
			}
			return errDBIPNotPublished
		}
		if resp.StatusCode != http.StatusOK || resp.ContentLength > geoDBIPCompressedMax || resp.Request.URL.String() != url {
			resp.Body.Close()
			return errors.New("DB-IP download rejected")
		}
		m.geo.mu.Lock()
		if geoTaskCurrent(s, task, "dbip") {
			s.Total = resp.ContentLength
			s.Bytes = 0
		}
		m.geo.mu.Unlock()
		err = m.installDBIPGzipForTask(ctx, kind, s, resp.Body, task)
		resp.Body.Close()
		if err != nil {
			return err
		}
		_ = m.writeDBIPMonthForTask(kind, month, s, task)
		return nil
	}
	return nil
}

func geoDBIPDownloadMonths(now time.Time) (string, string) {
	now = now.UTC()
	firstOfCurrentMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	return firstOfCurrentMonth.Format("2006-01"), firstOfCurrentMonth.AddDate(0, -1, 0).Format("2006-01")
}

func (m *manager) installDBIPGzipForTask(ctx context.Context, kind string, s *geoSlot, body io.Reader, task uint64) error {
	progress := geoProgress{Reader: io.LimitReader(body, geoDBIPCompressedMax+1), g: &m.geo, s: s, task: task}
	z, err := gzip.NewReader(progress)
	if err != nil {
		return err
	}
	defer z.Close()
	return m.installGeoForTask(ctx, kind, s, io.LimitReader(z, geoMax+1), "dbip", task)
}
