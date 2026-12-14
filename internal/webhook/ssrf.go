package webhook

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"syscall"
)

// ErrBlockedAddress is returned when a dial targets a forbidden IP.
var ErrBlockedAddress = errors.New("webhook: destination address is not allowed")

func prefixes(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

// Always blocked, even with AllowInsecureTargets: cloud metadata/link-local,
// multicast, unspecified and reserved ranges never make sense as webhook targets.
var alwaysBlocked = prefixes(
	"0.0.0.0/8",          // "this network", unspecified
	"169.254.0.0/16",     // link-local incl. 169.254.169.254 metadata
	"192.0.0.0/24",       // IETF protocol assignments
	"192.0.2.0/24",       // documentation
	"198.51.100.0/24",    // documentation
	"203.0.113.0/24",     // documentation
	"192.88.99.0/24",     // deprecated relay
	"100.100.100.200/32", // Alibaba metadata
	"fd00:ec2::254/128",  // AWS metadata, even in dev
	"64:ff9b::/96",       // NAT64: refuse translation to hidden IPv4 destinations
	"64:ff9b:1::/48",     // local NAT64
	"2002::/16",          // 6to4: hidden IPv4 destination
	"2001::/23",          // IETF special-purpose block (including Teredo/ORCHID)
	"3fff::/20",          // documentation
	"198.18.0.0/15",      // benchmarking
	"224.0.0.0/4",        // multicast
	"240.0.0.0/4",        // reserved + broadcast
	"::/128",             // unspecified
	"fe80::/10",          // link-local
	"ff00::/8",           // multicast
	"100::/64",           // discard-only
	"2001:db8::/32",      // documentation
)

// Blocked unless AllowInsecureTargets (local dev: compose networks are RFC 1918).
var privateBlocked = prefixes(
	"127.0.0.0/8",    // loopback
	"::1/128",        // loopback
	"10.0.0.0/8",     // private
	"172.16.0.0/12",  // private
	"192.168.0.0/16", // private
	"100.64.0.0/10",  // CGNAT
	"fc00::/7",       // unique local (incl. fd00:ec2::254 metadata)
)

// Blocked reports whether ip must not be dialled. IPv4-mapped IPv6 is unmapped first
// so ::ffff:127.0.0.1 cannot sneak past the IPv4 rules.
func Blocked(ip netip.Addr, allowPrivate bool) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.Zone() != "" {
		return true
	}
	if ip.Is6() && netip.MustParsePrefix("::/96").Contains(ip) && ip != netip.IPv6Loopback() {
		return true
	} // deprecated IPv4-compatible addresses
	for _, p := range alwaysBlocked {
		if p.Contains(ip) {
			return true
		}
	}
	if ip.Is6() && !netip.MustParsePrefix("2000::/3").Contains(ip) && !ip.IsPrivate() && !ip.IsLoopback() {
		return true
	} // deny unallocated/site-local IPv6
	if allowPrivate {
		return false
	}
	for _, p := range privateBlocked {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// DialControl returns a net.Dialer.Control that rejects blocked IPs. It runs
// after DNS resolution on the exact address being connected to, which is what
// defeats DNS rebinding (blueprint 4.4). Proxy-based alternative: Stripe's smokescreen.
func DialControl(allowPrivate bool) func(network, address string, c syscall.RawConn) error {
	return func(network, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return fmt.Errorf("%w: %s", ErrBlockedAddress, address)
		}
		if Blocked(ap.Addr(), allowPrivate) {
			return fmt.Errorf("%w: %s", ErrBlockedAddress, ap.Addr())
		}
		return nil
	}
}

func alwaysBlockedAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.Zone() != "" {
		return true
	}
	for _, p := range alwaysBlocked {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func loopbackHost(host string) bool {
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	return ip.IsLoopback() && !alwaysBlockedAddr(ip)
}

// LoopbackURL reports whether raw is an absolute http(s) URL with an explicit
// port whose host is a loopback IP. DNS names, metadata and other private
// networks are false.
func LoopbackURL(raw string) bool { return len(loopbackAllowlist(raw)) == 1 }

// loopbackAllowlist parses raw as an absolute URL and returns its host:port
// when that host is a loopback IP. Anything else, including public names,
// private networks and cloud metadata, yields an empty list (dial nothing).
func loopbackAllowlist(raw string) []netip.AddrPort {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return nil
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil {
		return nil
	}
	ip = ip.Unmap()
	if !ip.IsLoopback() || alwaysBlockedAddr(ip) {
		return nil
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port <= 0 || port > 65535 {
		return nil
	}
	return []netip.AddrPort{netip.AddrPortFrom(ip, uint16(port))}
}

// DialControlLoopback allows only the exact loopback address:port values in
// allowed. Metadata, other loopback ports, private networks and the public
// internet are refused. An empty list refuses every dial. Entries that are
// not loopback are ignored, so a bad allow-list cannot be widened by mistake.
func DialControlLoopback(allowed []netip.AddrPort) func(network, address string, c syscall.RawConn) error {
	exact := make(map[netip.AddrPort]struct{}, len(allowed))
	for _, ap := range allowed {
		ip := ap.Addr().Unmap()
		if !ip.IsValid() || ip.Zone() != "" || !ip.IsLoopback() || alwaysBlockedAddr(ip) || ap.Port() == 0 {
			continue
		}
		exact[netip.AddrPortFrom(ip, ap.Port())] = struct{}{}
	}
	return func(network, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return fmt.Errorf("%w: %s", ErrBlockedAddress, address)
		}
		ip := ap.Addr().Unmap()
		if alwaysBlockedAddr(ip) || !ip.IsLoopback() {
			return fmt.Errorf("%w: %s", ErrBlockedAddress, ip)
		}
		if _, ok := exact[netip.AddrPortFrom(ip, ap.Port())]; !ok {
			return fmt.Errorf("%w: %s", ErrBlockedAddress, ap)
		}
		return nil
	}
}
