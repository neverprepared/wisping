// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package probe

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/neverprepared/wisping/internal/config"
)

type fakeResolver struct {
	addrs   []string
	err     error
	block   bool
	network string // records what was asked for
}

func (f *fakeResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	f.network = network
	if f.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.err != nil {
		return nil, f.err
	}
	var out []netip.Addr
	for _, s := range f.addrs {
		a := netip.MustParseAddr(s)
		if network == "ip4" && !a.Unmap().Is4() || network == "ip6" && a.Unmap().Is4() {
			continue
		}
		out = append(out, a)
	}
	return out, nil
}

func TestResolve(t *testing.T) {
	dual := []string{"2001:db8::2", "192.0.2.9", "2001:db8::1", "192.0.2.3"}
	cases := []struct {
		name, host, family string
		addrs              []string
		want               string
		wantNetwork        string
	}{
		{"auto prefers the lowest IPv4", "example.net", "auto", dual, "192.0.2.3", "ip"},
		{"auto falls back to the lowest IPv6", "example.net", "auto", []string{"2001:db8::2", "2001:db8::1"}, "2001:db8::1", "ip"},
		{"ipv4 only", "example.net", "ipv4", dual, "192.0.2.3", "ip4"},
		{"ipv6 only", "example.net", "ipv6", dual, "2001:db8::1", "ip6"},
		{"mapped IPv4 counts as IPv4", "example.net", "auto", []string{"::ffff:192.0.2.7"}, "192.0.2.7", "ip"},
		{"IPv4 literal needs no lookup", "192.0.2.50", "auto", nil, "192.0.2.50", ""},
		{"IPv6 literal needs no lookup", "2001:db8::50", "ipv6", nil, "2001:db8::50", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := &fakeResolver{addrs: c.addrs}
			got, err := Resolve(context.Background(), r, c.host, c.family)
			if err != nil {
				t.Fatal(err)
			}
			if got.String() != c.want {
				t.Errorf("address = %s, want %s", got, c.want)
			}
			if r.network != c.wantNetwork {
				t.Errorf("lookup network = %q, want %q", r.network, c.wantNetwork)
			}
		})
	}
}

func TestResolveErrors(t *testing.T) {
	cases := []struct {
		name, host, family string
		r                  *fakeResolver
		want               string
	}{
		{"lookup failure", "example.net", "auto", &fakeResolver{err: errors.New("no such host")}, "resolve example.net: no such host"},
		{"no address of the family", "example.net", "ipv6", &fakeResolver{addrs: []string{"192.0.2.1"}}, "resolve example.net: no ipv6 address"},
		{"literal of the wrong family", "192.0.2.1", "ipv6", &fakeResolver{}, "resolve 192.0.2.1: no ipv6 address"},
		{"unknown family", "example.net", "ipx", &fakeResolver{}, `unknown family "ipx"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Resolve(context.Background(), c.r, c.host, c.family)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want it to contain %q", err, c.want)
			}
		})
	}
}

func TestResolveGivesUpAfterTheTimeout(t *testing.T) {
	start := time.Now()
	_, err := Resolve(context.Background(), &fakeResolver{block: true}, "example.net", "auto")
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want a deadline error", err)
	}
	if elapsed < config.ResolveTimeout || elapsed > config.ResolveTimeout+time.Second {
		t.Fatalf("gave up after %v, want about %v", elapsed, config.ResolveTimeout)
	}
}

func TestSettingsFor(t *testing.T) {
	snap, err := config.Parse([]byte("targets:\n  gw:\n    probe: icmp\n    host: 192.0.2.1\n    pings: 7\n    spacing: 2s\n"))
	if err != nil {
		t.Fatal(err)
	}
	got := SettingsFor(snap.Targets[0])
	want := RoundSettings{Pings: 7, Spacing: 2 * time.Second, Timeout: 3 * time.Second, ConnectTimeout: 900 * time.Millisecond}
	if got != want {
		t.Fatalf("SettingsFor = %+v, want %+v", got, want)
	}
}
