package caddygo

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	_ "github.com/caddyserver/caddy/v2/modules/caddyhttp/caddyauth"
	"golang.org/x/crypto/bcrypt"
)

const guardSchema = `CREATE TABLE IF NOT EXISTS site_guards (
 site_id TEXT PRIMARY KEY, username TEXT NOT NULL,password_hash TEXT NOT NULL,
 ua_mode TEXT NOT NULL,ua_list TEXT NOT NULL);`

type siteGuard struct {
	User string `json:"user,omitempty"`
	Hash string `json:"hash,omitempty"`
	Mode string `json:"mode,omitempty"`
	List string `json:"list,omitempty"`
}
type guardInput struct {
	Enabled  bool   `json:"enabled"`
	User     string `json:"user"`
	Password string `json:"password"`
	Mode     string `json:"mode"`
	List     string `json:"list"`
}

var (
	guardUser = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
	guardHash = regexp.MustCompile(`^\$2[aby]\$10\$[./A-Za-z0-9]{53}$`)
	uaWord    = regexp.MustCompile(`^[A-Za-z0-9._+:/() ;,-]{1,80}$`)
)

func (in guardInput) build(old siteGuard) (siteGuard, error) {
	g := siteGuard{Mode: in.Mode, List: strings.TrimSpace(strings.ReplaceAll(in.List, "\r\n", "\n"))}
	if in.Enabled {
		g.User = strings.TrimSpace(in.User)
		if !guardUser.MatchString(g.User) {
			return g, errors.New("认证账号仅限 1–64 个字母、数字、点、下划线或短横线")
		}
		if in.Password == "" && old.Hash != "" {
			g.Hash = old.Hash
		} else {
			if len(in.Password) < 10 || len(in.Password) > 72 {
				return g, errors.New("认证密码长度应为 10–72 字节")
			}
			hash, err := bcrypt.GenerateFromPassword([]byte(in.Password), bcrypt.DefaultCost)
			if err != nil {
				return g, errors.New("无法保存认证密码")
			}
			g.Hash = string(hash)
		}
	}
	return g, nil
}
func (g siteGuard) validate(s site) error {
	if g == (siteGuard{}) {
		return nil
	}
	if s.kind() != "proxy" {
		return errors.New("认证及 UA 匹配仅支持反代子规则")
	}
	if g.User != "" || g.Hash != "" {
		if s.scheme() != "https" {
			return errors.New("开启 BasicAuth 的子规则只能使用 HTTPS")
		}
		if !guardUser.MatchString(g.User) || !guardHash.MatchString(g.Hash) {
			return errors.New("认证账号或密码哈希无效")
		}
	}
	if g.Mode == "" && g.List == "" {
		return nil
	}
	if g.Mode != "allow" && g.Mode != "deny" {
		return errors.New("请选择 UA 允许或拒绝模式")
	}
	words := strings.Split(g.List, "\n")
	if len(words) > 32 {
		return errors.New("UA 关键词最多 32 行")
	}
	for _, word := range words {
		if strings.TrimSpace(word) == "" || !uaWord.MatchString(word) {
			return errors.New("UA 每行需为 1–80 个字母、数字、空格或常见版本标点，不能有空行")
		}
	}
	return nil
}
func (g siteGuard) writeUA(b *strings.Builder, trackSecurity bool) {
	if g.Mode == "" {
		return
	}
	words := strings.Split(g.List, "\n")
	for i, word := range words {
		words[i] = strings.ReplaceAll(regexp.QuoteMeta(strings.TrimSpace(word)), " ", `\x20`)
	}
	negate := ""
	if g.Mode == "allow" {
		negate = "not "
	}
	fmt.Fprintf(b, "        @blockedUA %sheader_regexp User-Agent (?i)(%s)\n", negate, strings.Join(words, "|"))
	writePolicyDeny(b, "blockedUA", securityDenyUA, trackSecurity)
}

func writePolicyDeny(b *strings.Builder, matcher, decision string, trackSecurity bool) {
	if !trackSecurity {
		fmt.Fprintf(b, "        respond @%s 403\n", matcher)
		return
	}
	fmt.Fprintf(b, "        route @%s {\n            vars %s %s\n            respond 403\n        }\n", matcher, securityDecision, decision)
}

func (s site) publicSite() site { s.Guard.Hash = ""; return s }
