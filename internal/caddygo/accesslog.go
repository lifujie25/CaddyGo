package caddygo

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net"
	"net/netip"
	"net/url"
	"strings"
)

// Only this projection can enter an aggregation batch. Never persist the
// decoded request, raw line, parser error context or a cleartext client IP.
type accessSample struct {
	Location                     *geoLocation `json:",omitempty"`
	Second                       int64
	Domain, Path, Source, Method string
	Port, Status                 int
	In, Out                      int64
	Seconds                      float64
	Visitor                      [16]byte
	HasVisitor                   bool
	Security                     accessSecurity `json:",omitempty"`
}

type accessSecurity uint8

const (
	securityPassed accessSecurity = iota + 1
	securityBlocked
)

// The generated Caddy route owns this variable and its top-level log field.
const (
	securityDecision = "caddygo_security"
	securityPass     = "v1_pass"
	securityDenyIP   = "v1_ip"
	securityDenyUA   = "v1_ua"
	securityDenyBan  = "v1_ban"
	securityAuth     = "v1_auth_pending"
)

func parseAccessLine(line []byte, port int, key [32]byte, geo ...*geoState) (accessSample, bool) {
	var record struct {
		TS       float64
		Status   int
		Size     int64
		Read     int64 `json:"bytes_read"`
		Duration float64
		Security json.RawMessage `json:"caddygo_security"`
		Request  struct {
			Host, URI, Method string
			Client            string `json:"client_ip"`
			Remote            string `json:"remote_ip"`
			Headers           struct{ Referer []string }
		}
	}
	if json.Unmarshal(line, &record) != nil || record.TS < 1 || record.TS >= 253402300800 || record.Status < 100 || record.Status > 599 || record.Size < 0 || record.Read < 0 || record.Duration < 0 || record.Duration > 1e9 || port < 1 || port > 65535 {
		return accessSample{}, false
	}
	req := record.Request
	host := req.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if !domainValid(host) {
		return accessSample{}, false
	}
	path, _, _ := strings.Cut(req.URI, "?")
	path, _, _ = strings.Cut(path, "#")
	if len(path) > 512 || !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\r\n\x00") {
		path = "(other)"
	}
	// The configured listener is authoritative, even when Host has a port.
	s := accessSample{Second: int64(record.TS), Domain: host, Port: port, Status: record.Status, In: record.Read, Out: record.Size, Seconds: record.Duration, Path: path}
	var decision string
	// An absent or unrecognized marker leaves coverage unknown for this request.
	if json.Unmarshal(record.Security, &decision) == nil {
		switch decision {
		case securityPass:
			s.Security = securityPassed
		case securityDenyIP, securityDenyUA, securityDenyBan:
			s.Security = securityBlocked
		case securityAuth:
			// A successful basic_auth advances to the subsequent pass marker.
			if s.Status == 401 {
				s.Security = securityBlocked
			}
		}
	}
	switch req.Method {
	case "GET", "POST", "HEAD", "PUT", "PATCH", "DELETE", "OPTIONS", "CONNECT", "TRACE":
		s.Method = req.Method
	default:
		s.Method = "OTHER"
	}
	if len(req.Headers.Referer) > 0 {
		if u, err := url.Parse(req.Headers.Referer[0]); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
			if source := strings.ToLower(u.Hostname()); domainValid(source) {
				s.Source = source
			}
		}
	}
	ip, err := netip.ParseAddr(req.Client)
	if err != nil {
		ip, err = netip.ParseAddr(req.Remote)
	}
	if err == nil && key != [32]byte{} {
		mac := hmac.New(sha256.New, key[:])
		mac.Write(ip.Unmap().AsSlice())
		copy(s.Visitor[:], mac.Sum(nil))
		s.HasVisitor = true
		if len(geo) > 0 {
			if loc := geo[0].lookup(ip.Unmap()); loc != (geoLocation{}) {
				s.Location = &loc
			}
		}
	}
	return s, true
}

type logCursor struct {
	Offset  int64
	Discard bool
}

// The caller pairs this cursor with a file identity and commits it in the
// same transaction as the aggregate deltas. Offset counts decoded bytes.
func readAccessBatch(src io.Reader, start logCursor, port int, key [32]byte) ([]accessSample, logCursor, int, error) {
	const maxLine = 64 << 10
	r := bufio.NewReaderSize(io.LimitReader(src, 1<<20), maxLine)
	next := start
	var samples []accessSample
	skipped := 0
	for len(samples)+skipped < 512 {
		line, err := r.ReadSlice('\n')
		if err == io.EOF {
			break
		} // retry a partial trailing record on the next pass
		if err != nil && err != bufio.ErrBufferFull {
			return nil, start, 0, err
		}
		next.Offset += int64(len(line))
		if err == bufio.ErrBufferFull {
			next.Discard = true
			continue
		}
		if next.Discard {
			next.Discard = false
			skipped++
			continue
		}
		var s accessSample
		var ok bool
		if port == 0 {
			ok = json.Unmarshal(line, &s) == nil && s.Port > 0 && s.Status >= 100 && s.Status <= 599 && s.Seconds >= 0
		} else {
			s, ok = parseAccessLine(bytes.TrimSpace(line), port, key)
		}
		if ok {
			samples = append(samples, s)
		} else {
			skipped++
		}
	}
	return samples, next, skipped, nil
}
