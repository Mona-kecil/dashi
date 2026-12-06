package config

import (
	"fmt"
	"net/netip"
	"strings"
)

// ParseTrustedNetworks converts management.trusted-networks entries to prefixes.
// A bare IP becomes a single-host prefix. Any invalid entry fails the whole list.
func ParseTrustedNetworks(entries []string) ([]netip.Prefix, error) {
	prefixes := make([]netip.Prefix, 0, len(entries))
	for _, entry := range entries {
		if entry == "" || strings.TrimSpace(entry) != entry {
			return nil, fmt.Errorf("invalid management.trusted-networks entry %q: expected an IP address or CIDR", entry)
		}
		if addr, errAddr := netip.ParseAddr(entry); errAddr == nil {
			addr = addr.Unmap().WithZone("")
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
			continue
		}
		prefix, errPrefix := netip.ParsePrefix(entry)
		if errPrefix != nil {
			return nil, fmt.Errorf("invalid management.trusted-networks entry %q: %w", entry, errPrefix)
		}
		prefixes = append(prefixes, prefix.Masked())
	}
	return prefixes, nil
}
