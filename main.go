package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed public/*
var assets embed.FS

//go:embed VERSION
var embeddedVersion string

var appVersion = strings.TrimSpace(embeddedVersion)

type manager struct {
	mu, ddnsMu                                 sync.Mutex
	data, certStorage, panelPort               string
	db                                         *sql.DB
	skip, preview, secureCookie, engineRunning bool
	realCertificates, realDDNS                 bool
	accessPolicies                             []accessPolicy
	trustedProxies                             []string
	loadEngine                                 func([]byte, bool) error
	auth                                       *account
	sessions                                   map[string]time.Time
	loginAttempts                              int
	loginClients                               map[string]int
	loginWindow                                time.Time
	sites                                      []site
	listeners                                  []listener
	jobs                                       []ddnsJob
	certificates                               map[string]certificate
	requests                                   []certificateRequest
	credentialSources                          map[string]bool
	credentialEnvironment                      map[string]string
	certificateRetries                         map[string]time.Time
	ddnsStatus                                 map[string]ddnsRecordResults
	ddnsPending                                map[string]bool
	certWake, ddnsWake                         chan struct{}
	portChecks                                 map[int]map[string]portCheckResult
	portCheckBusy                              bool
	portCheckLast                              time.Time
	proxyGeneration                            uint64
}

// CaddyGo settings take precedence, while existing CADDY_MANAGER_* settings
// remain readable for installations upgrading from older versions.
func configValue(name string) string {
	if value, ok := os.LookupEnv("CADDYGO_" + name); ok {
		return value
	}
	return os.Getenv("CADDY_MANAGER_" + name)
}

func env(name, fallback string) string {
	if value := configValue(name); value != "" {
		return value
	}
	return fallback
}

func token() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func readJSON(path string, value any) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	return decode(io.LimitReader(file, 4<<20), value)
}

func decode(r io.Reader, value any) error {
	d := json.NewDecoder(r)
	if err := d.Decode(value); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("JSON 格式无效")
	}
	return nil
}

func newManager(data string) (*manager, error) {
	trustedProxies, err := parseTrustedProxies(configValue("TRUSTED_PROXIES"))
	if err != nil {
		return nil, err
	}
	m := &manager{
		trustedProxies: trustedProxies,
		data:           data,
		certStorage:    env("CERT_STORAGE", filepath.Join(data, "certificates")), panelPort: env("PORT", "7080"),
		loadEngine: loadEmbedded, preview: configValue("PREVIEW") == "1",
		realCertificates: configValue("REAL_CERTIFICATES") == "1",
		realDDNS:         configValue("REAL_DDNS") == "1",
		skip:             configValue("SKIP_CADDY") == "1", secureCookie: configValue("SECURE_COOKIE") == "1",
		portChecks: make(map[int]map[string]portCheckResult), sessions: make(map[string]time.Time), certificates: make(map[string]certificate), ddnsStatus: make(map[string]ddnsRecordResults), ddnsPending: make(map[string]bool),
		sites: []site{}, listeners: []listener{}, jobs: []ddnsJob{}, requests: []certificateRequest{}, credentialSources: map[string]bool{}, certificateRetries: map[string]time.Time{}, certWake: make(chan struct{}, 1), ddnsWake: make(chan struct{}, 1),
	}
	if err := os.MkdirAll(data, 0700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(m.certStorage, 0700); err != nil {
		return nil, err
	}
	if err := os.Chmod(m.certStorage, 0700); err != nil {
		return nil, err
	}
	legacy := env("LEGACY_DATA", data)
	db, err := openStore(data, legacy)
	if err != nil {
		return nil, fmt.Errorf("数据库启动失败: %w", err)
	}
	m.db = db
	if err = m.loadStore(); err != nil {
		db.Close()
		return nil, err
	}
	// The site list is authoritative. Load the built-in engine on startup,
	// including an empty configuration for a new installation.
	if !m.skip {
		if err := m.applySites(m.sites, false); err != nil {
			db.Close()
			return nil, fmt.Errorf("启动内置代理引擎失败: %w", err)
		}
	}

	return m, nil
}

func jsonResponse(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func fail(w http.ResponseWriter, status int, message string) {
	jsonResponse(w, status, map[string]string{"error": message})
}

func body(w http.ResponseWriter, r *http.Request, value any) bool {
	if err := decode(http.MaxBytesReader(w, r.Body, 1<<20), value); err != nil {
		fail(w, 400, "JSON 请求无效或超过 1 MB")
		return false
	}
	return true
}

func (m *manager) handler() http.Handler {
	api := http.NewServeMux()
	api.HandleFunc("GET /api/auth/status", m.authStatus)
	api.HandleFunc("POST /api/auth/setup", m.setup)
	api.HandleFunc("POST /api/auth/login", m.login)
	api.HandleFunc("POST /api/auth/logout", m.logout)
	api.HandleFunc("PUT /api/account", m.updateAccount)
	api.HandleFunc("GET /api/sites", m.listSites)
	api.HandleFunc("POST /api/sites", m.createSite)
	api.HandleFunc("PUT /api/sites/{id}", m.updateSite)
	api.HandleFunc("DELETE /api/sites/{id}", m.deleteSite)
	api.HandleFunc("POST /api/sites/{id}/certificate", m.retryCert)
	api.HandleFunc("GET /api/status", m.caddyStatus)
	api.HandleFunc("GET /api/listeners", m.listListeners)
	api.HandleFunc("POST /api/listeners/{port}/check", m.checkPort)
	api.HandleFunc("POST /api/listeners", m.createListener)
	api.HandleFunc("PUT /api/listeners/{port}", m.updateListener)
	api.HandleFunc("DELETE /api/listeners/{port}", m.deleteListener)
	api.HandleFunc("GET /api/backup", m.backup)
	api.HandleFunc("POST /api/restore", m.restore)
	api.HandleFunc("POST /api/config/export", m.exportConfiguration)
	api.HandleFunc("POST /api/config/import", m.importConfiguration)
	api.HandleFunc("POST /api/apply", m.apply)
	api.HandleFunc("GET /api/access-policies", m.listAccessPolicies)
	api.HandleFunc("GET /api/access-policies/{id}/bans", m.listAutoBans)
	api.HandleFunc("DELETE /api/access-policies/{id}/bans/{ip}", m.removeAutoBan)
	api.HandleFunc("POST /api/access-policies", m.createAccessPolicy)
	api.HandleFunc("PUT /api/access-policies/{id}", m.updateAccessPolicy)
	api.HandleFunc("DELETE /api/access-policies/{id}", m.deleteAccessPolicy)
	api.HandleFunc("GET /api/providers", m.providers)
	api.HandleFunc("PUT /api/providers/{name}", m.updateProvider)
	api.HandleFunc("GET /api/certificates", m.listCertificateRequests)
	api.HandleFunc("POST /api/certificates", m.createCertificateRequest)
	api.HandleFunc("PUT /api/certificates/{id}", m.updateCertificateRequest)
	api.HandleFunc("DELETE /api/certificates/{id}", m.removeCertificateRequest)
	api.HandleFunc("POST /api/certificates/{id}/retry", m.retryCertificateRequest)
	api.HandleFunc("POST /api/certificates/{id}/download", m.downloadCertificateRequest)
	api.HandleFunc("GET /api/ddns", m.listJobs)
	api.HandleFunc("POST /api/ddns", m.createJob)
	api.HandleFunc("PUT /api/ddns/{id}", m.updateJob)
	api.HandleFunc("DELETE /api/ddns/{id}", m.deleteJob)
	api.HandleFunc("POST /api/ddns/{id}/run", m.runJob)

	public, _ := fs.Sub(assets, "public")
	static := http.FileServer(http.FS(public))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		// LiquidGlass-Vue 0.9.0 injects this fixed stylesheet and uses data SVG textures.
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'sha256-WP7qEDPMIxTkvrE6rPwrTgl5mDVytHOdUGrtSUVS6iA='; img-src 'self' data:; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-cache")
			static.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != "GET" && r.Method != "HEAD" {
			contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if contentType != "application/json" || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
				fail(w, 403, "请求必须来自面板并使用 JSON")
				return
			}
			if origin := r.Header.Get("Origin"); origin != "" {
				u, err := url.Parse(origin)
				if err != nil || !strings.EqualFold(u.Host, r.Host) || (u.Scheme != "http" && u.Scheme != "https") {
					fail(w, 403, "跨站请求被拒绝")
					return
				}
			}
		}
		if !strings.HasPrefix(r.URL.Path, "/api/auth/") {
			m.mu.Lock()
			ok := m.session(r)
			m.mu.Unlock()
			if !ok {
				fail(w, 401, "请先登录")
				return
			}
		}
		api.ServeHTTP(w, r)
	})
}

func wake(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	defaultHost := "127.0.0.1"
	if configValue("CONTAINER") == "1" {
		defaultHost = "0.0.0.0"
	}
	address := net.JoinHostPort(env("HOST", defaultHost), env("PORT", "7080"))
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("管理面板监听失败: %w", err)
	}
	defer listener.Close()

	executable, err := os.Executable()
	if err != nil {
		return err
	}
	if resolved, e := filepath.EvalSymlinks(executable); e == nil {
		executable = resolved
	}
	defaultData := filepath.Dir(executable)
	if configValue("CONTAINER") == "1" {
		defaultData = "/data"
	}
	m, err := newManager(env("DATA", defaultData))
	if err != nil {
		return err
	}
	defer m.db.Close()
	if !m.skip {
		defer stopEmbedded()
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	var workers sync.WaitGroup
	workers.Go(func() { m.certLoop(ctx) })
	workers.Go(func() { m.ddnsLoop(ctx) })
	server := &http.Server{Addr: address, Handler: m.handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 90 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10}
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		shutdownCtx, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
		}
	}()
	log.Printf("CaddyGo listening on %s", address)
	err = server.Serve(listener)
	cancel()
	<-shutdownDone
	workers.Wait()
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
