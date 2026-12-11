package webhook

import (
	"errors"
	"fmt"
	"net/netip"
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
