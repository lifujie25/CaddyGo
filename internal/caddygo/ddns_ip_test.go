package caddygo

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"syscall"
	"testing"
)

type ipTestTransport func(*http.Request) (*http.Response, error)

func (f ipTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPublicIPSourceFallback(t *testing.T) {
	var requests []string
	client := &http.Client{Transport: ipTestTransport(func(r *http.Request) (*http.Response, error) {
		path := r.URL.Path
		requests = append(requests, path)
		if path == "/refused" {
			return nil, syscall.ECONNREFUSED
		}
		status, body := http.StatusOK, "198.51.100.8\n"
		switch path {
		case "/timeout":
			return nil, context.DeadlineExceeded
		case "/unavailable":
			status = http.StatusServiceUnavailable
		case "/ipv6":
			body = "2400::7"
		case "/private":
			body = "100.64.0.7"
		case "/too-long":
			body += strings.Repeat(" ", 128)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	expected := []string{"/refused", "/timeout", "/unavailable", "/ipv6", "/private", "/too-long", "/ipv4"}
	var endpoints []string
	for _, path := range append(slices.Clone(expected), "/unused") {
		endpoints = append(endpoints, "https://example.test"+path)
	}
	ip, source, err := publicIPFromSources(context.Background(), client, "A", endpoints)
	if err != nil || ip.String() != "198.51.100.8" || !slices.Equal(requests, expected) {
		t.Fatalf("IPv4 fallback got %s, %v, requests %v", ip, err, requests)
	}
	if source != "example.test/ipv4" {
		t.Fatalf("unexpected source %q", source)
	}

	requests = nil
	ip, _, err = publicIPFromSources(context.Background(), client, "AAAA",
		[]string{"https://example.test/ipv4", "https://example.test/ipv6"})
	if err != nil || ip.String() != "2400::7" || !slices.Equal(requests, []string{"/ipv4", "/ipv6"}) {
		t.Fatalf("IPv6 fallback got %s, %v, requests %v", ip, err, requests)
	}
	ip, _, err = publicIPFromSources(context.Background(), client, "AAAA", []string{"https://example.test/ipv4"})
	if ip.IsValid() || err == nil {
		t.Fatalf("IPv4-only source satisfied an IPv6 lookup: %s, %v", ip, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	requests = nil
	if _, _, err := publicIPFromSources(ctx, client, "A", endpoints); !errors.Is(err, context.Canceled) || len(requests) != 0 {
		t.Fatalf("cancelled lookup made requests: %v, %v", err, requests)
	}
}

func TestPublicIPv6FromInterface(t *testing.T) {
	interfaces := []net.Addr{
		&net.IPNet{IP: net.ParseIP("fe80::1"), Mask: net.CIDRMask(64, 128)},
		&net.IPNet{IP: net.ParseIP("fd00::1"), Mask: net.CIDRMask(64, 128)},
		&net.IPNet{IP: net.ParseIP("192.0.2.1").To4(), Mask: net.CIDRMask(24, 32)},
	}
	if ip, err := publicIPv6FromInterface(interfaces, netip.Prefix{}); ip.IsValid() || !errors.Is(err, errNoInterfaceIPv6) {
		t.Fatalf("an interface with no public IPv6 returned %s, %v", ip, err)
	}
	interfaces = append(interfaces, &net.IPNet{IP: net.ParseIP("2400::7"), Mask: net.CIDRMask(64, 128)})
	if ip, err := publicIPv6FromInterface(interfaces, netip.Prefix{}); ip != netip.MustParseAddr("2400::7") || err != nil {
		t.Fatalf("public IPv6 from interface returned %s, %v", ip, err)
	}
	if ip, err := publicIPv6FromInterface(interfaces, netip.MustParsePrefix("2600::/32")); ip.IsValid() || !errors.Is(err, errNoInterfaceIPv6) {
		t.Fatalf("address outside configured prefix returned %s, %v", ip, err)
	}
}
