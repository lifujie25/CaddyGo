package caddygo

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

func validateRedirect(s site) error {
	if len(s.RedirectURL) > 2048 || strings.ContainsAny(s.RedirectURL, "\"'{}\\") || strings.IndexFunc(s.RedirectURL, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return errors.New("目标网址无效或包含不允许的字符")
	}
	u, err := url.Parse(s.RedirectURL)
	if err != nil || u == nil || u.User != nil || u.Opaque != "" || (u.Scheme != "http" && u.Scheme != "https") || !hostValid(u.Hostname()) || strings.HasSuffix(u.Host, ":") {
		return errors.New("目标网址必须是完整的 HTTP 或 HTTPS URL")
	}
	port := 80
	if u.Scheme == "https" {
		port = 443
	}
	if p := u.Port(); p != "" {
		n, e := strconv.Atoi(p)
		if e != nil || n < 1 || n > 65535 {
			return errors.New("目标网址端口无效")
		}
		port = n
	}
	if strings.EqualFold(s.Domain, u.Hostname()) && s.port() == port {
		return errors.New("目标网址与来源域名及端口相同，会造成重定向循环")
	}
	switch s.RedirectCode {
	case 301, 302, 307, 308:
	default:
		return errors.New("重定向状态码必须是 301、302、307 或 308")
	}
	if s.PreserveURI && (u.RawQuery != "" || u.ForceQuery || u.Fragment != "") {
		return errors.New("保留原请求路径与参数时，目标网址不能包含查询参数或片段")
	}
	return nil
}
func redirectDestination(s site) string {
	if s.PreserveURI {
		return strings.TrimRight(s.RedirectURL, "/") + "{uri}"
	}
	return s.RedirectURL
}
