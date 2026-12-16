package netguard

import (
	"errors"
	"net/netip"
	"testing"
)

func TestIsPublic(t *testing.T) {
	tests := map[string]bool{
		"8.8.8.8":          true,
		"2606:4700::1111":  true,
		"127.0.0.1":        false,
		"10.1.2.3":         false,
		"172.16.0.1":       false,
		"192.168.1.1":      false,
		"169.254.169.254":  false, // cloud metadata
		"100.64.0.1":       false,
		"0.0.0.0":          false,
		"255.255.255.255":  false,
		"::1":              false,
		"fe80::1":          false,
		"fc00::1":          false,
		"::ffff:127.0.0.1": false, // IPv4-mapped loopback
		"64:ff9b::a00:1":   false, // NAT64 of 10.0.0.1
		"224.0.0.1":        false,
		"198.51.100.7":     false,
	}
	for in, want := range tests {
		if got := IsPublic(netip.MustParseAddr(in)); got != want {
			t.Errorf("IsPublic(%s) = %v, want %v", in, got, want)
		}
	}
}

func TestCheckURL(t *testing.T) {
	strict := Policy{}
	ok := []string{"https://example.com/hook", "https://8.8.8.8:8443/x"}
	bad := []string{
		"http://example.com/hook", // https required
		"ftp://example.com",
		"https://",
		"https://user:pass@example.com",
		"https://localhost/x",
		"https://api.localhost/x",
		"https://metadata.google.internal/x",
		"https://127.0.0.1/x",
		"https://[::1]/x",
		"https://169.254.169.254/latest",
		"::not a url",
	}
	for _, u := range ok {
		if _, err := strict.CheckURL(u); err != nil {
			t.Errorf("CheckURL(%q) = %v, want ok", u, err)
		}
	}
	for _, u := range bad {
		if _, err := strict.CheckURL(u); err == nil {
			t.Errorf("CheckURL(%q) succeeded, want error", u)
		}
	}
	if _, err := (Policy{AllowPrivate: true}).CheckURL("http://127.0.0.1:9000/x"); err != nil {
		t.Errorf("AllowPrivate rejected local URL: %v", err)
	}
}

func TestControl(t *testing.T) {
	strict := Policy{}
	if err := strict.Control("tcp", "93.184.215.14:443", nil); err != nil {
		t.Errorf("public address refused: %v", err)
	}
	for _, a := range []string{"127.0.0.1:80", "[::1]:443", "10.0.0.5:443", "garbage"} {
		if err := strict.Control("tcp", a, nil); !errors.Is(err, ErrBlocked) {
			t.Errorf("Control(%s) = %v, want ErrBlocked", a, err)
		}
	}
	if err := (Policy{AllowPrivate: true}).Control("tcp", "127.0.0.1:80", nil); err != nil {
		t.Errorf("AllowPrivate refused loopback: %v", err)
	}
}
