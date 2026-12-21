// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package config

import (
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	// ResolveTimeout bounds name resolution before each round.
	ResolveTimeout = 2 * time.Second
	// MaxInterval is the longest probe interval supported in v1.
	MaxInterval = 10 * time.Minute
)

// probeKeys lists the target-specific keys each probe accepts.
var probeKeys = map[string][]string{
	"icmp": {"host"},
	"tcp":  {"host", "port"},
	"dns":  {"resolver", "query", "query_type", "expect_rcode"},
	"http": {"url"},
}

var probeRequired = map[string][]string{
	"icmp": {"host"},
	"tcp":  {"host", "port"},
	"dns":  {"resolver", "query"},
	"http": {"url"},
}

var rcodes = []string{"NOERROR", "FORMERR", "SERVFAIL", "NXDOMAIN", "NOTIMP", "REFUSED"}

var queryTypes = []string{"A", "AAAA", "CNAME", "MX", "NS", "PTR", "SOA", "SRV", "TXT"}

var rendererRe = regexp.MustCompile(`^[a-z0-9-]+$`)

// IsUnicast reports whether a is an address of one host: not multicast, not
// unspecified and not the IPv4 limited broadcast. A probe to anything else
// would measure something other than a target.
func IsUnicast(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsValid() && !a.IsMulticast() && !a.IsUnspecified() &&
		a != netip.AddrFrom4([4]byte{255, 255, 255, 255})
}

// NotUnicastError is the error for an address that IsUnicast rejects.
func NotUnicastError(a netip.Addr) string {
	return fmt.Sprintf("%s is not a unicast address", a.Unmap())
}

// WorstCaseRound is the longest a round for this target can take: name
// resolution, then pings sent Spacing apart, then the last one timing out.
func (t *Target) WorstCaseRound() time.Duration {
	s := t.Settings
	return ResolveTimeout + time.Duration(s.Pings-1)*s.Spacing + s.Timeout
}

// stringField returns the value of a string-valued target key.
func (t *Target) stringField(key string) string {
	switch key {
	case "host":
		return t.Host
	case "resolver":
		return t.Resolver
	case "query":
		return t.Query
	case "url":
		return t.URL
	}
	return ""
}

// roundCanFit reports whether a round could possibly fit the interval, using
// comparisons that cannot overflow. It must pass before WorstCaseRound is
// called, because that multiplies unbounded user values. Settings must already
// be known to have Pings >= 1 and positive durations.
func roundCanFit(s Settings) bool {
	if s.Timeout > s.Interval {
		return false
	}
	if s.Pings > 1 && s.Spacing > s.Interval {
		return false
	}
	return int64(s.Pings-1) <= int64(s.Interval/s.Spacing)
}

func (p *parser) validate(snap *Snapshot) {
	for _, tier := range []struct {
		name string
		d    time.Duration
	}{
		{"raw", snap.Retention.Raw},
		{"medium", snap.Retention.Medium},
		{"long", snap.Retention.Long},
	} {
		if tier.d < 24*time.Hour {
			p.errf("storage.retention.%s: must be at least 1d", tier.name)
		}
	}
	for _, t := range snap.Targets {
		p.validateTarget(t)
	}
}

func (p *parser) validateTarget(t *Target) {
	allowed, known := probeKeys[t.Probe]
	if !known {
		p.errf("%s: unknown probe %q (use icmp, tcp, dns or http)", t.ID, t.Probe)
		return
	}

	present := make([]string, 0, len(t.set))
	for key := range t.set {
		present = append(present, key)
	}
	sort.Strings(present)
	for _, key := range present {
		if targetKeys[key] && key != "probe" && !slices.Contains(allowed, key) {
			p.errf("%s: %q is not a setting of the %s probe", t.ID, key, t.Probe)
		}
	}
	for _, key := range probeRequired[t.Probe] {
		if !t.set[key] {
			p.errf("%s: the %s probe requires %q", t.ID, t.Probe, key)
		} else if key != "port" && strings.TrimSpace(t.stringField(key)) == "" {
			p.errf("%s: %q must not be empty", t.ID, key)
		}
	}

	s := t.Settings
	sane := true
	if s.Pings < 1 {
		p.errf("%s: pings: must be at least 1", t.ID)
		sane = false
	}
	if s.Spacing <= 0 || s.Timeout <= 0 || s.ConnectTimeout <= 0 {
		p.errf("%s: spacing, timeout and connect_timeout must be greater than zero", t.ID)
		sane = false
	}
	switch {
	case s.Interval < time.Second || s.Interval%time.Second != 0:
		p.errf("%s: interval: must be a whole number of seconds", t.ID)
	case s.Interval > MaxInterval:
		p.errf("%s: interval: may not exceed 10m", t.ID)
	case sane && !roundCanFit(s):
		p.errf("%s: a round cannot fit the %s interval (%d pings %s apart, %s timeout)",
			t.ID, s.Interval, s.Pings, s.Spacing, s.Timeout)
	case sane && t.WorstCaseRound() > s.Interval:
		p.errf("%s: a round can take up to %s (%s name resolution, %d pings %s apart, %s timeout), which does not fit the %s interval",
			t.ID, t.WorstCaseRound(), ResolveTimeout, s.Pings, s.Spacing, s.Timeout, s.Interval)
	}
	if !slices.Contains([]string{"auto", "ipv4", "ipv6"}, s.Family) {
		p.errf("%s: family: must be auto, ipv4 or ipv6", t.ID)
	}
	if !rendererRe.MatchString(s.Renderer) {
		p.errf("%s: renderer: must be lower-case letters, digits and hyphens", t.ID)
	}

	// A host name is checked when it resolves, before each round.
	if t.Probe == "icmp" || t.Probe == "tcp" {
		if a, err := netip.ParseAddr(t.Host); err == nil && !IsUnicast(a) {
			p.errf("%s: host: %s", t.ID, NotUnicastError(a))
		}
	}

	switch t.Probe {
	case "tcp":
		if t.set["port"] && (t.Port < 1 || t.Port > 65535) {
			p.errf("%s: port: must be between 1 and 65535", t.ID)
		}
	case "dns":
		if !slices.Contains(rcodes, t.ExpectRcode) {
			p.errf("%s: expect_rcode: unknown response code %q", t.ID, t.ExpectRcode)
		}
		if !slices.Contains(queryTypes, t.QueryType) {
			p.errf("%s: query_type: unsupported record type %q", t.ID, t.QueryType)
		}
	case "http":
		if t.set["url"] {
			u, err := url.Parse(t.URL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				p.errf("%s: url: must be an http or https URL", t.ID)
			}
		}
	}
}
