// Package netguard (R7) stops Hookline from being used to reach private networks
// (server-side request forgery). Endpoint URLs are checked when they are
// saved, and every outgoing connection is checked again at dial time, after
// DNS resolution, so a hostname that later resolves to 10.0.0.1 or
// 169.254.169.254 (DNS rebinding) is still refused.
package netguard

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
)

// ErrBlocked is returned for addresses Hookline must never call.
var ErrBlocked = errors.New("netguard: destination address is not allowed")

// blocked lists ranges that are not publicly routable. netip's helpers cover
// loopback, private, link-local and multicast; the rest are added here.
var blocked = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "this network"
	netip.MustParsePrefix("100.64.0.0/10"),   // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved, incl. broadcast
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64 can map to private IPv4
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
}

// IsPublic reports whether addr is a publicly routable unicast address.
func IsPublic(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsUnspecified() || addr.IsLoopback() || addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() || addr.IsMulticast() {
		return false
	}
	for _, p := range blocked {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}

// Policy decides which endpoint URLs and connections are allowed.
type Policy struct {
	// AllowPrivate turns the network checks off (local development only).
	AllowPrivate bool
}

// CheckURL validates an endpoint URL before it is stored.
func (p Policy) CheckURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %w", err)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, errors.New("URL scheme must be http or https")
	}
	if u.Host == "" || u.Hostname() == "" {
		return nil, errors.New("URL must include a host")
	}
	if u.User != nil {
		return nil, errors.New("URL must not contain credentials")
	}
	if len(raw) > 2048 {
		return nil, errors.New("URL must be at most 2048 characters")
	}
	if p.AllowPrivate {
		return u, nil
	}
	if u.Scheme != "https" {
		return nil, errors.New("URL must use https")
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".internal") {
		return nil, ErrBlocked
	}
	if addr, err := netip.ParseAddr(host); err == nil && !IsPublic(addr) {
		return nil, ErrBlocked
	}
	return u, nil
}

// Control is a net.Dialer Control hook that refuses non-public addresses.
// It runs after DNS resolution, on the exact IP being connected to.
func (p Policy) Control(_, address string, _ syscall.RawConn) error {
	if p.AllowPrivate {
		return nil
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrBlocked, err)
	}
	if !IsPublic(ap.Addr()) {
		return fmt.Errorf("%w: %s", ErrBlocked, ap.Addr())
	}
	return nil
}

// Dialer returns a dialer that enforces the policy on every connection.
func (p Policy) Dialer() *net.Dialer {
	return &net.Dialer{Control: p.Control}
}
