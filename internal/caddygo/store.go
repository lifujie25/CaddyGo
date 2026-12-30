package caddygo

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

const databaseName = "caddy-manager.db"

const listenerSchema = `
CREATE TABLE IF NOT EXISTS listeners (
  port INTEGER PRIMARY KEY, scheme TEXT NOT NULL, name TEXT NOT NULL,
  enabled INTEGER NOT NULL CHECK(enabled IN (0,1)), access_policy_id TEXT NOT NULL DEFAULT ''
);
`

const certSchema = `
CREATE TABLE IF NOT EXISTS certificate_requests (
 id TEXT PRIMARY KEY, domain TEXT NOT NULL UNIQUE, provider TEXT NOT NULL,
 enabled INTEGER NOT NULL CHECK(enabled IN (0,1)), created_at TEXT NOT NULL,
 issuer TEXT NOT NULL DEFAULT 'letsencrypt', email TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS dns_credentials (
 provider TEXT PRIMARY KEY, key_id TEXT NOT NULL, secret TEXT NOT NULL
);
`

const redirectColumns = `
ALTER TABLE sites ADD COLUMN route_type TEXT NOT NULL DEFAULT 'proxy';
ALTER TABLE sites ADD COLUMN redirect_url TEXT NOT NULL DEFAULT '';
ALTER TABLE sites ADD COLUMN redirect_code INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sites ADD COLUMN preserve_uri INTEGER NOT NULL DEFAULT 0 CHECK(preserve_uri IN (0,1));
`

const policySchema = `
CREATE TABLE IF NOT EXISTS access_policies (
 id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE, mode TEXT NOT NULL CHECK(mode IN ('allow','deny'))
);
CREATE TABLE IF NOT EXISTS access_policy_entries (
 policy_id TEXT NOT NULL REFERENCES access_policies(id) ON DELETE CASCADE,
 network TEXT NOT NULL, PRIMARY KEY (policy_id, network)
);
`

const accessAutomationSchema = `
CREATE TABLE IF NOT EXISTS access_policy_automation (
 policy_id TEXT PRIMARY KEY REFERENCES access_policies(id) ON DELETE CASCADE,
 settings TEXT NOT NULL
);
`

const schema = `
CREATE TABLE IF NOT EXISTS administrator (
	id INTEGER PRIMARY KEY CHECK (id=1),
	username TEXT NOT NULL, salt TEXT NOT NULL, password_hash TEXT NOT NULL, algorithm TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS sites (
	id TEXT PRIMARY KEY, position INTEGER NOT NULL,
	domain TEXT NOT NULL, listen_port INTEGER NOT NULL, listen_scheme TEXT NOT NULL,
	upstream TEXT NOT NULL, upstream_protocol TEXT NOT NULL,
	enabled INTEGER NOT NULL CHECK (enabled IN (0,1)), note TEXT NOT NULL, dns_provider TEXT NOT NULL,
 route_type TEXT NOT NULL DEFAULT 'proxy', redirect_url TEXT NOT NULL DEFAULT '',
 redirect_code INTEGER NOT NULL DEFAULT 0, preserve_uri INTEGER NOT NULL DEFAULT 0 CHECK(preserve_uri IN (0,1)),
 access_policy_id TEXT NOT NULL DEFAULT '',
	UNIQUE (domain, listen_port)
);
CREATE TABLE IF NOT EXISTS ddns_jobs (
	id TEXT PRIMARY KEY, position INTEGER NOT NULL,
	provider TEXT NOT NULL, zone TEXT NOT NULL, domain TEXT NOT NULL, record_type TEXT NOT NULL,
	enabled INTEGER NOT NULL CHECK (enabled IN (0,1)),
	UNIQUE (domain, record_type)
);
`

func openStore(data, legacy string) (*sql.DB, error) {
	path := filepath.Join(data, databaseName)
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("数据库路径必须为普通文件")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = file.Chmod(0600); err != nil {
		file.Close()
		return nil, err
	}
	if err = file.Close(); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	ok := false
	defer func() {
		if !ok {
			db.Close()
		}
	}()
	for _, query := range []string{"PRAGMA busy_timeout=5000", "PRAGMA journal_mode=DELETE", "PRAGMA synchronous=FULL", "PRAGMA foreign_keys=ON"} {
		if _, err = db.Exec(query); err != nil {
			return nil, err
		}
	}
	var version int
	if err = db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return nil, err
	}
	if version == 0 {
		var existing int
		if err = db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'").Scan(&existing); err != nil {
			return nil, err
		}
		if existing != 0 {
			return nil, errors.New("数据库缺少结构版本，拒绝覆盖现有表")
		}
		if err = initializeStore(db, legacy); err != nil {
			return nil, err
		}
		if filepath.Clean(legacy) == filepath.Clean(data) {
			archiveLegacy(data)
		}
	} else if version >= 1 && version <= 4 {
		if err = transaction(db, func(tx *sql.Tx) error {
			if version < 3 {
				if _, e := tx.Exec(certSchema + listenerSchema); e != nil {
					return e
				}
				if _, e := tx.Exec("INSERT INTO listeners (port,scheme,name,enabled) SELECT DISTINCT listen_port,listen_scheme,'',1 FROM sites"); e != nil {
					return e
				}
			}
			if version < 4 {
				if _, e := tx.Exec(redirectColumns); e != nil {
					return e
				}
			}
			if _, e := tx.Exec("ALTER TABLE sites ADD COLUMN access_policy_id TEXT NOT NULL DEFAULT ''"); e != nil {
				return e
			}
			if version >= 3 {
				if _, e := tx.Exec("ALTER TABLE listeners ADD COLUMN access_policy_id TEXT NOT NULL DEFAULT ''; ALTER TABLE certificate_requests ADD COLUMN issuer TEXT NOT NULL DEFAULT 'letsencrypt'; ALTER TABLE certificate_requests ADD COLUMN email TEXT NOT NULL DEFAULT ''"); e != nil {
					return e
				}
			} else {
				// Version 2 may already contain the certificate table.
				var count int
				if e := tx.QueryRow("SELECT COUNT(*) FROM pragma_table_info('certificate_requests') WHERE name='issuer'").Scan(&count); e != nil {
					return e
				}
				if count == 0 {
					if _, e := tx.Exec("ALTER TABLE certificate_requests ADD COLUMN issuer TEXT NOT NULL DEFAULT 'letsencrypt'; ALTER TABLE certificate_requests ADD COLUMN email TEXT NOT NULL DEFAULT ''"); e != nil {
						return e
					}
				}
			}
			if _, e := tx.Exec(policySchema); e != nil {
				return e
			}
			if _, e := tx.Exec(accessAutomationSchema); e != nil {
				return e
			}
			_, e := tx.Exec("PRAGMA user_version=6")
			return e
		}); err != nil {
			return nil, err
		}
	} else if version == 5 {
		if err = transaction(db, func(tx *sql.Tx) error {
			if _, e := tx.Exec(accessAutomationSchema); e != nil {
				return e
			}
			_, e := tx.Exec("PRAGMA user_version=6")
			return e
		}); err != nil {
			return nil, err
		}
	} else if version != 6 && version != 7 && version != 8 {
		return nil, fmt.Errorf("不支持的数据库结构版本 %d", version)
	}
	if version < 7 {
		if err = transaction(db, func(tx *sql.Tx) error { _, e := tx.Exec(trafficSchema); return e }); err != nil {
			return nil, err
		}
	}
	if version < 8 {
		if err = transaction(db, func(tx *sql.Tx) error { _, e := tx.Exec(guardSchema + "PRAGMA user_version=8;"); return e }); err != nil {
			return nil, err
		}
	}
	ok = true
	return db, nil
}

func initializeStore(db *sql.DB, legacy string) error {
	if _, err := os.Stat(legacy); err != nil {
		return fmt.Errorf("旧数据目录不可访问: %w", err)
	}
	var a *account
	sites := []site{}
	jobs := []ddnsJob{}
	for name, target := range map[string]any{"auth.json": &a, "sites.json": &sites, "ddns.json": &jobs} {
		path := filepath.Join(legacy, name)
		if err := readJSON(path, target); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("迁移 %s 失败: %w", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(legacy, "auth.json")); err == nil && (a == nil || !a.valid()) {
		return errors.New("旧版 auth.json 数据无效")
	}
	if sites == nil || jobs == nil {
		return errors.New("旧版站点或 DDNS 数据无效")
	}
	if err := validateSites(sites); err != nil {
		return err
	}
	if err := validateJobs(jobs); err != nil {
		return err
	}
	return transaction(db, func(tx *sql.Tx) error {
		if _, err := tx.Exec(guardSchema + schema + certSchema + listenerSchema + policySchema + accessAutomationSchema); err != nil {
			return err
		}
		if a != nil {
			if err := insertAccount(tx, *a); err != nil {
				return err
			}
		}
		if err := replaceListeners(tx, inferListeners(nil, sites)); err != nil {
			return err
		}
		if err := replaceSites(tx, sites); err != nil {
			return err
		}
		if err := replaceJobs(tx, jobs); err != nil {
			return err
		}
		_, err := tx.Exec("PRAGMA user_version=6")
		return err
	})
}

func archiveLegacy(data string) {
	var existing []string
	for _, name := range []string{"auth.json", "sites.json", "ddns.json", "Caddyfile"} {
		if info, err := os.Lstat(filepath.Join(data, name)); err == nil && info.Mode().IsRegular() {
			existing = append(existing, name)
		}
	}
	if len(existing) == 0 {
		return
	}
	dir := filepath.Join(data, ".legacy-json-"+time.Now().UTC().Format("20060102T150405.000000000"))
	if err := os.Mkdir(dir, 0700); err != nil {
		log.Print("旧文件已迁移，无法创建归档目录: ", err)
		return
	}
	for _, name := range existing {
		if err := os.Rename(filepath.Join(data, name), filepath.Join(dir, name)); err != nil {
			log.Printf("旧文件 %s 已迁移但无法归档: %v", name, err)
		}
	}
}

func transaction(db *sql.DB, apply func(*sql.Tx) error) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = apply(tx); err != nil {
		return err
	}
	return tx.Commit()
}
func insertAccount(tx *sql.Tx, a account) error {
	_, err := tx.Exec("INSERT INTO administrator (id,username,salt,password_hash,algorithm) VALUES(1,?,?,?,?)", a.Username, a.Salt, a.Hash, a.Algorithm)
	return err
}
func replaceSites(tx *sql.Tx, sites []site) error {
	if _, err := tx.Exec("DELETE FROM site_guards; DELETE FROM sites"); err != nil {
		return err
	}
	stmt, err := tx.Prepare("INSERT INTO sites (id,position,domain,listen_port,listen_scheme,upstream,upstream_protocol,enabled,note,dns_provider,route_type,redirect_url,redirect_code,preserve_uri,access_policy_id) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)")
	if err != nil {
		return err
	}
	defer stmt.Close()
	for i, s := range sites {
		if g := s.Guard; g != (siteGuard{}) {
			if _, err = tx.Exec("INSERT INTO site_guards VALUES(?,?,?,?,?)", s.ID, g.User, g.Hash, g.Mode, g.List); err != nil {
				return err
			}
		}
		if _, err = stmt.Exec(s.ID, i, s.Domain, s.port(), s.scheme(), s.Upstream, s.Protocol, s.Enabled, s.Note, s.DNSProvider, s.kind(), s.RedirectURL, s.RedirectCode, s.PreserveURI, s.AccessPolicyID); err != nil {
			return err
		}
	}
	return nil
}
func replaceJobs(tx *sql.Tx, jobs []ddnsJob) error {
	if _, err := tx.Exec("DELETE FROM ddns_jobs"); err != nil {
		return err
	}
	stmt, err := tx.Prepare("INSERT INTO ddns_jobs (id,position,provider,zone,domain,record_type,enabled) VALUES(?,?,?,?,?,?,?)")
	if err != nil {
		return err
	}
	defer stmt.Close()
	for i, j := range jobs {
		if _, err = stmt.Exec(j.ID, i, j.Provider, j.Zone, j.Domain, j.Type, j.Enabled); err != nil {
			return err
		}
	}
	return nil
}
func (m *manager) loadStore() error {
	var a account
	err := m.db.QueryRow("SELECT username,salt,password_hash,algorithm FROM administrator WHERE id=1").Scan(&a.Username, &a.Salt, &a.Hash, &a.Algorithm)
	if err == nil {
		if !a.valid() {
			return errors.New("数据库中的管理员数据无效")
		}
		m.auth = &a
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	rows, err := m.db.Query("SELECT id,domain,listen_port,listen_scheme,upstream,upstream_protocol,enabled,note,dns_provider,route_type,redirect_url,redirect_code,preserve_uri,access_policy_id,coalesce(g.username,''),coalesce(g.password_hash,''),coalesce(g.ua_mode,''),coalesce(g.ua_list,'') FROM sites LEFT JOIN site_guards g ON g.site_id=sites.id ORDER BY position")
	if err != nil {
		return err
	}
	for rows.Next() {
		var s site
		if err = rows.Scan(&s.ID, &s.Domain, &s.ListenPort, &s.ListenScheme, &s.Upstream, &s.Protocol, &s.Enabled, &s.Note, &s.DNSProvider, &s.Kind, &s.RedirectURL, &s.RedirectCode, &s.PreserveURI, &s.AccessPolicyID, &s.Guard.User, &s.Guard.Hash, &s.Guard.Mode, &s.Guard.List); err != nil {
			rows.Close()
			return err
		}
		m.sites = append(m.sites, s)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	rows, err = m.db.Query("SELECT id,provider,zone,domain,record_type,enabled FROM ddns_jobs ORDER BY position")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var j ddnsJob
		if err = rows.Scan(&j.ID, &j.Provider, &j.Zone, &j.Domain, &j.Type, &j.Enabled); err != nil {
			return err
		}
		m.jobs = append(m.jobs, j)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if err = validateSites(m.sites); err != nil {
		return err
	}
	if err := validateJobs(m.jobs); err != nil {
		return err
	}
	rows.Close()
	if err := m.loadListeners(); err != nil {
		return err
	}
	if err := m.loadAccessPolicies(); err != nil {
		return err
	}
	if err := validateAccessReferences(m.sites, m.listeners, m.accessPolicies); err != nil {
		return err
	}
	if err := m.loadCertificateRequests(); err != nil {
		return err
	}
	return m.loadCredentials()
}
func (m *manager) saveAccount(a account) error {
	return transaction(m.db, func(tx *sql.Tx) error { return insertAccount(tx, a) })
}
func (m *manager) replaceAccount(a account) error {
	return transaction(m.db, func(tx *sql.Tx) error {
		result, err := tx.Exec("UPDATE administrator SET username=?,salt=?,password_hash=?,algorithm=? WHERE id=1", a.Username, a.Salt, a.Hash, a.Algorithm)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return errors.New("管理员账号不存在")
		}
		return nil
	})
}
func (m *manager) saveJobs(jobs []ddnsJob) error {
	return transaction(m.db, func(tx *sql.Tx) error { return replaceJobs(tx, jobs) })
}
