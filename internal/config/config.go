// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

// Package config turns the YAML config file into an immutable Snapshot.
package config

import (
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"time"

	"github.com/goccy/go-yaml"
)

// Settings are the values that inherit down the target tree.
type Settings struct {
	Interval       time.Duration
	Spacing        time.Duration
	Timeout        time.Duration
	ConnectTimeout time.Duration
	Pings          int
	Family         string // auto, ipv4 or ipv6
	Renderer       string
}

// Target is one thing to probe. ID is its slash-joined path in the tree and
// is the key its measurements are stored under.
type Target struct {
	ID       string
	Title    string
	Probe    string
	Settings Settings

	Host string // icmp, tcp
	Port int    // tcp

	Resolver    string // dns
	Query       string // dns
	QueryType   string // dns
	ExpectRcode string // dns

	URL string // http

	set map[string]bool // keys present on this node, for validation
}

// SameProbing reports whether t and o are probed identically: every field
// but the title and the renderer is equal. The scheduler uses it to leave a
// target undisturbed across a reload that changed only how it is displayed.
func (t *Target) SameProbing(o *Target) bool {
	a, b := t.Settings, o.Settings
	a.Renderer, b.Renderer = "", ""
	return a == b &&
		t.ID == o.ID && t.Probe == o.Probe &&
		t.Host == o.Host && t.Port == o.Port &&
		t.Resolver == o.Resolver && t.Query == o.Query &&
		t.QueryType == o.QueryType && t.ExpectRcode == o.ExpectRcode &&
		t.URL == o.URL
}

// Group is a tree node without a probe.
type Group struct {
	ID      string
	Title   string
	Groups  []*Group
	Targets []*Target
}

// Retention is how long each storage tier is kept.
type Retention struct {
	Raw, Medium, Long time.Duration
}

// Snapshot is one validated reading of the config file. It is never modified
// after Parse returns.
type Snapshot struct {
	AllowedHosts []string
	Retention    Retention
	Root         *Group
	Targets      []*Target // every target, sorted by ID
}

var inheritable = map[string]bool{
	"interval": true, "pings": true, "spacing": true, "timeout": true,
	"connect_timeout": true, "family": true, "renderer": true,
}

var targetKeys = map[string]bool{
	"probe": true, "host": true, "port": true, "resolver": true,
	"query": true, "query_type": true, "expect_rcode": true, "url": true,
}

var nodeNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// partial holds the inheritable settings that have been set so far on the
// path from the root; nil means "not set anywhere yet".
type partial struct {
	Interval, Spacing, Timeout, ConnectTimeout *time.Duration
	Pings                                      *int
	Family, Renderer                           *string
}

type parser struct {
	errs []error
}

func (p *parser) errf(format string, a ...any) {
	p.errs = append(p.errs, fmt.Errorf(format, a...))
}

type rawFile struct {
	Server struct {
		AllowedHosts []string `yaml:"allowed_hosts"`
	} `yaml:"server"`
	Defaults yaml.MapSlice `yaml:"defaults"`
	Storage  struct {
		Retention struct {
			Raw    string `yaml:"raw"`
			Medium string `yaml:"medium"`
			Long   string `yaml:"long"`
		} `yaml:"retention"`
	} `yaml:"storage"`
	Targets yaml.MapSlice `yaml:"targets"`
}

// Load reads and parses the file at path.
func Load(path string) (*Snapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// Parse parses and validates a config file. On failure it returns every
// problem found, joined into one error.
func Parse(data []byte) (*Snapshot, error) {
	var rf rawFile
	err := yaml.UnmarshalWithOptions(data, &rf, yaml.DisallowUnknownField(), yaml.UseOrderedMap())
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}

	p := &parser{}
	snap := &Snapshot{AllowedHosts: rf.Server.AllowedHosts}
	snap.Retention = Retention{
		Raw:    p.retention("raw", rf.Storage.Retention.Raw, 30*24*time.Hour),
		Medium: p.retention("medium", rf.Storage.Retention.Medium, 365*24*time.Hour),
		Long:   p.retention("long", rf.Storage.Retention.Long, 5*365*24*time.Hour),
	}

	var base partial
	for _, item := range rf.Defaults {
		key := fmt.Sprint(item.Key)
		if !inheritable[key] {
			p.errf("defaults: %q cannot be set here", key)
			continue
		}
		p.apply("defaults", &base, key, item.Value)
	}

	snap.Root = &Group{}
	p.children("", rf.Targets, base, snap.Root)
	collect(snap.Root, &snap.Targets)
	sort.Slice(snap.Targets, func(i, j int) bool { return snap.Targets[i].ID < snap.Targets[j].ID })

	p.validate(snap)

	if len(p.errs) > 0 {
		return nil, errors.Join(p.errs...)
	}
	return snap, nil
}

func (p *parser) retention(name, value string, def time.Duration) time.Duration {
	if value == "" {
		return def
	}
	d, err := ParseDuration(value)
	if err != nil {
		p.errf("storage.retention.%s: %v", name, err)
		return def
	}
	return d
}

func collect(g *Group, out *[]*Target) {
	*out = append(*out, g.Targets...)
	for _, child := range g.Groups {
		collect(child, out)
	}
}

// children walks the child nodes of the group with the given id and attaches
// them to parent.
func (p *parser) children(id string, items yaml.MapSlice, inherited partial, parent *Group) {
	for _, item := range items {
		name := fmt.Sprint(item.Key)
		childID := name
		if id != "" {
			childID = id + "/" + name
		}
		if !nodeNameRe.MatchString(name) {
			p.errf("%q: node names may only contain letters, digits, dot, underscore and hyphen", childID)
			continue
		}
		if item.Value == nil {
			p.errf("%s: empty node: add child nodes, or a probe key to make it a target", childID)
			continue
		}
		body, ok := asMapSlice(item.Value)
		if !ok {
			p.errf("%s: not a known setting, and not a mapping, so it cannot be a child node", childID)
			continue
		}
		p.node(childID, body, inherited, parent)
	}
}

// node handles one tree node: a target if it has a probe key, else a group.
func (p *parser) node(id string, items yaml.MapSlice, inherited partial, parent *Group) {
	settings := inherited
	fields := map[string]any{}
	var kids yaml.MapSlice

	for _, item := range items {
		key := fmt.Sprint(item.Key)
		switch {
		case inheritable[key]:
			p.apply(id, &settings, key, item.Value)
		case key == "title" || targetKeys[key]:
			fields[key] = item.Value
		default:
			kids = append(kids, item)
		}
	}

	if _, isTarget := fields["probe"]; isTarget {
		for _, kid := range kids {
			p.errf("%s: a target cannot have child nodes (found %q)", id, fmt.Sprint(kid.Key))
		}
		parent.Targets = append(parent.Targets, p.target(id, fields, settings))
		return
	}

	for key := range fields {
		if targetKeys[key] {
			p.errf("%s: %q is only valid on a target (a node with a probe key)", id, key)
		}
	}
	g := &Group{ID: id, Title: p.str(id, "title", fields["title"])}
	parent.Groups = append(parent.Groups, g)
	p.children(id, kids, settings, g)
}

func (p *parser) target(id string, fields map[string]any, settings partial) *Target {
	t := &Target{
		ID:          id,
		Title:       p.str(id, "title", fields["title"]),
		Probe:       p.str(id, "probe", fields["probe"]),
		Host:        p.str(id, "host", fields["host"]),
		Resolver:    p.str(id, "resolver", fields["resolver"]),
		Query:       p.str(id, "query", fields["query"]),
		QueryType:   "A",
		ExpectRcode: "NOERROR",
		URL:         p.str(id, "url", fields["url"]),
		set:         map[string]bool{},
	}
	for key := range fields {
		t.set[key] = true
	}
	if v, ok := fields["query_type"]; ok {
		t.QueryType = p.str(id, "query_type", v)
	}
	if v, ok := fields["expect_rcode"]; ok {
		t.ExpectRcode = p.str(id, "expect_rcode", v)
	}
	if v, ok := fields["port"]; ok {
		n, isInt := asInt(v)
		if !isInt {
			p.errf("%s: port: must be a whole number", id)
		}
		t.Port = n
	}
	t.Settings = resolve(settings, t.Probe)
	return t
}

// resolve fills in whatever the tree left unset with the probe's defaults.
func resolve(s partial, probe string) Settings {
	out := Settings{
		Interval:       60 * time.Second,
		Spacing:        time.Second,
		Timeout:        3 * time.Second,
		ConnectTimeout: 900 * time.Millisecond,
		Pings:          20,
		Family:         "auto",
		Renderer:       "smoke",
	}
	if probe == "http" {
		out.Pings = 5
	}
	if s.Interval != nil {
		out.Interval = *s.Interval
	}
	if s.Spacing != nil {
		out.Spacing = *s.Spacing
	}
	if s.Timeout != nil {
		out.Timeout = *s.Timeout
	}
	if s.ConnectTimeout != nil {
		out.ConnectTimeout = *s.ConnectTimeout
	}
	if s.Pings != nil {
		out.Pings = *s.Pings
	}
	if s.Family != nil {
		out.Family = *s.Family
	}
	if s.Renderer != nil {
		out.Renderer = *s.Renderer
	}
	return out
}

// apply sets one inheritable setting on s, reporting a bad value against the
// node at path where.
func (p *parser) apply(where string, s *partial, key string, value any) {
	duration := func() *time.Duration {
		v, err := asString(value)
		if err != nil {
			p.errf("%s: %s: %v", where, key, err)
			return nil
		}
		d, err := ParseDuration(v)
		if err != nil {
			p.errf("%s: %s: %v", where, key, err)
			return nil
		}
		return &d
	}
	switch key {
	case "interval":
		if d := duration(); d != nil {
			s.Interval = d
		}
	case "spacing":
		if d := duration(); d != nil {
			s.Spacing = d
		}
	case "timeout":
		if d := duration(); d != nil {
			s.Timeout = d
		}
	case "connect_timeout":
		if d := duration(); d != nil {
			s.ConnectTimeout = d
		}
	case "pings":
		n, ok := asInt(value)
		if !ok {
			p.errf("%s: pings: must be a whole number", where)
			return
		}
		s.Pings = &n
	case "family":
		v := p.str(where, key, value)
		s.Family = &v
	case "renderer":
		v := p.str(where, key, value)
		s.Renderer = &v
	}
}

var errNotString = errors.New("must be a string (quote it)")

// asString returns a string-valued setting. A missing or null value is the
// empty string; any other non-string, scalar or not, is an error rather than
// being coerced, so that a mapping or list cannot be silently flattened.
func asString(v any) (string, error) {
	switch s := v.(type) {
	case nil:
		return "", nil
	case string:
		return s, nil
	}
	return "", errNotString
}

// str is asString that reports a bad value against key on the node at where.
func (p *parser) str(where, key string, v any) string {
	s, err := asString(v)
	if err != nil {
		p.errf("%s: %s: %v", where, key, err)
	}
	return s
}

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		if n < math.MinInt || n > math.MaxInt {
			return 0, false
		}
		return int(n), true
	case uint64:
		if n > math.MaxInt {
			return 0, false
		}
		return int(n), true
	}
	return 0, false
}

// asMapSlice returns v as a mapping. Parse decodes with UseOrderedMap, so
// every mapping arrives as a yaml.MapSlice.
func asMapSlice(v any) (yaml.MapSlice, bool) {
	m, ok := v.(yaml.MapSlice)
	return m, ok
}
