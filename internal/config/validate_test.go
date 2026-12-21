// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package config

import (
	"strings"
	"testing"
	"time"
)

func icmp(extra string) string {
	return "targets:\n  gw:\n    probe: icmp\n    host: 192.0.2.1\n" + extra
}

func TestValidationErrors(t *testing.T) {
	cases := map[string]struct{ src, want string }{
		"unknown probe": {
			"targets:\n  x:\n    probe: carrier-pigeon\n",
			`x: unknown probe "carrier-pigeon"`},
		"missing required key": {
			"targets:\n  x:\n    probe: tcp\n    host: 192.0.2.1\n",
			`x: the tcp probe requires "port"`},
		"key of another probe": {
			icmp("    url: https://example.com/\n"),
			`gw: "url" is not a setting of the icmp probe`},
		"zero pings": {
			icmp("    pings: 0\n"),
			"gw: pings: must be at least 1"},
		"interval not whole seconds": {
			icmp("    interval: 1500ms\n    pings: 1\n    timeout: 500ms\n"),
			"gw: interval: must be a whole number of seconds"},
		"interval too long": {
			icmp("    interval: 11m\n"),
			"gw: interval: may not exceed 10m"},
		"round does not fit": {
			icmp("    interval: 20s\n"),
			"gw: a round can take up to 24s"},
		"round overflows duration": {
			icmp("    pings: 2600000\n    spacing: 1h\n"),
			"gw: a round cannot fit the 1m0s interval (2600000 pings 1h0m0s apart, 3s timeout)"},
		"spacing alone exceeds interval": {
			icmp("    pings: 2\n    spacing: 2m\n"),
			"gw: a round cannot fit the 1m0s interval"},
		"timeout exceeds interval": {
			icmp("    pings: 1\n    timeout: 2m\n"),
			"gw: a round cannot fit the 1m0s interval"},
		"empty host": {
			"targets:\n  gw:\n    probe: icmp\n    host: \"\"\n",
			`gw: "host" must not be empty`},
		"null host": {
			"targets:\n  gw:\n    probe: icmp\n    host:\n",
			`gw: "host" must not be empty`},
		"whitespace host": {
			"targets:\n  gw:\n    probe: icmp\n    host: \" \"\n",
			`gw: "host" must not be empty`},
		"whitespace url": {
			"targets:\n  x:\n    probe: http\n    url: \"  \"\n",
			`x: "url" must not be empty`},
		"empty query": {
			"targets:\n  x:\n    probe: dns\n    resolver: 192.0.2.53\n    query: \"\"\n",
			`x: "query" must not be empty`},
		"bad family": {
			icmp("    family: ipx\n"),
			`gw: family: must be auto, ipv4 or ipv6`},
		"bad renderer id": {
			icmp("    renderer: \"Smoke Graph\"\n"),
			`gw: renderer: must be lower-case letters, digits and hyphens`},
		"port out of range": {
			"targets:\n  x:\n    probe: tcp\n    host: 192.0.2.1\n    port: 70000\n",
			"x: port: must be between 1 and 65535"},
		"url without scheme": {
			"targets:\n  x:\n    probe: http\n    url: example.com\n",
			"x: url: must be an http or https URL"},
		"unknown rcode": {
			"targets:\n  x:\n    probe: dns\n    resolver: 192.0.2.53\n    query: example.com\n    expect_rcode: MAYBE\n",
			"x: expect_rcode: unknown response code"},
		"unknown query type": {
			"targets:\n  x:\n    probe: dns\n    resolver: 192.0.2.53\n    query: example.com\n    query_type: ZZZ\n",
			"x: query_type: unsupported record type"},
		"multicast icmp host": {
			"targets:\n  gw:\n    probe: icmp\n    host: 224.0.0.1\n",
			"gw: host: 224.0.0.1 is not a unicast address"},
		"broadcast icmp host": {
			"targets:\n  gw:\n    probe: icmp\n    host: 255.255.255.255\n",
			"gw: host: 255.255.255.255 is not a unicast address"},
		"unspecified icmp host": {
			"targets:\n  gw:\n    probe: icmp\n    host: 0.0.0.0\n",
			"gw: host: 0.0.0.0 is not a unicast address"},
		"IPv6 multicast tcp host": {
			"targets:\n  x:\n    probe: tcp\n    host: ff02::1\n    port: 80\n",
			"x: host: ff02::1 is not a unicast address"},
		"unspecified IPv6 tcp host": {
			"targets:\n  x:\n    probe: tcp\n    host: \"::\"\n    port: 80\n",
			"x: host: :: is not a unicast address"},
		"raw retention too short": {
			"storage:\n  retention:\n    raw: 12h\n" + icmp(""),
			"storage.retention.raw: must be at least 1d"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(c.src))
			if err == nil {
				t.Fatal("Parse succeeded, want an error")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %q\nwant it to contain %q", err, c.want)
			}
		})
	}
}

func TestAllErrorsReported(t *testing.T) {
	_, err := Parse([]byte(icmp("    pings: 0\n    family: ipx\n")))
	if err == nil {
		t.Fatal("Parse succeeded, want an error")
	}
	for _, want := range []string{"pings: must be at least 1", "family: must be"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q is missing %q", err, want)
		}
	}
}

func TestWorstCaseRound(t *testing.T) {
	snap := mustParse(t, icmp(""))
	// 2s resolution + 19 gaps of 1s + 3s timeout
	if got := snap.Targets[0].WorstCaseRound(); got != 24*time.Second {
		t.Fatalf("WorstCaseRound = %v, want 24s", got)
	}
}

func TestValidSampleStillParses(t *testing.T) {
	mustParse(t, sample)
}

func TestRollupRetentionFloor(t *testing.T) {
	for name, c := range map[string]struct{ yaml, want string }{
		"medium zero": {"    medium: 0s\n", "storage.retention.medium: must be at least 1d"},
		"long 1ms":    {"    long: 1ms\n", "storage.retention.long: must be at least 1d"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte("storage:\n  retention:\n" + c.yaml + icmp("")))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v\nwant it to contain %q", err, c.want)
			}
		})
	}
	snap := mustParse(t, "storage:\n  retention:\n    medium: 1d\n"+icmp(""))
	if snap.Retention.Medium != 24*time.Hour {
		t.Fatalf("medium retention = %v, want 24h", snap.Retention.Medium)
	}
}
