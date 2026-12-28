package caddygo

import (
	"crypto/subtle"
	"encoding/hex"
	"log"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"crypto/sha256"
	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/pbkdf2"
	"golang.org/x/crypto/scrypt"
)

const sessionTTL = 12 * time.Hour
const sessionCookie = "caddygo_session"
const passwordAlgorithm = "argon2id"
const authBodyLimit = 8 << 10

type account struct {
	Username  string `json:"username"`
	Salt      string `json:"salt"`
	Hash      string `json:"hash"`
	Algorithm string `json:"algorithm,omitempty"`
}

var usernamePattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]{3,32}$`)

func (a account) valid() bool {
	hash, err := hex.DecodeString(a.Hash)
	return usernamePattern.MatchString(a.Username) && len(a.Salt) >= 16 && len(a.Salt) <= 128 && err == nil && len(hash) == 64 && (a.Algorithm == "" || a.Algorithm == "scrypt" || a.Algorithm == "pbkdf2-sha256" || a.Algorithm == passwordAlgorithm)
}

func (a account) passwordHash(password string) []byte {
	if a.Algorithm == passwordAlgorithm {
		return argon2.IDKey([]byte(password), []byte(a.Salt), 2, 19*1024, 1, 64)
	}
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
	jsonResponse(w, 200, map[string]any{"version": m.version, "setupRequired": m.auth == nil, "authenticated": ok, "username": username, "setupTokenRequired": m.auth == nil && configValue("SETUP_TOKEN") != ""})
}

type loginInput struct {
	Username   string `json:"username"`
	Password   string `json:"password"`
	Confirm    string `json:"confirmPassword"`
	SetupToken string `json:"setupToken"`
}

// The request's direct peer is authoritative. Normalize IPv6 addresses to a
// /64 so rotating addresses within one client network cannot evade throttling.
func authClient(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return "unknown"
	}
	ip = ip.Unmap().WithZone("")
	if ip.Is6() {
		return netip.PrefixFrom(ip, 64).Masked().String()
	}
	return ip.String()
}

// Eight attempts per peer plus a bounded total budget limit distributed
// guesses and hashing load. A rejected peer does not consume other peers' budget.
func (m *manager) allowAttempt(r *http.Request) bool {
	now := time.Now()
	if now.Sub(m.loginWindow) >= time.Minute || m.loginClients == nil {
		m.loginWindow = now
		m.loginAttempts = 0
		m.loginClients = make(map[string]int)
	}
	client := authClient(r)
	if m.loginClients[client] >= 8 || m.loginAttempts >= 64 {
		return false
	}
	m.loginClients[client]++
	m.loginAttempts++
	return true
}

func (m *manager) resetAttempts(r *http.Request) {
	client := authClient(r)
	m.loginAttempts -= m.loginClients[client]
	delete(m.loginClients, client)
}

func authBody(w http.ResponseWriter, r *http.Request, value any) bool {
	if err := decode(http.MaxBytesReader(w, r.Body, authBodyLimit), value); err != nil {
		fail(w, 400, "认证请求格式无效或过大")
		return false
	}
	return true
}

func (a account) matchesPassword(password string) bool {
	if len(password) > 512 {
		return false
	}
	expected, _ := hex.DecodeString(a.Hash)
	return subtle.ConstantTimeCompare(a.passwordHash(password), expected) == 1
}

func (a account) withPassword(password string) account {
	a.Salt, a.Algorithm = token(), passwordAlgorithm
	a.Hash = hex.EncodeToString(a.passwordHash(password))
	return a
}

type currentPasswordInput struct {
	CurrentPassword string `json:"currentPassword"`
}

// Caller holds m.mu. Sensitive actions recheck the active session and verify
// the current password immediately before accessing or replacing private data.
func (m *manager) verifyCurrentPassword(w http.ResponseWriter, r *http.Request, password string) bool {
	if m.auth == nil || !m.session(r) {
		fail(w, 401, "登录已过期，请重新登录")
		return false
	}
	if password == "" {
		fail(w, 403, "请输入当前管理员密码")
		return false
	}
	if !m.allowAttempt(r) {
		fail(w, 429, "操作过于频繁，请一分钟后重试")
		return false
	}
	if !m.auth.matchesPassword(password) {
		fail(w, 403, "当前密码错误")
		return false
	}
	m.resetAttempts(r)
	return true
}

func (m *manager) setup(w http.ResponseWriter, r *http.Request) {
	var in loginInput
	if !authBody(w, r, &in) {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.auth != nil {
		fail(w, 409, "初始设置已经完成")
		return
	}
	if !m.allowAttempt(r) {
		fail(w, 429, "操作过于频繁，请一分钟后重试")
		return
	}
	if required := configValue("SETUP_TOKEN"); required != "" {
		if subtle.ConstantTimeCompare([]byte(in.SetupToken), []byte(required)) != 1 {
			fail(w, 403, "初始化令牌错误")
			return
		}
	}
	in.Username = strings.TrimSpace(in.Username)
	if !usernamePattern.MatchString(in.Username) || utf8.RuneCountInString(in.Password) < 8 || utf8.RuneCountInString(in.Password) > 128 || in.Password != in.Confirm {
		fail(w, 400, "请输入有效账号、8-128 位密码并确认")
		return
	}
	a := account{Username: in.Username}.withPassword(in.Password)
	if err := m.saveAccount(a); err != nil {
		fail(w, 500, "账号保存失败")
		return
	}
	m.auth = &a
	m.resetAttempts(r)
	m.setSession(w, r)
	jsonResponse(w, 201, map[string]string{"username": a.Username})
}
func (m *manager) login(w http.ResponseWriter, r *http.Request) {
	var in loginInput
	if !authBody(w, r, &in) {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.auth == nil {
		fail(w, 409, "请先完成初始设置")
		return
	}
	if !m.allowAttempt(r) {
		fail(w, 429, "登录过于频繁，请一分钟后重试")
		return
	}
	if !m.auth.matchesPassword(in.Password) || strings.TrimSpace(in.Username) != m.auth.Username {
		fail(w, 401, "账号或密码错误")
		return
	}
	// Upgrade legacy hashes on successful login, keeping the existing password.
	if m.auth.Algorithm != passwordAlgorithm {
		upgraded := m.auth.withPassword(in.Password)
		if err := m.replaceAccount(upgraded); err != nil {
			log.Print("管理员密码哈希升级保存失败，将在下次成功登录时重试")
		} else {
			m.auth = &upgraded
		}
	}
	m.resetAttempts(r)
	m.setSession(w, r)
	jsonResponse(w, 200, map[string]string{"username": m.auth.Username})
}

type accountUpdateInput struct {
	Username        string `json:"username"`
	CurrentPassword string `json:"currentPassword"`
	NewPassword     string `json:"newPassword"`
	ConfirmPassword string `json:"confirmPassword"`
}

func (m *manager) updateAccount(w http.ResponseWriter, r *http.Request) {
	var in accountUpdateInput
	if !authBody(w, r, &in) {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.verifyCurrentPassword(w, r, in.CurrentPassword) {
		return
	}
	in.Username = strings.TrimSpace(in.Username)
	if !usernamePattern.MatchString(in.Username) {
		fail(w, 400, "账号需为 3-32 位字母、数字、下划线、点或连字符")
		return
	}
	if in.NewPassword != in.ConfirmPassword || (in.NewPassword != "" && (utf8.RuneCountInString(in.NewPassword) < 8 || utf8.RuneCountInString(in.NewPassword) > 128)) {
		fail(w, 400, "请输入并确认 8-128 位新密码，或留空以保留当前密码")
		return
	}
	if in.Username == m.auth.Username && in.NewPassword == "" {
		fail(w, 400, "请修改账号或密码")
		return
	}
	a := *m.auth
	a.Username = in.Username
	if in.NewPassword != "" {
		a = a.withPassword(in.NewPassword)
	} else if a.Algorithm != passwordAlgorithm {
		a = a.withPassword(in.CurrentPassword)
	}
	if err := m.replaceAccount(a); err != nil {
		fail(w, 500, "账号保存失败")
		return
	}
	m.auth = &a
	clear(m.sessions)
	// Rotate the active browser's session and invalidate every previous token.
	m.setSession(w, r)
	jsonResponse(w, 200, map[string]string{"username": a.Username})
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
