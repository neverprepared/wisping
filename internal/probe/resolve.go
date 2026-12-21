// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package probe

import (
	"context"
	"fmt"
	"net/netip"
	"slices"

	"github.com/neverprepared/wisping/internal/config"
)

// Resolver looks a host name up. *net.Resolver satisfies it.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Resolve picks the one address a round will probe. host may be a name or an
// IP literal. family is "auto", "ipv4" or "ipv6"; auto means IPv4 if the name
// has any IPv4 address, otherwise IPv6. Of several candidates the lowest is
// chosen, so a target never flips between addresses from round to round.
// The lookup is abandoned after config.ResolveTimeout.
func Resolve(ctx context.Context, r Resolver, host, family string) (netip.Addr, error) {
	want4 := family == "ipv4" || family == "auto"
	want6 := family == "ipv6" || family == "auto"
	if !want4 && !want6 {
		return netip.Addr{}, fmt.Errorf("resolve %s: unknown family %q", host, family)
	}

	var addrs []netip.Addr
	if literal, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{literal}
	} else {
		network := map[string]string{"auto": "ip", "ipv4": "ip4", "ipv6": "ip6"}[family]
		ctx, cancel := context.WithTimeout(ctx, config.ResolveTimeout)
		defer cancel()
		addrs, err = r.LookupNetIP(ctx, network, host)
		if err != nil {
			return netip.Addr{}, fmt.Errorf("resolve %s: %w", host, err)
		}
	}

	var v4, v6 []netip.Addr
	for _, a := range addrs {
		a = a.Unmap()
		switch {
		case a.Is4() && want4:
			v4 = append(v4, a)
		case a.Is6() && want6:
			v6 = append(v6, a)
		}
	}
	pick := v4
	if len(pick) == 0 {
		pick = v6
	}
	if len(pick) == 0 {
		return netip.Addr{}, fmt.Errorf("resolve %s: no %s address", host, family)
	}
	return slices.MinFunc(pick, netip.Addr.Compare), nil
}
