// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

const sample = `
server:
  allowed_hosts: [monitor.example.net]
defaults:
  interval: 60s
  pings: 20
storage:
  retention:
    raw: 30d
targets:
  europe:
    title: Europe
    interval: 120s
    dns:
      probe: dns
      resolver: 1.1.1.1
      query: example.com
    web:
      probe: http
      url: https://example.com/
      interval: 300s
      renderer: percentiles
  gateway:
    probe: icmp
    host: 192.168.1.1
`

func mustParse(t *testing.T, src string) *Snapshot {
	t.Helper()
	snap, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	return snap
}

func target(t *testing.T, snap *Snapshot, id string) *Target {
	t.Helper()
	for _, tg := range snap.Targets {
		if tg.ID == id {
			return tg
		}
	}
	t.Fatalf("no target %q in %d targets", id, len(snap.Targets))
	return nil
}

func TestParseSample(t *testing.T) {
	snap := mustParse(t, sample)

	if got := strings.Join(snap.AllowedHosts, ","); got != "monitor.example.net" {
		t.Errorf("AllowedHosts = %q", got)
	}
	want := Retention{Raw: 30 * 24 * time.Hour, Medium: 365 * 24 * time.Hour, Long: 5 * 365 * 24 * time.Hour}
	if snap.Retention != want {
		t.Errorf("Retention = %+v, want %+v", snap.Retention, want)
	}

	var ids []string
	for _, tg := range snap.Targets {
		ids = append(ids, tg.ID)
	}
	if got := strings.Join(ids, " "); got != "europe/dns europe/web gateway" {
		t.Errorf("target IDs = %q", got)
	}
}

func TestInheritance(t *testing.T) {
	snap := mustParse(t, sample)

	dns := target(t, snap, "europe/dns")
	if dns.Settings.Interval != 120*time.Second {
		t.Errorf("europe/dns interval = %v, want the group's 120s", dns.Settings.Interval)
	}
	if dns.Settings.Pings != 20 || dns.Settings.Renderer != "smoke" {
		t.Errorf("europe/dns settings = %+v", dns.Settings)
	}
	if dns.Resolver != "1.1.1.1" || dns.Query != "example.com" || dns.QueryType != "A" || dns.ExpectRcode != "NOERROR" {
		t.Errorf("europe/dns fields = %+v", dns)
	}

	web := target(t, snap, "europe/web")
	if web.Settings.Interval != 300*time.Second || web.Settings.Renderer != "percentiles" {
		t.Errorf("europe/web settings = %+v", web.Settings)
	}
	if web.Settings.Pings != 20 {
		t.Errorf("europe/web pings = %d, want 20 from defaults", web.Settings.Pings)
	}

	gw := target(t, snap, "gateway")
	want := Settings{
		Interval: 60 * time.Second, Pings: 20, Spacing: time.Second,
		Timeout: 3 * time.Second, ConnectTimeout: 900 * time.Millisecond,
		Family: "auto", Renderer: "smoke",
	}
	if gw.Settings != want {
		t.Errorf("gateway settings = %+v, want %+v", gw.Settings, want)
	}
}

func TestProbeDefaultPings(t *testing.T) {
	snap := mustParse(t, `
targets:
  web:
    probe: http
    url: https://example.com/
  gw:
    probe: icmp
    host: 192.0.2.1
`)
	if got := target(t, snap, "web").Settings.Pings; got != 5 {
		t.Errorf("http pings = %d, want the probe default 5", got)
	}
	if got := target(t, snap, "gw").Settings.Pings; got != 20 {
		t.Errorf("icmp pings = %d, want 20", got)
	}
}

func TestTreeKeepsFileOrder(t *testing.T) {
	snap := mustParse(t, sample)
	if len(snap.Root.Groups) != 1 || snap.Root.Groups[0].ID != "europe" || snap.Root.Groups[0].Title != "Europe" {
		t.Fatalf("root groups = %+v", snap.Root.Groups)
	}
	if len(snap.Root.Targets) != 1 || snap.Root.Targets[0].ID != "gateway" {
		t.Fatalf("root targets = %+v", snap.Root.Targets)
	}
	eu := snap.Root.Groups[0]
	if len(eu.Targets) != 2 || eu.Targets[0].ID != "europe/dns" || eu.Targets[1].ID != "europe/web" {
		t.Fatalf("europe targets = %+v", eu.Targets)
	}
}

func TestStructuralErrors(t *testing.T) {
	cases := map[string]struct{ src, want string }{
		"unknown top-level key": {"bogus: 1\ntargets: {}\n", "bogus"},
		"typo of a setting": {`
targets:
  gw:
    probe: icmp
    host: 192.0.2.1
    intervall: 60s
`, `gw: a target cannot have child nodes (found "intervall")`},
		"scalar child of group": {`
targets:
  europe:
    intervall: 60s
`, `europe/intervall: not a known setting, and not a mapping`},
		"probe key on a group": {`
targets:
  europe:
    host: 192.0.2.1
    gw:
      probe: icmp
      host: 192.0.2.1
`, `europe: "host" is only valid on a target`},
		"bad duration": {`
defaults:
  interval: soon
targets: {}
`, `defaults: interval: invalid duration "soon"`},
		"non-setting in defaults": {`
defaults:
  host: 192.0.2.1
targets: {}
`, `defaults: "host" cannot be set here`},
		"bad node name": {`
targets:
  "a b":
    probe: icmp
    host: 192.0.2.1
`, `"a b": node names may only contain`},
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

func TestEmptyNodeIsAnError(t *testing.T) {
	_, err := Parse([]byte("targets:\n  europe:\n"))
	if err == nil {
		t.Fatal("Parse succeeded, want an error")
	}
	want := "europe: empty node: add child nodes, or a probe key to make it a target"
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %q\nwant it to contain %q", err, want)
	}
}

func TestZeroTargetsIsValid(t *testing.T) {
	for name, src := range map[string]string{
		"empty file":      "",
		"missing targets": "defaults:\n  pings: 10\n",
		"null targets":    "targets:\n",
	} {
		t.Run(name, func(t *testing.T) {
			snap := mustParse(t, src)
			if snap.Root == nil || len(snap.Targets) != 0 {
				t.Fatalf("snapshot = %+v, want a non-nil Root and no targets", snap)
			}
		})
	}
}

func TestDuplicateKeyIsAnError(t *testing.T) {
	_, err := Parse([]byte(`
targets:
  gw:
    probe: icmp
    host: 192.0.2.1
  gw:
    probe: icmp
    host: 192.0.2.2
`))
	if err == nil {
		t.Fatal("Parse succeeded, want an error for a duplicated key")
	}
}

func TestOutOfRangeIntegers(t *testing.T) {
	huge := "18446744073709551615"
	for name, src := range map[string]string{
		"pings": "defaults:\n  pings: " + huge + "\ntargets: {}\n",
		"port":  "targets:\n  t:\n    probe: tcp\n    host: 192.0.2.1\n    port: " + huge + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(src))
			if err == nil || !strings.Contains(err.Error(), name+": must be a whole number") {
				t.Fatalf("error = %v, want %q error", err, name+": must be a whole number")
			}
		})
	}
}

func TestScalarValuesAreStrict(t *testing.T) {
	cases := map[string]struct{ src, want string }{
		"group child named title holding a target": {`
targets:
  europe:
    title:
      probe: icmp
      host: 192.0.2.1
    gw:
      probe: icmp
      host: 192.0.2.1
`, `europe: title: must be a string (quote it)`},
		"mapping as host": {`
targets:
  gw:
    probe: icmp
    host: {x: 1}
`, `gw: host: must be a string (quote it)`},
		"sequence as title": {`
targets:
  gw:
    probe: icmp
    host: 192.0.2.1
    title: [a, b]
`, `gw: title: must be a string (quote it)`},
		"number as query": {`
targets:
  x:
    probe: dns
    resolver: 192.0.2.53
    query: 123
`, `x: query: must be a string (quote it)`},
		"mapping as renderer": {`
defaults:
  renderer: {a: b}
targets: {}
`, `defaults: renderer: must be a string (quote it)`},
		"bare number as duration": {`
targets:
  gw:
    probe: icmp
    host: 192.0.2.1
    interval: 60
`, `gw: interval: must be a string (quote it)`},
		"mapping as pings": {`
defaults:
  pings: {a: 1}
targets: {}
`, `defaults: pings: must be a whole number`},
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

// specExample is the example from section 6 "Configuration" of
// docs/superpowers/specs/2026-12-21-wisping-design.md, copied verbatim.
const specExample = `
server:
  allowed_hosts: [monitor.example.net]   # extra Host values, for a reverse proxy

defaults:
  interval: 60s
  pings: 20

storage:
  retention:
    raw: 30d
    medium: 1y
    long: 5y

targets:
  europe:
    title: Europe
    dns:
      probe: dns
      resolver: 1.1.1.1
      query: example.com
    web:
      probe: http
      url: https://example.com/
      interval: 300s
      renderer: percentiles
  gateway:
    probe: icmp
    host: 192.168.1.1
`

func TestSpecExampleParses(t *testing.T) {
	snap := mustParse(t, specExample)
	if len(snap.Targets) != 3 {
		t.Fatalf("%d targets, want 3", len(snap.Targets))
	}
	web := target(t, snap, "europe/web")
	if web.Settings.Renderer != "percentiles" {
		t.Errorf("europe/web renderer = %q, want percentiles", web.Settings.Renderer)
	}
	// defaults sets pings: 20, which overrides the http probe's own default
	// of 5; TestProbeDefaultPings shows 5 applies when nothing sets pings.
	if web.Settings.Pings != 20 {
		t.Errorf("europe/web pings = %d, want 20 from defaults", web.Settings.Pings)
	}
}

// TestSameProbing changes each exported field of a Target in turn. It walks
// the struct by reflection so a field added later cannot be forgotten: it
// must either change the answer or be listed as display-only here.
func TestSameProbing(t *testing.T) {
	base := Target{
		ID: "a/b", Title: "B", Probe: "icmp", Host: "192.0.2.1", Port: 80,
		Resolver: "192.0.2.53", Query: "example.com", QueryType: "A", ExpectRcode: "NOERROR",
		URL: "https://example.com/",
		Settings: Settings{
			Interval: time.Minute, Spacing: time.Second, Timeout: 3 * time.Second,
			ConnectTimeout: 900 * time.Millisecond, Pings: 20, Family: "auto", Renderer: "smoke",
		},
	}
	same := base
	if !base.SameProbing(&same) {
		t.Fatal("a target is not the same as its copy")
	}
	displayOnly := map[string]bool{"Title": true, "Settings.Renderer": true}

	var walk func(prefix string, v reflect.Value, changed *Target)
	walk = func(prefix string, v reflect.Value, changed *Target) {
		for i := range v.NumField() {
			f, name := v.Field(i), prefix+v.Type().Field(i).Name
			if !v.Type().Field(i).IsExported() {
				continue
			}
			if f.Kind() == reflect.Struct {
				walk(name+".", f, changed)
				continue
			}
			old := reflect.New(f.Type()).Elem()
			old.Set(f)
			switch f.Kind() {
			case reflect.String:
				f.SetString(f.String() + "x")
			case reflect.Int, reflect.Int64:
				f.SetInt(f.Int() + 1)
			default:
				t.Fatalf("%s: field kind %s is not handled by this test", name, f.Kind())
			}
			if got, want := base.SameProbing(changed), displayOnly[name]; got != want {
				t.Errorf("after changing %s: SameProbing = %v, want %v", name, got, want)
			}
			f.Set(old)
		}
	}
	changed := base
	walk("", reflect.ValueOf(&changed).Elem(), &changed)
}
