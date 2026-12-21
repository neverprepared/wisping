// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package probe

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"

	"github.com/neverprepared/wisping/internal/config"
)

// Resolver looks a host name up. *net.Resolver satisfies it.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Resolve picks the one address a round will probe. host may be a name or an
// IP literal. family is "auto", "ipv4" or "ipv6". Of several candidates the
// lowest is chosen, so a target never flips between addresses from round to
// round.
//
// For auto and a name, IPv4 is looked up first and IPv6 is tried only when
// the name has no IPv4 address (an empty answer or a not-found error). Any
// other IPv4 failure fails the resolve rather than silently moving a
// dual-stack target to IPv6 for one round. Both lookups share one
// config.ResolveTimeout budget.
//
// The chosen address must be unicast (config.IsUnicast); a literal or a name
// that yields a multicast, broadcast or unspecified address fails.
func Resolve(ctx context.Context, r Resolver, host, family string) (netip.Addr, error) {
	a, err := resolve(ctx, r, host, family)
	if err == nil && !config.IsUnicast(a) {
		return netip.Addr{}, fmt.Errorf("resolve %s: %s", host, config.NotUnicastError(a))
	}
	return a, err
}

func resolve(ctx context.Context, r Resolver, host, family string) (netip.Addr, error) {
	switch family {
	case "auto", "ipv4", "ipv6":
	default:
		return netip.Addr{}, fmt.Errorf("resolve %s: unknown family %q", host, family)
	}
	noAddr := func() error {
		if family == "auto" {
			return fmt.Errorf("resolve %s: no address", host)
		}
		return fmt.Errorf("resolve %s: no %s address", host, family)
	}

	if literal, err := netip.ParseAddr(host); err == nil {
		a := literal.Unmap()
		if (a.Is4() && family != "ipv6") || (!a.Is4() && family != "ipv4") {
			return a, nil
		}
		return netip.Addr{}, noAddr()
	}

	ctx, cancel := context.WithTimeout(ctx, config.ResolveTimeout)
	defer cancel()

	// lookup returns the lowest address of one IP version, or the zero Addr.
	lookup := func(network string) (netip.Addr, error) {
		addrs, err := r.LookupNetIP(ctx, network, host)
		if err == nil {
			err = ctx.Err() // a resolver that ignored the deadline is not trusted
		}
		if err != nil {
			return netip.Addr{}, err
		}
		var pick []netip.Addr
		for _, a := range addrs {
			a = a.Unmap()
			if a.Is4() == (network == "ip4") {
				pick = append(pick, a)
			}
		}
		if len(pick) == 0 {
			return netip.Addr{}, nil
		}
		return slices.MinFunc(pick, netip.Addr.Compare), nil
	}
	fail := func(err error) (netip.Addr, error) {
		return netip.Addr{}, fmt.Errorf("resolve %s: %w", host, err)
	}

	switch family {
	case "ipv4", "ipv6":
		a, err := lookup(map[string]string{"ipv4": "ip4", "ipv6": "ip6"}[family])
		if err != nil {
			return fail(err)
		}
		if !a.IsValid() {
			return netip.Addr{}, noAddr()
		}
		return a, nil
	}

	a, err := lookup("ip4")
	if err != nil {
		var dnsErr *net.DNSError
		if !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
			return fail(err)
		}
	}
	if a.IsValid() {
		return a, nil
	}
	a, err = lookup("ip6")
	if err != nil {
		return fail(err)
	}
	if !a.IsValid() {
		return netip.Addr{}, noAddr()
	}
	return a, nil
}
