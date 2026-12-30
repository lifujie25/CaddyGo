package caddygo

import (
	"context"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"testing"
)

func TestLegacyDNSPodUpdates(t *testing.T) {
	for _, tc := range []struct {
		family, target, list, action, ttl, recordID string
		changed, failed                             bool
	}{
		{"A", "8.8.4.4", `{"status":{"code":"1"},"records":[{"id":"47","name":"Home","type":"A","value":"8.8.8.8","ttl":"300","line_id":"0"}]}`, "Record.Modify", "300", "47", true, false},
		{"AAAA", "2400::10", `{"status":{"code":"10"}}`, "Record.Create", "600", "", true, false},
		{"AAAA", "2400::11", `{"status":{"code":"1"}}`, "", "", "", false, true},
		{"A", "8.8.8.8", `{"status":{"code":"1"},"records":[{"id":"47","name":"home","type":"A","value":"8.8.8.8","ttl":"300","line_id":"0"}]}`, "", "", "", false, false},
		{"A", "8.8.4.4", `{"status":{"code":"1"},"records":[{"id":"47","name":"home","type":"A","value":"8.8.8.8","ttl":"300","line_id":"2","line":"默认"}]}`, "", "", "", false, true},
	} {
		t.Run(tc.family+"/"+tc.action+"/"+tc.target, func(t *testing.T) {
			job := ddnsJob{Type: tc.family, Domain: "home.example.com", Zone: "example.com"}
			p := &legacyDNSPod{job: job, token: "1,test-token"}
			var requests []string
			p.client = &http.Client{Transport: ipTestTransport(func(r *http.Request) (*http.Response, error) {
				action := strings.TrimPrefix(r.URL.Path, "/")
				requests = append(requests, action)
				if err := r.ParseForm(); err != nil || r.Method != http.MethodPost || r.URL.Host != "dnsapi.cn" ||
					r.Form.Get("domain") != "example.com" || !strings.EqualFold(r.Form.Get("sub_domain"), "home") ||
					r.Form.Get("record_type") != tc.family || r.Form.Get("record_line_id") != "0" || r.Form.Get("login_token") != p.token {
					t.Fatal("unexpected DNSPod request")
				}
				body := tc.list
				if action != "Record.List" {
					if action != tc.action || r.Form.Get("value") != tc.target || r.Form.Get("ttl") != tc.ttl || r.Form.Get("record_id") != tc.recordID {
						t.Fatal("unexpected DNSPod write")
					}
					body = `{"status":{"code":"1"},"record":{"id":"47"}}`
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			changed, err := updateDNS(context.Background(), p, job, netip.MustParseAddr(tc.target))
			if changed != tc.changed || (err != nil) != tc.failed || len(requests) == 0 || requests[0] != "Record.List" ||
				(len(requests) == 2) != tc.changed || len(requests) > 2 {
				t.Fatalf("changed=%v, error=%v, requests=%v", changed, err, requests)
			}
		})
	}
}

func TestLegacyDNSPodEmbeddedModule(t *testing.T) {
	raw, err := adaptEmbedded([]byte("example.com {\n tls {\n dns dnspod {env.DNSPOD_TOKEN}\n }\n respond \"ok\"\n}\n"))
	if err != nil || !strings.Contains(string(raw), `"name":"dnspod"`) || !strings.Contains(string(raw), `"api_token":"{env.DNSPOD_TOKEN}"`) {
		t.Fatalf("DNSPod.CN module: %s, %v", raw, err)
	}
}
