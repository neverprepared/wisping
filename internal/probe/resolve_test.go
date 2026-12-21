// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package probe

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neverprepared/wisping/internal/config"
)

type fakeResolver struct {
	addrs []string
	err   error
	errs  map[string]error // per-network error, consulted before err
	block bool
	late  bool     // ignore the context, answer only once it has ended
	asked []string // every network asked for, in order
}

func (f *fakeResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	f.asked = append(f.asked, network)
	if f.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.late {
		<-ctx.Done()
	} else if e := f.errs[network]; e != nil {
		return nil, e
	} else if f.err != nil {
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
		{"auto prefers the lowest IPv4", "example.net", "auto", dual, "192.0.2.3", "ip4"},
		{"auto falls back to the lowest IPv6", "example.net", "auto", []string{"2001:db8::2", "2001:db8::1"}, "2001:db8::1", "ip4"},
		{"ipv4 only", "example.net", "ipv4", dual, "192.0.2.3", "ip4"},
		{"ipv6 only", "example.net", "ipv6", dual, "2001:db8::1", "ip6"},
		{"mapped IPv4 counts as IPv4", "example.net", "auto", []string{"::ffff:192.0.2.7"}, "192.0.2.7", "ip4"},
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
			first := ""
			if len(r.asked) > 0 {
				first = r.asked[0]
			}
			if first != c.wantNetwork {
				t.Errorf("first lookup network = %q, want %q", first, c.wantNetwork)
			}
		})
	}
}

func TestResolveAutoNeverFlipsFamilyOnTransientFailure(t *testing.T) {
	v6 := []string{"2001:db8::2", "2001:db8::1"}
	cases := []struct {
		name      string
		r         *fakeResolver
		want      string // empty means an error is expected
		wantAsked []string
	}{
		{"transient ip4 error does not fall back", &fakeResolver{addrs: v6,
			errs: map[string]error{"ip4": &net.DNSError{Err: "server misbehaving", IsTemporary: true}}}, "", []string{"ip4"}},
		{"ip4 not found falls back to ip6", &fakeResolver{addrs: v6,
			errs: map[string]error{"ip4": &net.DNSError{Err: "no such host", IsNotFound: true}}}, "2001:db8::1", []string{"ip4", "ip6"}},
		{"empty ip4 answer falls back to ip6", &fakeResolver{addrs: v6}, "2001:db8::1", []string{"ip4", "ip6"}},
		{"ip4 present never asks for ip6", &fakeResolver{addrs: append([]string{"192.0.2.9", "192.0.2.3"}, v6...)}, "192.0.2.3", []string{"ip4"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Resolve(context.Background(), c.r, "example.net", "auto")
			if c.want == "" {
				if err == nil {
					t.Fatalf("got %s, want an error", got)
				}
			} else if err != nil || got.String() != c.want {
				t.Fatalf("got %v, %v; want %s", got, err, c.want)
			}
			if !slices.Equal(c.r.asked, c.wantAsked) {
				t.Fatalf("asked %v, want %v", c.r.asked, c.wantAsked)
			}
		})
	}
}

func TestResolveRejectsALateAnswer(t *testing.T) {
	_, err := Resolve(context.Background(), &fakeResolver{late: true, addrs: []string{"192.0.2.1"}}, "example.net", "auto")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want a deadline error", err)
	}
}

func TestResolveNoAddressWording(t *testing.T) {
	_, err := Resolve(context.Background(), &fakeResolver{}, "example.net", "auto")
	if err == nil || err.Error() != "resolve example.net: no address" {
		t.Fatalf("error = %v", err)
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

// A broadcast, multicast or unspecified address is not one host, and a probe
// to it would measure something other than a target.
func TestResolveRejectsNonUnicast(t *testing.T) {
	cases := []struct {
		name, host, family string
		addrs              []string
		bad                string
	}{
		{"multicast literal", "224.0.0.1", "auto", nil, "224.0.0.1"},
		{"limited broadcast literal", "255.255.255.255", "auto", nil, "255.255.255.255"},
		{"mapped broadcast literal", "::ffff:255.255.255.255", "auto", nil, "255.255.255.255"},
		{"unspecified IPv4 literal", "0.0.0.0", "ipv4", nil, "0.0.0.0"},
		{"IPv6 multicast literal", "ff02::1", "ipv6", nil, "ff02::1"},
		{"unspecified IPv6 literal", "::", "auto", nil, "::"},
		{"name resolving to multicast", "example.net", "auto", []string{"224.0.0.1"}, "224.0.0.1"},
		{"name resolving to mapped broadcast", "example.net", "ipv4", []string{"::ffff:255.255.255.255"}, "255.255.255.255"},
		{"name resolving to IPv6 multicast", "example.net", "ipv6", []string{"ff05::2"}, "ff05::2"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Resolve(context.Background(), &fakeResolver{addrs: c.addrs}, c.host, c.family)
			if err == nil {
				t.Fatalf("Resolve = %s, want an error", got)
			}
			want := "resolve " + c.host + ": " + c.bad + " is not a unicast address"
			if err.Error() != want {
				t.Fatalf("error = %q, want %q", err, want)
			}
		})
	}
}
