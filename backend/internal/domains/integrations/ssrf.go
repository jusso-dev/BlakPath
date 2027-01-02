package integrations

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var (
	// ErrDestinationRejected indicates an outbound URL or resolved IP violated
	// BlakPath's public HTTPS SSRF policy.
	ErrDestinationRejected = errors.New("destination rejected")
	// ErrDNSTransient indicates DNS lookup failed transiently and may be retried.
	ErrDNSTransient = errors.New("dns lookup failed")

	blockedHostSuffixes = []string{
		"localhost",
		"local",
		"internal",
		"svc.cluster.local",
		"cluster.local",
	}

	baseBlockedPrefixes = mustParsePrefixes([]string{
		// IPv4 non-global / private / loopback / link-local / CGNAT / multicast / reserved
		"0.0.0.0/8",
		"10.0.0.0/8",
		"100.64.0.0/10",
		"127.0.0.0/8",
		"169.254.0.0/16",
		"172.16.0.0/12",
		"192.168.0.0/16",
		"224.0.0.0/4",
		"240.0.0.0/4",
		// IPv6 non-global / loopback / NAT64 / 6to4 / ULA / link-local / site-local / multicast
		"::/96",
		"64:ff9b::/96",
		"2002::/16",
		"fc00::/7",
		"fd00::/8",
		"fe80::/10",
		"fec0::/10",
		"ff00::/8",
	})

	domainLabelRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
)

// HostResolver resolves a hostname to IP addresses for SSRF validation.
type HostResolver func(ctx context.Context, host string) ([]net.IP, error)

func mustParsePrefixes(raw []string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(raw))
	for _, s := range raw {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

// NormalizeHost lowercases a hostname, trims whitespace, strips IPv6 brackets,
// and strips trailing DNS root dots.
func NormalizeHost(hostname string) string {
	host := strings.ToLower(strings.TrimSpace(hostname))
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	host = strings.TrimRight(host, ".")
	return host
}

// ParseDenyCIDRs parses a comma-separated list of CIDR ranges (WEBHOOK_DENY_CIDRS).
func ParseDenyCIDRs(raw string) ([]netip.Prefix, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	parts := strings.Split(trimmed, ",")
	out := make([]netip.Prefix, 0, len(parts))
	for _, p := range parts {
		item := strings.TrimSpace(p)
		if item == "" {
			continue
		}
		pfx, err := netip.ParsePrefix(item)
		if err != nil {
			return nil, ErrDestinationRejected
		}
		out = append(out, pfx)
	}
	return out, nil
}

// IsBlockedIP reports whether ip is private, loopback, link-local, non-global,
// or matched by any CIDR in denyCIDRs. Malformed denyCIDRs fail closed (true).
func IsBlockedIP(ip net.IP, denyCIDRs string) bool {
	if ip == nil {
		return true
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	// Unmap ::ffff:a.b.c.d so IPv4 rules apply to IPv4-mapped IPv6 literals.
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsLoopback() || addr.IsUnspecified() ||
		addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() || addr.IsPrivate() {
		return true
	}
	for _, pfx := range baseBlockedPrefixes {
		if pfx.Contains(addr) {
			return true
		}
	}
	extra, err := ParseDenyCIDRs(denyCIDRs)
	if err != nil {
		return true
	}
	for _, pfx := range extra {
		if pfx.Contains(addr) {
			return true
		}
	}
	return false
}

// IsBlockedHostname reports whether hostname matches a blocked internal/local suffix.
func IsBlockedHostname(hostname string) bool {
	host := NormalizeHost(hostname)
	if host == "" {
		return true
	}
	if net.ParseIP(host) != nil {
		return false
	}
	for _, suffix := range blockedHostSuffixes {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

// ValidatePublicHTTPSURL performs synchronous URL validation: HTTPS scheme,
// no userinfo, non-empty host, no blocked local/internal suffix, no private IP
// literal, and multi-label hostname.
func ValidatePublicHTTPSURL(raw, denyCIDRs string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil {
		return nil, ErrDestinationRejected
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return nil, ErrDestinationRejected
	}
	if u.User != nil {
		return nil, ErrDestinationRejected
	}
	host := NormalizeHost(u.Hostname())
	if host == "" {
		return nil, ErrDestinationRejected
	}
	if ip := net.ParseIP(host); ip != nil {
		if IsBlockedIP(ip, denyCIDRs) {
			return nil, ErrDestinationRejected
		}
		return u, nil
	}
	if IsBlockedHostname(host) || !strings.Contains(host, ".") {
		return nil, ErrDestinationRejected
	}
	return u, nil
}

// DefaultHostResolver resolves host via net.DefaultResolver.
func DefaultHostResolver(ctx context.Context, host string) ([]net.IP, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: %v", ErrDNSTransient, err)
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		if a.IP != nil {
			ips = append(ips, a.IP)
		}
	}
	return ips, nil
}

// ResolvePublicAddresses resolves host and verifies EVERY returned address is a
// public, non-blocked IP. Any private/blocked IP rejects the entire host.
func ResolvePublicAddresses(ctx context.Context, hostname, denyCIDRs string, resolver HostResolver) ([]net.IP, error) {
	host := NormalizeHost(hostname)
	if host == "" || IsBlockedHostname(host) {
		return nil, ErrDestinationRejected
	}
	if ip := net.ParseIP(host); ip != nil {
		if IsBlockedIP(ip, denyCIDRs) {
			return nil, ErrDestinationRejected
		}
		return []net.IP{ip}, nil
	}
	if !strings.Contains(host, ".") {
		return nil, ErrDestinationRejected
	}
	if resolver == nil {
		resolver = DefaultHostResolver
	}
	ips, err := resolver(ctx, host)
	if err != nil {
		if errors.Is(err, ErrDestinationRejected) || errors.Is(err, ErrDNSTransient) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %v", ErrDNSTransient, err)
	}
	if len(ips) == 0 {
		return nil, ErrDestinationRejected
	}
	for _, ip := range ips {
		if IsBlockedIP(ip, denyCIDRs) {
			return nil, ErrDestinationRejected
		}
	}
	return ips, nil
}

// AssertPublicHTTPSDestination validates raw as a public HTTPS URL and resolves
// its DNS addresses to confirm none are private/non-global.
func AssertPublicHTTPSDestination(ctx context.Context, raw, denyCIDRs string, resolver HostResolver) ([]net.IP, error) {
	u, err := ValidatePublicHTTPSURL(raw, denyCIDRs)
	if err != nil {
		return nil, err
	}
	return ResolvePublicAddresses(ctx, u.Hostname(), denyCIDRs, resolver)
}

// SafeDialContext returns a DialContext function that re-validates DNS at
// connect time and dials the verified IP directly so DNS rebinding cannot reach
// private/internal networks.
func SafeDialContext(denyCIDRs string, resolver HostResolver) func(ctx context.Context, network, addr string) (net.Conn, error) {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, ErrDestinationRejected
		}
		ips, err := ResolvePublicAddresses(ctx, host, denyCIDRs, resolver)
		if err != nil {
			return nil, err
		}
		// Prefer IPv4 if available, matching Node webhook dispatcher.
		chosen := ips[0]
		for _, ip := range ips {
			if ip.To4() != nil {
				chosen = ip
				break
			}
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(chosen.String(), port))
	}
}

// IsValidDomain reports whether raw is a syntactically valid DNS domain
// (lowercase ASCII labels separated by dots, at least two labels, <=253 chars).
func IsValidDomain(raw string) bool {
	d := strings.ToLower(strings.TrimSpace(raw))
	if d == "" || len(d) > 253 || !strings.Contains(d, ".") || strings.HasPrefix(d, ".") || strings.HasSuffix(d, ".") {
		return false
	}
	if net.ParseIP(d) != nil {
		return false
	}
	labels := strings.Split(d, ".")
	if len(labels) < 2 {
		return false
	}
	for _, lbl := range labels {
		if !domainLabelRe.MatchString(lbl) {
			return false
		}
	}
	return true
}

// ValidateSSOIssuer validates an OIDC issuer URL: public HTTPS, non-private IP,
// and single-tenant enforcement for Microsoft Entra ID (refusing /common,
// /organizations, /consumers, or /{tenantid} multi-tenant endpoints).
func ValidateSSOIssuer(raw, providerKey, denyCIDRs string) error {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 0 || len(trimmed) > 500 {
		return ErrDestinationRejected
	}
	u, err := ValidatePublicHTTPSURL(trimmed, denyCIDRs)
	if err != nil {
		return err
	}
	host := NormalizeHost(u.Hostname())
	isEntra := strings.EqualFold(strings.TrimSpace(providerKey), "entra") ||
		host == "login.microsoftonline.com" ||
		strings.HasSuffix(host, ".microsoftonline.com") ||
		host == "sts.windows.net"
	if isEntra {
		segs := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(segs) == 0 || segs[0] == "" {
			return ErrDestinationRejected
		}
		tenantSeg := strings.ToLower(segs[0])
		switch tenantSeg {
		case "common", "organizations", "consumers", "{tenantid}":
			return ErrDestinationRejected
		}
	}
	return nil
}
