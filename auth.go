package main

import (
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"crypto/sha256"
	"golang.org/x/crypto/pbkdf2"
	"golang.org/x/crypto/scrypt"
)

const sessionTTL = 12 * time.Hour
const sessionCookie = "caddy_manager_session"

type account struct {
	Username  string `json:"username"`
	Salt      string `json:"salt"`
	Hash      string `json:"hash"`
	Algorithm string `json:"algorithm,omitempty"`
}

var usernamePattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]{3,32}$`)

func (a account) valid() bool {
	hash, err := hex.DecodeString(a.Hash)
	return usernamePattern.MatchString(a.Username) && len(a.Salt) >= 16 && len(a.Salt) <= 128 && err == nil && len(hash) == 64 && (a.Algorithm == "" || a.Algorithm == "scrypt" || a.Algorithm == "pbkdf2-sha256")
}

func (a account) passwordHash(password string) []byte {
	if a.Algorithm == "pbkdf2-sha256" {
		return pbkdf2.Key([]byte(password), []byte(a.Salt), 600000, 64, sha256.New)
	}
	hash, _ := scrypt.Key([]byte(password), []byte(a.Salt), 16384, 8, 1, 64)
	return hash
}
func (m *manager) session(r *http.Request) bool {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	expiry, ok := m.sessions[cookie.Value]
	if !ok || !time.Now().Before(expiry) {
		delete(m.sessions, cookie.Value)
		return false
	}
	return true
}
func (m *manager) setSession(w http.ResponseWriter, r *http.Request) {
	for key, expiry := range m.sessions {
		if time.Now().After(expiry) {
			delete(m.sessions, key)
		}
	}
	if len(m.sessions) >= 64 {
		for key := range m.sessions {
			delete(m.sessions, key)
			break
		}
	}
	if c, err := r.Cookie(sessionCookie); err == nil {
		delete(m.sessions, c.Value)
	}
	value := token()
	m.sessions[value] = time.Now().Add(sessionTTL)
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: value, Path: "/", HttpOnly: true, Secure: m.secureCookie || r.TLS != nil, SameSite: http.SameSiteStrictMode, MaxAge: int(sessionTTL.Seconds())})
}
func (m *manager) authStatus(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var username any
	ok := m.session(r)
	if ok && m.auth != nil {
		username = m.auth.Username
	}
	jsonResponse(w, 200, map[string]any{"setupRequired": m.auth == nil, "authenticated": ok, "username": username, "setupTokenRequired": os.Getenv("CADDY_MANAGER_SETUP_TOKEN") != ""})
}

type loginInput struct {
	Username   string `json:"username"`
	Password   string `json:"password"`
	Confirm    string `json:"confirmPassword"`
	SetupToken string `json:"setupToken"`
}

func (m *manager) allowAttempt() bool {
	now := time.Now()
	if now.Sub(m.loginWindow) >= time.Minute {
		m.loginWindow = now
		m.loginAttempts = 0
	}
	if m.loginAttempts >= 8 {
		return false
	}
	m.loginAttempts++
	return true
}
func (m *manager) setup(w http.ResponseWriter, r *http.Request) {
	var in loginInput
	if !body(w, r, &in) {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.auth != nil {
		fail(w, 409, "初始设置已经完成")
		return
	}
	if !m.allowAttempt() {
		fail(w, 429, "操作过于频繁，请一分钟后重试")
		return
	}
	if required := os.Getenv("CADDY_MANAGER_SETUP_TOKEN"); required != "" {
		if subtle.ConstantTimeCompare([]byte(in.SetupToken), []byte(required)) != 1 {
			fail(w, 403, "初始化令牌错误")
			return
		}
	} else {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		if !net.ParseIP(host).IsLoopback() || r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("Forwarded") != "" {
			fail(w, 403, "首次设置请通过本机或 SSH 隧道访问，或设置初始化令牌")
			return
		}
	}
	in.Username = strings.TrimSpace(in.Username)
	if !usernamePattern.MatchString(in.Username) || utf8.RuneCountInString(in.Password) < 8 || utf8.RuneCountInString(in.Password) > 128 || in.Password != in.Confirm {
		fail(w, 400, "请输入有效账号、8-128 位密码并确认")
		return
	}
	a := account{Username: in.Username, Salt: token(), Algorithm: "scrypt"}
	a.Hash = hex.EncodeToString(a.passwordHash(in.Password))
	if err := m.saveAccount(a); err != nil {
		fail(w, 500, "账号保存失败")
		return
	}
	m.auth = &a
	m.loginAttempts = 0
	m.setSession(w, r)
	jsonResponse(w, 201, map[string]string{"username": a.Username})
}
func (m *manager) login(w http.ResponseWriter, r *http.Request) {
	var in loginInput
	if !body(w, r, &in) {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.auth == nil {
		fail(w, 409, "请先完成初始设置")
		return
	}
	if !m.allowAttempt() {
		fail(w, 429, "登录过于频繁，请一分钟后重试")
		return
	}
	if len(in.Password) > 512 {
		fail(w, 401, "账号或密码错误")
		return
	}
	expected, _ := hex.DecodeString(m.auth.Hash)
	valid := subtle.ConstantTimeCompare(m.auth.passwordHash(in.Password), expected) == 1
	if strings.TrimSpace(in.Username) != m.auth.Username || !valid {
		fail(w, 401, "账号或密码错误")
		return
	}
	m.loginAttempts = 0
	m.setSession(w, r)
	jsonResponse(w, 200, map[string]string{"username": m.auth.Username})
}
func (m *manager) logout(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, err := r.Cookie(sessionCookie); err == nil {
		delete(m.sessions, c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", HttpOnly: true, Secure: m.secureCookie || r.TLS != nil, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	jsonResponse(w, 200, map[string]string{"message": "已退出登录"})
}
