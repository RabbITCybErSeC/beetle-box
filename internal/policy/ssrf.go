package policy

import "net/netip"

var blockedIPv4Prefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "This host on this network" (RFC 1122)
	netip.MustParsePrefix("10.0.0.0/8"),      // RFC 1918 private
	netip.MustParsePrefix("100.64.0.0/10"),   // CGNAT (RFC 6598)
	netip.MustParsePrefix("127.0.0.0/8"),     // Loopback
	netip.MustParsePrefix("169.254.0.0/16"),  // Link-local / cloud metadata
	netip.MustParsePrefix("172.16.0.0/12"),   // RFC 1918 private
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF Protocol Assignments (incl. 192.0.0.192)
	netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1
	netip.MustParsePrefix("192.168.0.0/16"),  // RFC 1918 private
	netip.MustParsePrefix("198.18.0.0/15"),   // Benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3
	netip.MustParsePrefix("224.0.0.0/4"),     // Multicast
	netip.MustParsePrefix("240.0.0.0/4"),     // Reserved / broadcast (includes 255.255.255.255/32)
}

var blockedIPv6Prefixes = []netip.Prefix{
	netip.MustParsePrefix("::/128"),      // Unspecified
	netip.MustParsePrefix("::1/128"),     // Loopback
	netip.MustParsePrefix("100::/64"),    // Discard-Only
	netip.MustParsePrefix("2001::/32"),   // Teredo
	netip.MustParsePrefix("2001:2::/48"), // Benchmarking
	netip.MustParsePrefix("2001:db8::/32"), // Documentation
	netip.MustParsePrefix("fc00::/7"),    // Unique Local Address (ULA)
	netip.MustParsePrefix("fe80::/10"),   // Link-local unicast
	netip.MustParsePrefix("fec0::/10"),   // Deprecated site-local
	netip.MustParsePrefix("ff00::/8"),    // Multicast
}

var (
	ipv4CompatiblePrefix = netip.MustParsePrefix("::/96")
	ipv4TranslatedPrefix = netip.MustParsePrefix("::ffff:0:0:0/96") // Deprecated SIIT (RFC 2765)
	nat64WellKnownPrefix = netip.MustParsePrefix("64:ff9b::/96")
	nat64LocalPrefix     = netip.MustParsePrefix("64:ff9b:1::/48")
	sixToFourPrefix      = netip.MustParsePrefix("2002::/16")
)

// IsBlockedIP reports whether addr is a non-public or special-purpose IP that
// must be denied to prevent SSRF, including IANA special-purpose ranges, zoned
// IPv6 addresses, and IPv6 addresses embedding blocked IPv4 targets.
func IsBlockedIP(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return true
	}

	// Unmap ::ffff:x.x.x.x so IPv4-mapped IPv6 addresses cannot bypass IPv4 checks.
	addr = addr.Unmap()

	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() {
		return true
	}

	if addr.Is4() {
		for _, prefix := range blockedIPv4Prefixes {
			if prefix.Contains(addr) {
				return true
			}
		}
		return false
	}

	for _, prefix := range blockedIPv6Prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}

	raw := addr.As16()
	switch {
	case ipv4CompatiblePrefix.Contains(addr),
		ipv4TranslatedPrefix.Contains(addr),
		nat64WellKnownPrefix.Contains(addr),
		nat64LocalPrefix.Contains(addr):
		embedded := netip.AddrFrom4([4]byte(raw[12:16]))
		return IsBlockedIP(embedded)
	case sixToFourPrefix.Contains(addr):
		embedded := netip.AddrFrom4([4]byte(raw[2:6]))
		return IsBlockedIP(embedded)
	}

	return false
}
