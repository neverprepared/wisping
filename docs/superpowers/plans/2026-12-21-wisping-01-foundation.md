# Wisping Plan 1: Foundation Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A buildable, licensed Go repository whose `wisping check-config` validates a config file and whose Store persists probe rounds to SQLite, with the on-disk size measured.

**Architecture:** Three independent packages and a thin command. `internal/config` turns a YAML file into an immutable `Snapshot`. `internal/hist` is the mergeable latency histogram used by rollup tiers. `internal/store` owns the SQLite file: full schema for all tiers, migrations, a directory lock and a batching writer for raw rounds. Nothing probes the network yet.

**Tech Stack:** Go 1.27, `github.com/goccy/go-yaml` v1.19.2 (MIT), `modernc.org/sqlite` v1.64.0 (BSD-3-Clause), standard library otherwise.

**Spec:** `docs/superpowers/specs/2026-12-21-wisping-design.md`. Read sections 3, 6, 10 and 14 before starting. This plan implements build step 1 of section 14.

## Plan series

The spec's build order (section 14) maps to one plan per step. Each plan is written when the previous one is finished, so it can use what was learned.

1. **Foundation (this plan):** skeleton, licence check, config, Store schema, histogram, raw write path, sizing
2. ICMP probe, Scheduler, config watching, Sink, systemd unit
3. Query rules, HTTP API, Host protection, health, logging
4. UI shell and smoke renderer
5. TCP, DNS and HTTP probes
6. Rollup and retention jobs (including dirty-bucket marking on late inserts)
7. Percentiles renderer and the switcher
8. Backup command, notices, packaging, documentation

## Global Constraints

- Module path: `github.com/neverprepared/wisping`. Binary name: `wisping`.
- Every `.go`, `.sql`, `.sh`, `.yml`, `.yaml` file and the `Makefile` starts with these two lines in its comment syntax:
  `SPDX-License-Identifier: GPL-2.0-or-later` and `Copyright (C) 2026 The Wisping Authors`.
- Dependencies that end up in the binary may only be licensed MIT, ISC, BSD-2-Clause, BSD-3-Clause, 0BSD, Unlicense, CC0-1.0, or SQLite's public-domain dedication. Do not add a dependency this plan does not name.
- **Never open the upstream SmokePing source**, and never paste any of it into a prompt. Behaviour comes from the spec only (spec section 10, "Keeping the implementation independent").
- Never run `go get -u` on `modernc.org/libc`; its version is driven by `modernc.org/sqlite`.
- Times stored in the database are Unix seconds, UTC. Latencies are unsigned 32-bit integer microseconds, little-endian when packed.
- Supported platforms: Linux and macOS, amd64 and arm64.
- Work on a branch named `feat/foundation` created from `design/v1-spec`. Commit after every task. Do not push; no remote exists yet.
- Commit messages: imperative mood, say why.
- Run `gofmt -w .` after writing or editing any Go file. The code blocks in this plan are not guaranteed to be gofmt-aligned, and `make lint` fails on unformatted files.

## File Structure

| File | Responsibility |
|---|---|
| `go.mod`, `go.sum` | Module definition |
| `LICENSE`, `COPYRIGHT`, `CREDITS.md`, `README.md` | Licence text, holder, upstream credit, origins |
| `Makefile` | `build`, `test`, `lint`, `licenses` |
| `scripts/check-headers.sh` | Fails if a tracked source file lacks the SPDX header |
| `.github/workflows/ci.yml` | Runs the four make targets |
| `cmd/wisping/main.go` | Argument dispatch: `version`, `check-config` |
| `internal/config/duration.go` | `ParseDuration` with `d` and `y` units |
| `internal/config/config.go` | Types, YAML parsing, inheritance |
| `internal/config/validate.go` | All validation rules |
| `internal/hist/hist.go` | Histogram: add, merge, encode, decode, quantiles |
| `internal/round/round.go` | The `Round` value passed from probing to storage |
| `internal/store/store.go` | Open, lock, pragmas, migrations, close |
| `internal/store/migrations/0001_init.sql` | Full schema |
| `internal/store/timings.go` | Timings blob codec |
| `internal/store/writer.go` | Queue, batching, raw inserts, stats |
| `internal/store/sizing_test.go` | Opt-in size measurement |

---

### Task 1: Repository skeleton, licence files and CI

**Files:**
- Create: `go.mod`, `LICENSE`, `COPYRIGHT`, `CREDITS.md`, `README.md`, `.gitignore`, `Makefile`, `scripts/check-headers.sh`, `.github/workflows/ci.yml`, `cmd/wisping/main.go`
- Test: `cmd/wisping/main_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces: `func run(args []string, stdout, stderr io.Writer) int` in package `main` (later tasks add subcommands to its `switch`); make targets `build`, `test`, `lint`, `licenses`.

- [ ] **Step 1: Create the branch and module**

```bash
git checkout -b feat/foundation design/v1-spec
go mod init github.com/neverprepared/wisping
```

Expected: `go.mod` exists with `module github.com/neverprepared/wisping` and a `go 1.27` line (the patch version may differ).

- [ ] **Step 2: Write the failing test**

Create `cmd/wisping/main_test.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestVersion(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run([]string{"version"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if !strings.HasPrefix(out.String(), "wisping ") {
		t.Fatalf("stdout = %q, want it to start with %q", out.String(), "wisping ")
	}
}

func TestNoCommand(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run(nil, &out, &errOut); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(errOut.String(), "usage:") {
		t.Fatalf("stderr = %q, want usage text", errOut.String())
	}
}

func TestUnknownCommand(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"frobnicate"}, &out, &errOut); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(errOut.String(), `unknown command "frobnicate"`) {
		t.Fatalf("stderr = %q", errOut.String())
	}
}
```

- [ ] **Step 3: Run the test to verify it fails**

Run: `go test ./cmd/wisping/`
Expected: FAIL to compile with `undefined: run`.

- [ ] **Step 4: Write the command**

Create `cmd/wisping/main.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

// Command wisping is a latency and packet-loss monitor inspired by SmokePing.
package main

import (
	"fmt"
	"io"
	"os"
)

// version is overridden at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `usage: wisping <command> [flags]

commands:
  version        print the version
  check-config   validate a config file`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	switch args[0] {
	case "version":
		fmt.Fprintln(stdout, "wisping", version)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n%s\n", args[0], usage)
		return 2
	}
}
```

- [ ] **Step 5: Run the test to verify it passes**

Run: `go test ./cmd/wisping/`
Expected: `ok  	github.com/neverprepared/wisping/cmd/wisping`

- [ ] **Step 6: Add the licence text**

```bash
curl -fsSL https://www.gnu.org/licenses/old-licenses/gpl-2.0.txt -o LICENSE
grep -c "Version 2, June 1991" LICENSE
grep -c "675 Mass Ave" LICENSE
```

Expected: the first `grep` prints 1 or more. The second prints 0: that obsolete postal address marks an out-of-date copy of the text. If either result differs, stop and report.

- [ ] **Step 7: Add COPYRIGHT, CREDITS.md, README.md and .gitignore**

Create `COPYRIGHT`:

```
Wisping - a latency and packet-loss monitor
Copyright (C) 2026 The Wisping Authors

This program is free software; you can redistribute it and/or modify it
under the terms of the GNU General Public License as published by the Free
Software Foundation; either version 2 of the License, or (at your option)
any later version.

This program is distributed in the hope that it will be useful, but WITHOUT
ANY WARRANTY; without even the implied warranty of MERCHANTABILITY or
FITNESS FOR A PARTICULAR PURPOSE.  See the GNU General Public License for
more details.

You should have received a copy of the GNU General Public License along
with this program; if not, see <https://www.gnu.org/licenses/>.
```

Create `CREDITS.md`:

```markdown
# Credits

Wisping exists because of [SmokePing](https://github.com/oetiker/SmokePing),
written by its original authors **Tobias Oetiker** and **Niko Tyni**.

SmokePing's own contributor list also credits:

- Simon Leinen, for SNMP_Session
- David Schweikert, for Config::Grammar
- Jack Cummings, for proper graphs with pings longer than 10 seconds

and there are many more contributors recorded in SmokePing's
[CHANGES file](https://github.com/oetiker/SmokePing/blob/master/CHANGES) and
its git history.

## What Wisping takes from SmokePing

Wisping is an independent implementation. No SmokePing code is copied except
as listed in this file. At present nothing is listed.

These ideas are adopted from SmokePing on purpose:

- measuring each target with a round of several probes, not one;
- the smoke graph: drawing the spread of latencies in each round as shaded
  bands around the median;
- colouring the median by packet loss, with thresholds at 0, 1, 5, 10, 25, 50
  and 100 percent;
- the default of 20 probes per round.
```

Create `README.md`:

```markdown
# Wisping

A latency and packet-loss monitor: one binary that probes your targets,
stores every result, and draws the spread of latency over time.

## Origins

Wisping is inspired by [SmokePing](https://github.com/oetiker/SmokePing) by
Tobias Oetiker and Niko Tyni. It borrows SmokePing's central ideas: probing in
rounds, the smoke graph, and showing loss by colour. See [CREDITS.md](CREDITS.md).

Wisping is an independent project. It is not affiliated with or endorsed by
SmokePing or its authors, shares no code with it, and does not read
SmokePing's configuration or data files.

## Status

Early development. Nothing here is usable yet.

## Building

    make build     # produces bin/wisping
    make test
    make lint

## Licence

GPL-2.0-or-later, the same terms as SmokePing. See [LICENSE](LICENSE) and
[COPYRIGHT](COPYRIGHT).
```

Create `.gitignore`:

```
/bin/
*.db
*.db-wal
*.db-shm
*.lock
```

- [ ] **Step 8: Add the header check, Makefile and CI workflow**

Create `scripts/check-headers.sh`:

```bash
#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-2.0-or-later
# Copyright (C) 2026 The Wisping Authors
#
# Fails if a tracked source file lacks the SPDX licence header.
set -euo pipefail

fail=0
while IFS= read -r f; do
  if ! head -n 5 "$f" | grep -q "SPDX-License-Identifier: GPL-2.0-or-later"; then
    echo "missing SPDX header: $f"
    fail=1
  fi
done < <(git ls-files '*.go' '*.sql' '*.sh' '*.yml' '*.yaml' 'Makefile')
exit "$fail"
```

Then: `chmod +x scripts/check-headers.sh`

Create `Makefile` (recipe lines are indented with a tab):

```make
# SPDX-License-Identifier: GPL-2.0-or-later
# Copyright (C) 2026 The Wisping Authors

ALLOWED_LICENSES := MIT,ISC,BSD-2-Clause,BSD-3-Clause,0BSD,Unlicense,CC0-1.0

.PHONY: build test lint licenses

build:
	go build -o bin/wisping ./cmd/wisping

test:
	go test -race ./...

lint:
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed on:"; gofmt -l .; exit 1)
	go vet ./...
	./scripts/check-headers.sh

# Checks only what ships in the binary: the build graph of the main package.
licenses:
	go run github.com/google/go-licenses@v1.6.0 check ./cmd/wisping \
		--ignore github.com/neverprepared/wisping \
		--allowed_licenses=$(ALLOWED_LICENSES)
```

Create `.github/workflows/ci.yml`:

```yaml
# SPDX-License-Identifier: GPL-2.0-or-later
# Copyright (C) 2026 The Wisping Authors
name: ci

on:
  push:
  pull_request:

jobs:
  go:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version-file: go.mod
      - run: make lint
      - run: make test
      - run: make build
      - run: make licenses
```

- [ ] **Step 9: Verify everything locally**

```bash
git add -A
make lint && make test && make build && ./bin/wisping version && make licenses
```

Expected: no output from `lint` beyond the commands; tests `ok`; `wisping dev`; `make licenses` exits 0.

If `make licenses` fails with an error about standard-library packages (a known problem when an old `go-licenses` meets a new Go), run `go list -m -versions github.com/google/go-licenses`, change `@v1.6.0` in the Makefile to the newest version listed, and re-run. Record the version you used in the commit message.

- [ ] **Step 10: Commit**

```bash
git add -A
git commit -m "Add repository skeleton with licence, credits and CI

GPL-2.0-or-later to match SmokePing, with the upstream authors credited
before any functional code exists."
```

---

### Task 2: Config parsing and inheritance

**Files:**
- Create: `internal/config/duration.go`, `internal/config/config.go`
- Test: `internal/config/duration_test.go`, `internal/config/config_test.go`

**Interfaces:**
- Consumes: nothing from earlier tasks.
- Produces (package `config`):
  - `func ParseDuration(s string) (time.Duration, error)`
  - `type Settings struct { Interval, Spacing, Timeout, ConnectTimeout time.Duration; Pings int; Family, Renderer string }`
  - `type Target struct { ID, Title, Probe string; Settings Settings; Host string; Port int; Resolver, Query, QueryType, ExpectRcode, URL string }` plus an unexported `set map[string]bool` of keys present on the node
  - `type Group struct { ID, Title string; Groups []*Group; Targets []*Target }`
  - `type Retention struct { Raw, Medium, Long time.Duration }`
  - `type Snapshot struct { AllowedHosts []string; Retention Retention; Root *Group; Targets []*Target }` (`Targets` is flat and sorted by ID)
  - `func Parse(data []byte) (*Snapshot, error)` and `func Load(path string) (*Snapshot, error)`
  - unexported `type parser struct { errs []error }` with `func (p *parser) errf(format string, a ...any)`; Task 3 adds `func (p *parser) validate(s *Snapshot)`.

- [ ] **Step 1: Write the failing duration test**

Create `internal/config/duration_test.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package config

import (
	"testing"
	"time"
)

func TestParseDuration(t *testing.T) {
	good := map[string]time.Duration{
		"900ms": 900 * time.Millisecond,
		"60s":   time.Minute,
		"5m":    5 * time.Minute,
		"2h":    2 * time.Hour,
		"30d":   30 * 24 * time.Hour,
		"1y":    365 * 24 * time.Hour,
		"5y":    5 * 365 * 24 * time.Hour,
	}
	for in, want := range good {
		got, err := ParseDuration(in)
		if err != nil || got != want {
			t.Errorf("ParseDuration(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "60", "s", "1.5s", "-5s", "5 s", "1w", "99999999999y"} {
		if _, err := ParseDuration(in); err == nil {
			t.Errorf("ParseDuration(%q) succeeded, want an error", in)
		}
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

Run: `go test ./internal/config/`
Expected: FAIL to compile with `undefined: ParseDuration`.

- [ ] **Step 3: Implement ParseDuration**

Create `internal/config/duration.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package config

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"time"
)

var durationRe = regexp.MustCompile(`^(\d+)(ms|s|m|h|d|y)$`)

var durationUnits = map[string]time.Duration{
	"ms": time.Millisecond,
	"s":  time.Second,
	"m":  time.Minute,
	"h":  time.Hour,
	"d":  24 * time.Hour,
	"y":  365 * 24 * time.Hour,
}

// ParseDuration parses a whole number followed by one unit: ms, s, m, h,
// d (24 hours) or y (365 days). It is stricter than time.ParseDuration and
// adds the two long units that retention settings need.
func ParseDuration(s string) (time.Duration, error) {
	m := durationRe.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("invalid duration %q: use a whole number followed by ms, s, m, h, d or y", s)
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q: %v", s, err)
	}
	unit := durationUnits[m[2]]
	if n > math.MaxInt64/int64(unit) {
		return 0, fmt.Errorf("invalid duration %q: too large", s)
	}
	return time.Duration(n) * unit, nil
}
```

- [ ] **Step 4: Run it to verify it passes**

Run: `go test ./internal/config/`
Expected: `ok`.

- [ ] **Step 5: Add the YAML dependency**

```bash
go get github.com/goccy/go-yaml@v1.19.2
```

- [ ] **Step 6: Write the failing parse tests**

Create `internal/config/config_test.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package config

import (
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
```

- [ ] **Step 7: Run to verify they fail**

Run: `go test ./internal/config/`
Expected: FAIL to compile with `undefined: Parse`, `undefined: Snapshot` and similar.

- [ ] **Step 8: Implement parsing and inheritance**

Create `internal/config/config.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

// Package config turns the YAML config file into an immutable Snapshot.
package config

import (
	"errors"
	"fmt"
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
	g := &Group{ID: id, Title: asString(fields["title"])}
	parent.Groups = append(parent.Groups, g)
	p.children(id, kids, settings, g)
}

func (p *parser) target(id string, fields map[string]any, settings partial) *Target {
	t := &Target{
		ID:          id,
		Title:       asString(fields["title"]),
		Probe:       asString(fields["probe"]),
		Host:        asString(fields["host"]),
		Resolver:    asString(fields["resolver"]),
		Query:       asString(fields["query"]),
		QueryType:   "A",
		ExpectRcode: "NOERROR",
		URL:         asString(fields["url"]),
		set:         map[string]bool{},
	}
	for key := range fields {
		t.set[key] = true
	}
	if v, ok := fields["query_type"]; ok {
		t.QueryType = asString(v)
	}
	if v, ok := fields["expect_rcode"]; ok {
		t.ExpectRcode = asString(v)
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
		d, err := ParseDuration(asString(value))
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
		v := asString(value)
		s.Family = &v
	case "renderer":
		v := asString(value)
		s.Renderer = &v
	}
}

func asString(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case uint64:
		return int(n), true
	}
	return 0, false
}

func asMapSlice(v any) (yaml.MapSlice, bool) {
	switch m := v.(type) {
	case yaml.MapSlice:
		return m, true
	case map[string]any:
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make(yaml.MapSlice, 0, len(m))
		for _, k := range keys {
			out = append(out, yaml.MapItem{Key: k, Value: m[k]})
		}
		return out, true
	}
	return nil, false
}

// validate is replaced with the real rules in validate.go (Task 3).
func (p *parser) validate(s *Snapshot) {}
```

- [ ] **Step 9: Run the tests to verify they pass**

Run: `go test ./internal/config/`
Expected: `ok`. If `TestStructuralErrors/unknown_top-level_key` fails because the library's message does not contain `bogus`, print the actual error and adjust only that case's `want` to a stable fragment of it; the behaviour under test is that an unknown key is rejected.

- [ ] **Step 10: Lint, check licences, commit**

```bash
git add -A
make lint && make licenses
git commit -m "Parse the config tree with inherited settings

Settings flow from defaults through groups to targets so a large tree
stays short, and unknown keys are rejected rather than silently ignored."
```

---

### Task 3: Config validation and `check-config`

**Files:**
- Create: `internal/config/validate.go`
- Modify: `internal/config/config.go` (delete the placeholder `validate` method and its comment, the last three lines of the file)
- Modify: `cmd/wisping/main.go`
- Test: `internal/config/validate_test.go`, `cmd/wisping/main_test.go`

**Interfaces:**
- Consumes: `parser`, `parser.errf`, `Snapshot`, `Target` (with `set`), `targetKeys`, `ParseDuration`, `Load` from Task 2; `run` from Task 1.
- Produces: `const ResolveTimeout = 2 * time.Second`, `const MaxInterval = 10 * time.Minute`, `func (t *Target) WorstCaseRound() time.Duration`; the `check-config` subcommand.

- [ ] **Step 1: Write the failing validation tests**

Create `internal/config/validate_test.go`:

```go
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
```

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/config/`
Expected: FAIL to compile with `undefined: WorstCaseRound` (the error cases would also fail, because the placeholder accepts everything).

- [ ] **Step 3: Implement validation**

First delete these lines from the end of `internal/config/config.go`:

```go
// validate is replaced with the real rules in validate.go (Task 3).
func (p *parser) validate(s *Snapshot) {}
```

Then create `internal/config/validate.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package config

import (
	"net/url"
	"regexp"
	"slices"
	"sort"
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

// WorstCaseRound is the longest a round for this target can take: name
// resolution, then pings sent Spacing apart, then the last one timing out.
func (t *Target) WorstCaseRound() time.Duration {
	s := t.Settings
	return ResolveTimeout + time.Duration(s.Pings-1)*s.Spacing + s.Timeout
}

func (p *parser) validate(snap *Snapshot) {
	if snap.Retention.Raw < 24*time.Hour {
		p.errf("storage.retention.raw: must be at least 1d")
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
```

- [ ] **Step 4: Run the config tests to verify they pass**

Run: `go test ./internal/config/`
Expected: `ok`, including every Task 2 test.

- [ ] **Step 5: Write the failing `check-config` tests**

Append to `cmd/wisping/main_test.go`:

```go
func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "wisping.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCheckConfigOK(t *testing.T) {
	path := writeConfig(t, "targets:\n  gw:\n    probe: icmp\n    host: 192.0.2.1\n")
	var out, errOut bytes.Buffer
	if code := run([]string{"check-config", "--config", path}, &out, &errOut); code != 0 {
		t.Fatalf("exit code = %d, stderr = %q", code, errOut.String())
	}
	if !strings.Contains(out.String(), "config ok: 1 target") {
		t.Fatalf("stdout = %q", out.String())
	}
}

func TestCheckConfigReportsErrors(t *testing.T) {
	path := writeConfig(t, "targets:\n  gw:\n    probe: icmp\n")
	var out, errOut bytes.Buffer
	if code := run([]string{"check-config", "--config", path}, &out, &errOut); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), `the icmp probe requires "host"`) {
		t.Fatalf("stderr = %q", errOut.String())
	}
}

func TestCheckConfigNeedsFlag(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"check-config"}, &out, &errOut); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
}
```

and change that file's import block to:

```go
import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)
```

- [ ] **Step 6: Run to verify they fail**

Run: `go test ./cmd/wisping/`
Expected: FAIL; `TestCheckConfigOK` reports exit code 2 (unknown command).

- [ ] **Step 7: Add the subcommand**

In `cmd/wisping/main.go`, change the import block to:

```go
import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/neverprepared/wisping/internal/config"
)
```

add this case to the `switch` in `run`, above `default:`:

```go
	case "check-config":
		return checkConfig(args[1:], stdout, stderr)
```

and add this function at the end of the file:

```go
func checkConfig(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check-config", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", "", "path to the config file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *path == "" {
		fmt.Fprintln(stderr, "check-config: --config is required")
		return 2
	}
	snap, err := config.Load(*path)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	noun := "targets"
	if len(snap.Targets) == 1 {
		noun = "target"
	}
	fmt.Fprintf(stdout, "config ok: %d %s\n", len(snap.Targets), noun)
	return 0
}
```

- [ ] **Step 8: Run all tests, lint, commit**

```bash
go test ./... && git add -A && make lint
git commit -m "Validate config and add check-config

A round that cannot finish inside its interval is rejected up front,
because at runtime it would only show up as silently skipped rounds."
```

Expected: all packages `ok`; lint clean.

---

### Task 4: Latency histogram

**Files:**
- Create: `internal/hist/hist.go`
- Test: `internal/hist/hist_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces (package `hist`):
  - `func Bucket(us uint32) int`, `func Mid(i int) float64`, `var MaxBucket int`
  - `type Hist`, `func New() *Hist`
  - `func (h *Hist) Add(us uint32)`, `func (h *Hist) Count() uint64`, `func (h *Hist) Merge(o *Hist)`
  - `func (h *Hist) Encode() []byte`, `func Decode(b []byte) (*Hist, error)`
  - `func (h *Hist) Quantiles(n int, min, max uint32) []uint32`

Background for the implementer: rollup tiers store one histogram per time bucket instead of raw timings. Bucket `i` covers `[1.02^i, 1.02^(i+1))` microseconds, so a value read back from the bucket's midpoint is within 1% of the original. Histograms can be added together exactly, which is why they are used: the server later merges several stored rows into one chart column.

- [ ] **Step 1: Write the failing tests**

Create `internal/hist/hist_test.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package hist

import (
	"bytes"
	"math"
	"math/rand"
	"sort"
	"testing"
)

func TestBucketIsMonotonicAndBounded(t *testing.T) {
	prev := Bucket(1)
	for _, v := range []uint32{2, 3, 10, 999, 1000, 20_000, 3_000_000, math.MaxUint32} {
		b := Bucket(v)
		if b < prev {
			t.Fatalf("Bucket(%d) = %d is below the previous bucket %d", v, b, prev)
		}
		prev = b
	}
	if Bucket(0) != 0 || Bucket(1) != 0 {
		t.Fatalf("Bucket(0), Bucket(1) = %d, %d; want 0, 0", Bucket(0), Bucket(1))
	}
	if got := Bucket(math.MaxUint32); got != MaxBucket {
		t.Fatalf("Bucket(MaxUint32) = %d, want MaxBucket %d", got, MaxBucket)
	}
}

func TestMidpointWithinTwoPercent(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 100_000; i++ {
		v := uint32(1 + rng.Int63n(4_000_000_000))
		mid := Mid(Bucket(v))
		if rel := math.Abs(mid-float64(v)) / float64(v); rel > 0.02 {
			t.Fatalf("value %d reads back as %.1f, off by %.2f%%", v, mid, rel*100)
		}
	}
}

func TestEncodeDecodeRoundTrip(t *testing.T) {
	h := New()
	for _, v := range []uint32{1, 1, 150, 20_000, 20_050, 20_100, 4_000_000_000} {
		h.Add(v)
	}
	got, err := Decode(h.Encode())
	if err != nil {
		t.Fatal(err)
	}
	if got.Count() != 7 {
		t.Fatalf("Count = %d, want 7", got.Count())
	}
	if !bytes.Equal(got.Encode(), h.Encode()) {
		t.Fatal("re-encoding a decoded histogram changed its bytes")
	}
}

func TestEmptyHistogram(t *testing.T) {
	h := New()
	if len(h.Encode()) != 0 {
		t.Fatalf("empty histogram encodes to %d bytes, want 0", len(h.Encode()))
	}
	got, err := Decode(nil)
	if err != nil || got.Count() != 0 {
		t.Fatalf("Decode(nil) = count %d, err %v", got.Count(), err)
	}
	if q := h.Quantiles(21, 0, 0); q != nil {
		t.Fatalf("Quantiles of empty histogram = %v, want nil", q)
	}
}

func TestMergeEqualsAddingEverything(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	a, b, all := New(), New(), New()
	for i := 0; i < 5000; i++ {
		v := uint32(1000 + rng.Intn(50_000))
		all.Add(v)
		if i%2 == 0 {
			a.Add(v)
		} else {
			b.Add(v)
		}
	}
	a.Merge(b)
	if !bytes.Equal(a.Encode(), all.Encode()) {
		t.Fatal("merged histogram differs from one built from all values")
	}
}

func TestQuantilesMatchSortedSamples(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	const n = 2400
	samples := make([]uint32, n)
	h := New()
	for i := range samples {
		v := uint32(math.Exp(rng.NormFloat64()*0.3 + math.Log(20_000)))
		samples[i] = v
		h.Add(v)
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	min, max := samples[0], samples[n-1]

	q := h.Quantiles(21, min, max)
	if len(q) != 21 {
		t.Fatalf("len = %d, want 21", len(q))
	}
	if q[0] != min || q[20] != max {
		t.Fatalf("ends = %d, %d; want the exact min %d and max %d", q[0], q[20], min, max)
	}
	for i := 1; i < 20; i++ {
		rank := int(float64(i)/20*float64(n-1) + 0.5)
		want := float64(samples[rank])
		if rel := math.Abs(float64(q[i])-want) / want; rel > 0.02 {
			t.Errorf("quantile %d/20 = %d, want %.0f within 2%% (off by %.2f%%)", i, q[i], want, rel*100)
		}
		if q[i] < q[i-1] {
			t.Errorf("quantiles not ascending at %d: %d after %d", i, q[i], q[i-1])
		}
	}
}

func TestDecodeRejectsCorruptInput(t *testing.T) {
	cases := map[string][]byte{
		"index without count":   {0x05},
		"zero count":            {0x05, 0x00},
		"repeated bucket":       {0x05, 0x01, 0x00, 0x01},
		"index beyond range":    {0xff, 0xff, 0x03, 0x01},
		"unterminated varint":   {0x80},
	}
	for name, blob := range cases {
		if _, err := Decode(blob); err == nil {
			t.Errorf("%s: Decode succeeded, want an error", name)
		}
	}
}
```

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/hist/`
Expected: FAIL to compile with `undefined: Bucket`, `undefined: New` and similar.

- [ ] **Step 3: Implement the histogram**

Create `internal/hist/hist.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

// Package hist is a mergeable histogram of latencies in microseconds.
//
// Bucket i covers [1.02^i, 1.02^(i+1)) microseconds, so reading a value back
// from its bucket's midpoint is accurate to about 1%. Two histograms merge
// exactly by adding counts, which quantile summaries cannot do.
package hist

import (
	"encoding/binary"
	"errors"
	"math"
	"sort"
)

var lnGamma = math.Log(1.02)

// MaxBucket is the bucket of the largest storable latency.
var MaxBucket = Bucket(math.MaxUint32)

// Bucket returns the index of the bucket holding a latency. Values of 0 and
// 1 microsecond share bucket 0.
func Bucket(us uint32) int {
	if us <= 1 {
		return 0
	}
	return int(math.Log(float64(us)) / lnGamma)
}

// Mid returns the geometric midpoint of bucket i, in microseconds.
func Mid(i int) float64 {
	return math.Exp((float64(i) + 0.5) * lnGamma)
}

// Hist counts latencies per bucket. The zero value is not usable; call New.
type Hist struct {
	counts map[int]uint64
	total  uint64
}

// New returns an empty histogram.
func New() *Hist {
	return &Hist{counts: map[int]uint64{}}
}

// Add records one latency.
func (h *Hist) Add(us uint32) {
	h.counts[Bucket(us)]++
	h.total++
}

// Count returns how many latencies have been recorded.
func (h *Hist) Count() uint64 {
	return h.total
}

// Merge adds every count in o to h. o is not modified.
func (h *Hist) Merge(o *Hist) {
	for i, c := range o.counts {
		h.counts[i] += c
	}
	h.total += o.total
}

func (h *Hist) indexes() []int {
	idx := make([]int, 0, len(h.counts))
	for i := range h.counts {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	return idx
}

// Encode returns the histogram as pairs of unsigned varints, one pair per
// non-empty bucket in ascending order: the bucket index as a delta from the
// previous pair's index (the first is the index itself), then the count.
// An empty histogram encodes to zero bytes.
func (h *Hist) Encode() []byte {
	idx := h.indexes()
	buf := make([]byte, 0, len(idx)*3)
	prev := 0
	for _, i := range idx {
		buf = binary.AppendUvarint(buf, uint64(i-prev))
		buf = binary.AppendUvarint(buf, h.counts[i])
		prev = i
	}
	return buf
}

// Decode parses the output of Encode.
func Decode(b []byte) (*Hist, error) {
	h := New()
	index := 0
	first := true
	for len(b) > 0 {
		delta, n := binary.Uvarint(b)
		if n <= 0 {
			return nil, errors.New("hist: truncated bucket index")
		}
		b = b[n:]
		count, m := binary.Uvarint(b)
		if m <= 0 {
			return nil, errors.New("hist: truncated bucket count")
		}
		b = b[m:]
		if count == 0 {
			return nil, errors.New("hist: bucket with zero count")
		}
		if !first && delta == 0 {
			return nil, errors.New("hist: bucket repeated")
		}
		if delta > uint64(MaxBucket) || index+int(delta) > MaxBucket {
			return nil, errors.New("hist: bucket index out of range")
		}
		index += int(delta)
		h.counts[index] = count
		h.total += count
		first = false
	}
	return h, nil
}

// Quantiles returns n values at evenly spaced positions 0, 1/(n-1), ... 1 of
// the recorded distribution. The first is min and the last is max, which the
// caller supplies because the histogram only knows them to within a bucket.
// Values in between are bucket midpoints clamped to [min, max]. It returns
// nil for an empty histogram or n < 2.
func (h *Hist) Quantiles(n int, min, max uint32) []uint32 {
	if h.total == 0 || n < 2 {
		return nil
	}
	out := make([]uint32, n)
	out[0], out[n-1] = min, max

	idx := h.indexes()
	pos := 0                 // position in idx
	seen := h.counts[idx[0]] // samples in buckets idx[0..pos]
	for q := 1; q < n-1; q++ {
		rank := uint64(float64(q)/float64(n-1)*float64(h.total-1) + 0.5)
		for seen <= rank {
			pos++
			seen += h.counts[idx[pos]]
		}
		v := math.Round(Mid(idx[pos]))
		v = math.Max(v, float64(min))
		v = math.Min(v, float64(max))
		out[q] = uint32(v)
	}
	return out
}
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/hist/`
Expected: `ok`.

- [ ] **Step 5: Lint and commit**

```bash
git add -A && make lint
git commit -m "Add mergeable latency histogram for rollup tiers

Rollup rows must be combined into chart columns at read time, and
quantile summaries cannot be merged without error."
```

---

### Task 5: Store: open, lock, schema and migrations

**Files:**
- Create: `internal/store/store.go`, `internal/store/migrations/0001_init.sql`
- Test: `internal/store/store_test.go`

**Interfaces:**
- Consumes: nothing from earlier tasks.
- Produces (package `store`):
  - `type Options struct { QueueCap int; FlushEvery time.Duration; FlushRows int }` (Task 6 gives the fields meaning; zero values mean defaults)
  - `type Store struct` with unexported fields `wdb *sql.DB` (one connection, for writes), `rdb *sql.DB` (read-only pool), `lock *os.File`, `opts Options`
  - `func Open(dir string, opts Options) (*Store, error)`
  - `func (s *Store) Close() error`
  - Tables `series`, `raw`, `rollup`, `rollup_state`, `rollup_dirty` exactly as in spec section 3.

- [ ] **Step 1: Add the SQLite driver**

```bash
go get modernc.org/sqlite@v1.64.0
```

- [ ] **Step 2: Write the failing tests**

Create `internal/store/store_test.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package store

import (
	"context"
	"sort"
	"strings"
	"testing"
)

// noWriter disables the background flusher so tests control when rows are written.
var noWriter = Options{FlushEvery: -1}

func openTemp(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir(), noWriter)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestOpenCreatesSchema(t *testing.T) {
	s := openTemp(t)
	rows, err := s.rdb.Query(`SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	sort.Strings(names)
	if got := strings.Join(names, " "); got != "raw rollup rollup_dirty rollup_state series" {
		t.Fatalf("tables = %q", got)
	}
}

func TestPragmas(t *testing.T) {
	s := openTemp(t)
	checks := map[string]string{
		"PRAGMA journal_mode": "wal",
		"PRAGMA auto_vacuum":  "2", // INCREMENTAL; only settable before the first table exists
		"PRAGMA synchronous":  "1", // NORMAL
		"PRAGMA user_version": "1",
	}
	for q, want := range checks {
		var got string
		if err := s.wdb.QueryRow(q).Scan(&got); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if got != want {
			t.Errorf("%s = %q, want %q", q, got, want)
		}
	}
}

func TestReadHandleCannotWrite(t *testing.T) {
	s := openTemp(t)
	if _, err := s.rdb.Exec(`INSERT INTO series (target, source) VALUES ('x', 'local')`); err == nil {
		t.Fatal("write through the read handle succeeded")
	}
}

func TestSecondOpenIsRefused(t *testing.T) {
	dir := t.TempDir()
	first, err := Open(dir, noWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()

	_, err = Open(dir, noWriter)
	if err == nil || !strings.Contains(err.Error(), "in use by another wisping process") {
		t.Fatalf("second Open error = %v", err)
	}
}

func TestReopenKeepsData(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, noWriter)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.wdb.Exec(`INSERT INTO series (target, source) VALUES ('gw', 'local')`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(dir, noWriter)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()
	var n int
	if err := s.rdb.QueryRow(`SELECT count(*) FROM series`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("series rows after reopen = %d, err %v", n, err)
	}
}

func TestNewerSchemaIsRefused(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, noWriter)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.wdb.ExecContext(context.Background(), `PRAGMA user_version = 99`); err != nil {
		t.Fatal(err)
	}
	s.Close()

	_, err = Open(dir, noWriter)
	if err == nil || !strings.Contains(err.Error(), "newer than this binary supports") {
		t.Fatalf("Open error = %v", err)
	}
}
```

- [ ] **Step 3: Run to verify they fail**

Run: `go test ./internal/store/`
Expected: FAIL to compile with `undefined: Open`, `undefined: Options`.

- [ ] **Step 4: Write the schema**

Create `internal/store/migrations/0001_init.sql`:

```sql
-- SPDX-License-Identifier: GPL-2.0-or-later
-- Copyright (C) 2026 The Wisping Authors
--
-- Full v1 schema, all tiers. See the design spec, section 3.

CREATE TABLE series (
  id     INTEGER PRIMARY KEY,
  target TEXT NOT NULL,
  source TEXT NOT NULL,
  UNIQUE (target, source)
);

-- One row per probe round. timings holds the successful attempts, sorted
-- ascending, as little-endian unsigned 32-bit microseconds.
CREATE TABLE raw (
  series  INTEGER NOT NULL,
  time    INTEGER NOT NULL,
  sent    INTEGER NOT NULL,
  lost    INTEGER NOT NULL,
  timings BLOB NOT NULL,
  PRIMARY KEY (series, time)
) WITHOUT ROWID;

-- tier: 1 = medium (10 minute buckets), 2 = long (2 hour buckets).
CREATE TABLE rollup (
  series INTEGER NOT NULL,
  tier   INTEGER NOT NULL,
  time   INTEGER NOT NULL,
  sent   INTEGER NOT NULL,
  lost   INTEGER NOT NULL,
  min    INTEGER,
  max    INTEGER,
  hist   BLOB NOT NULL,
  PRIMARY KEY (series, tier, time)
) WITHOUT ROWID;

CREATE TABLE rollup_state (
  series    INTEGER NOT NULL,
  tier      INTEGER NOT NULL,
  watermark INTEGER NOT NULL,
  PRIMARY KEY (series, tier)
) WITHOUT ROWID;

CREATE TABLE rollup_dirty (
  series INTEGER NOT NULL,
  tier   INTEGER NOT NULL,
  time   INTEGER NOT NULL,
  PRIMARY KEY (series, tier, time)
) WITHOUT ROWID;
```

- [ ] **Step 5: Implement Open and Close**

Create `internal/store/store.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

// Package store owns the SQLite database: schema, writes, and (in later
// plans) queries, rollups and retention.
package store

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"syscall"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Options tune the writer. Zero values select the defaults.
type Options struct {
	// QueueCap is the most rounds held in memory awaiting a write. When it
	// is full the oldest are dropped. Default 10000.
	QueueCap int
	// FlushEvery is how often queued rounds are written. Default 5s. A
	// negative value disables the background writer; callers then call Flush.
	FlushEvery time.Duration
	// FlushRows triggers an early write when this many rounds are queued.
	// Default 100.
	FlushRows int
}

// Store is a handle on one data directory. It is safe for concurrent use.
type Store struct {
	wdb  *sql.DB // single connection; all writes
	rdb  *sql.DB // read-only pool
	lock *os.File
	opts Options
}

// Open locks dir (creating it if needed), opens the database inside it and
// brings its schema up to date.
func Open(dir string, opts Options) (*Store, error) {
	if opts.QueueCap == 0 {
		opts.QueueCap = 10000
	}
	if opts.FlushEvery == 0 {
		opts.FlushEvery = 5 * time.Second
	}
	if opts.FlushRows == 0 {
		opts.FlushRows = 100
	}

	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	lock, err := os.OpenFile(filepath.Join(dir, "wisping.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("store: data directory %s is in use by another wisping process: %w", dir, err)
	}

	s := &Store{lock: lock, opts: opts}
	dbPath := filepath.Join(dir, "wisping.db")

	if s.wdb, err = sql.Open("sqlite", dsn(dbPath, false)); err != nil {
		s.Close()
		return nil, fmt.Errorf("store: %w", err)
	}
	s.wdb.SetMaxOpenConns(1)
	if err := migrate(context.Background(), s.wdb); err != nil {
		s.Close()
		return nil, fmt.Errorf("store: %w", err)
	}

	if s.rdb, err = sql.Open("sqlite", dsn(dbPath, true)); err != nil {
		s.Close()
		return nil, fmt.Errorf("store: %w", err)
	}
	s.rdb.SetMaxOpenConns(4)
	if err := s.rdb.Ping(); err != nil {
		s.Close()
		return nil, fmt.Errorf("store: %w", err)
	}
	return s, nil
}

// dsn builds the connection string. auto_vacuum comes first because SQLite
// only honours it before the first table is created.
func dsn(dbPath string, readOnly bool) string {
	q := url.Values{}
	q.Add("_pragma", "auto_vacuum(INCREMENTAL)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "journal_size_limit(67108864)")
	if readOnly {
		q.Add("_pragma", "query_only(1)")
	}
	return "file:" + dbPath + "?" + q.Encode()
}

// migrate applies every embedded migration newer than the database's
// user_version, each in its own transaction.
func migrate(ctx context.Context, db *sql.DB) error {
	names, err := fs.Glob(migrationFS, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)

	var current int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&current); err != nil {
		return err
	}
	if current > len(names) {
		return fmt.Errorf("database schema version %d is newer than this binary supports (%d); upgrade wisping", current, len(names))
	}
	for i := current; i < len(names); i++ {
		body, err := migrationFS.ReadFile(names[i])
		if err != nil {
			return err
		}
		slog.Info("applying database migration", "file", path.Base(names[i]), "version", i+1)
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %s: %w", path.Base(names[i]), err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %s: %w", path.Base(names[i]), err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("migration %s: %w", path.Base(names[i]), err)
		}
	}
	return nil
}

// Close releases the database and the directory lock. It is safe to call on
// a partly opened Store.
func (s *Store) Close() error {
	var first error
	for _, db := range []*sql.DB{s.rdb, s.wdb} {
		if db != nil {
			if err := db.Close(); err != nil && first == nil {
				first = err
			}
		}
	}
	if s.lock != nil {
		if err := s.lock.Close(); err != nil && first == nil {
			first = err
		}
		s.lock = nil
	}
	s.rdb, s.wdb = nil, nil
	return first
}
```

- [ ] **Step 6: Run the tests to verify they pass**

Run: `go test -race ./internal/store/`
Expected: `ok`.

If `TestPragmas` reports `PRAGMA auto_vacuum = "0"`, the driver applied the pragmas in a different order. Fix it in `Open`, not in the test: immediately after `sql.Open` for `wdb` and before `migrate`, run `s.wdb.Exec("PRAGMA auto_vacuum = INCREMENTAL")` followed by `s.wdb.Exec("VACUUM")`, guarded by a check that `PRAGMA user_version` is 0 so it only happens on a brand-new database.

- [ ] **Step 7: Lint, check licences, commit**

```bash
git add -A && make lint && make licenses
git commit -m "Open the SQLite store with the full v1 schema

All tiers exist from the first migration so query and rollup code can
be written against the final shape, and a data directory can only be
opened by one process."
```

Expected: `make licenses` exits 0. If it reports a `modernc.org` or transitive module whose licence is not in the allowlist, stop and report the module and licence; do not widen the allowlist.

---

### Task 6: Raw write path

**Files:**
- Create: `internal/round/round.go`, `internal/store/timings.go`, `internal/store/writer.go`
- Modify: `internal/store/store.go` (add writer fields to `Store`, start the writer in `Open`, stop it in `Close`)
- Test: `internal/store/timings_test.go`, `internal/store/writer_test.go`

**Interfaces:**
- Consumes: `Store`, `Options`, `Open`, `Close`, `wdb`, `rdb`, `openTemp`, `noWriter` from Task 5.
- Produces:
  - package `round`: `type Round struct { Target, Source string; Time int64; Sent, Lost int; Timings []time.Duration }`
  - package `store`: `func EncodeTimings(t []time.Duration) []byte`, `func DecodeTimings(b []byte) ([]uint32, error)`
  - `func (s *Store) Put(r round.Round)` (never blocks, never fails)
  - `func (s *Store) Flush(ctx context.Context) error`
  - `type Stats struct { QueueDepth int; Dropped, Rejected uint64; LastWrite time.Time; LastError string }`, `func (s *Store) Stats() Stats`

Not in this task: marking `rollup_dirty` when a late round arrives, and rejecting rounds older than the raw retention horizon. Both need the rollup watermark and arrive in Plan 6.

- [ ] **Step 1: Create the Round type**

Create `internal/round/round.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

// Package round defines the one value that travels from probing to storage.
package round

import "time"

// Round is the result of probing one target once: Sent attempts, of which
// Lost got no valid answer. Timings holds one latency per successful attempt,
// so len(Timings) == Sent - Lost.
type Round struct {
	Target  string // config path, e.g. "europe/dns"
	Source  string // where it was measured from; "local" in v1
	Time    int64  // the scheduled slot, Unix seconds UTC
	Sent    int
	Lost    int
	Timings []time.Duration
}
```

- [ ] **Step 2: Write the failing timings tests**

Create `internal/store/timings_test.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package store

import (
	"bytes"
	"math"
	"testing"
	"time"
)

func TestEncodeTimingsSortsAndPacksLittleEndian(t *testing.T) {
	in := []time.Duration{3 * time.Millisecond, 258 * time.Microsecond, time.Millisecond}
	got := EncodeTimings(in)
	want := []byte{
		0x02, 0x01, 0x00, 0x00, // 258 µs
		0xe8, 0x03, 0x00, 0x00, // 1000 µs
		0xb8, 0x0b, 0x00, 0x00, // 3000 µs
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("EncodeTimings = % x\nwant           % x", got, want)
	}
	if in[0] != 3*time.Millisecond {
		t.Fatal("EncodeTimings reordered the caller's slice")
	}
}

func TestTimingsRoundTrip(t *testing.T) {
	in := []time.Duration{20 * time.Millisecond, 500 * time.Nanosecond, 2 * time.Hour, -time.Second}
	got, err := DecodeTimings(EncodeTimings(in))
	if err != nil {
		t.Fatal(err)
	}
	// negative clamps to 0, sub-microsecond truncates to 0, over-range clamps to the maximum
	want := []uint32{0, 0, 20000, math.MaxUint32}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestEncodeEmptyTimings(t *testing.T) {
	if b := EncodeTimings(nil); b == nil || len(b) != 0 {
		t.Fatalf("EncodeTimings(nil) = %v; want an empty, non-nil slice (the column is NOT NULL)", b)
	}
}

func TestDecodeTimingsRejectsBadLength(t *testing.T) {
	if _, err := DecodeTimings([]byte{1, 2, 3}); err == nil {
		t.Fatal("DecodeTimings accepted a blob whose length is not a multiple of 4")
	}
}
```

- [ ] **Step 3: Run to verify they fail**

Run: `go test ./internal/store/`
Expected: FAIL to compile with `undefined: EncodeTimings`.

- [ ] **Step 4: Implement the timings codec**

Create `internal/store/timings.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package store

import (
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"time"
)

// EncodeTimings packs latencies for the raw.timings column: sorted ascending,
// each as a little-endian unsigned 32-bit count of microseconds. Values are
// clamped to the representable range. The result is never nil.
func EncodeTimings(timings []time.Duration) []byte {
	us := make([]uint32, len(timings))
	for i, d := range timings {
		switch m := d.Microseconds(); {
		case m < 0:
			us[i] = 0
		case m > math.MaxUint32:
			us[i] = math.MaxUint32
		default:
			us[i] = uint32(m)
		}
	}
	slices.Sort(us)
	out := make([]byte, 0, 4*len(us))
	for _, v := range us {
		out = binary.LittleEndian.AppendUint32(out, v)
	}
	return out
}

// DecodeTimings unpacks a raw.timings blob into microseconds.
func DecodeTimings(b []byte) ([]uint32, error) {
	if len(b)%4 != 0 {
		return nil, errors.New("store: timings blob length is not a multiple of 4")
	}
	out := make([]uint32, len(b)/4)
	for i := range out {
		out[i] = binary.LittleEndian.Uint32(b[4*i:])
	}
	return out, nil
}
```

- [ ] **Step 5: Run to verify the timings tests pass**

Run: `go test ./internal/store/ -run Timings`
Expected: `ok`.

- [ ] **Step 6: Write the failing writer tests**

Create `internal/store/writer_test.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package store

import (
	"context"
	"testing"
	"time"

	"github.com/neverprepared/wisping/internal/round"
)

func rnd(target string, slot int64, lost int) round.Round {
	const sent = 4
	timings := make([]time.Duration, sent-lost)
	for i := range timings {
		timings[i] = time.Duration(10+i) * time.Millisecond
	}
	return round.Round{Target: target, Source: "local", Time: slot, Sent: sent, Lost: lost, Timings: timings}
}

type rawRow struct {
	target  string
	time    int64
	sent    int
	lost    int
	timings []uint32
}

func readRaw(t *testing.T, s *Store) []rawRow {
	t.Helper()
	rows, err := s.rdb.Query(`
		SELECT series.target, raw.time, raw.sent, raw.lost, raw.timings
		FROM raw JOIN series ON series.id = raw.series
		ORDER BY series.target, raw.time`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []rawRow
	for rows.Next() {
		var r rawRow
		var blob []byte
		if err := rows.Scan(&r.target, &r.time, &r.sent, &r.lost, &blob); err != nil {
			t.Fatal(err)
		}
		if r.timings, err = DecodeTimings(blob); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func TestPutThenFlushWritesRows(t *testing.T) {
	s := openTemp(t)
	s.Put(rnd("gw", 1000, 1))
	s.Put(rnd("gw", 1060, 0))
	s.Put(rnd("europe/dns", 1000, 4))

	if got := s.Stats().QueueDepth; got != 3 {
		t.Fatalf("QueueDepth before flush = %d, want 3", got)
	}
	if err := s.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}

	rows := readRaw(t, s)
	if len(rows) != 3 {
		t.Fatalf("got %d rows, want 3: %+v", len(rows), rows)
	}
	if r := rows[0]; r.target != "europe/dns" || r.lost != 4 || len(r.timings) != 0 {
		t.Errorf("total-loss row = %+v", r)
	}
	if r := rows[1]; r.target != "gw" || r.time != 1000 || r.sent != 4 || r.lost != 1 ||
		len(r.timings) != 3 || r.timings[0] != 10000 || r.timings[2] != 12000 {
		t.Errorf("gw@1000 = %+v", r)
	}

	st := s.Stats()
	if st.QueueDepth != 0 || st.LastError != "" || st.LastWrite.IsZero() {
		t.Errorf("stats after flush = %+v", st)
	}
}

func TestDuplicateSlotIsIgnored(t *testing.T) {
	s := openTemp(t)
	s.Put(rnd("gw", 1000, 0))
	if err := s.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.Put(rnd("gw", 1000, 3)) // same target, source and slot
	if err := s.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows := readRaw(t, s)
	if len(rows) != 1 || rows[0].lost != 0 {
		t.Fatalf("rows = %+v; want only the first round", rows)
	}
}

func TestSeriesAreReusedAcrossFlushesAndReopen(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, noWriter)
	if err != nil {
		t.Fatal(err)
	}
	s.Put(rnd("gw", 1000, 0))
	s.Flush(context.Background())
	s.Put(rnd("gw", 1060, 0))
	s.Flush(context.Background())
	s.Close()

	s, err = Open(dir, noWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Put(rnd("gw", 1120, 0))
	if err := s.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	var series, raw int
	s.rdb.QueryRow(`SELECT count(*) FROM series`).Scan(&series)
	s.rdb.QueryRow(`SELECT count(*) FROM raw`).Scan(&raw)
	if series != 1 || raw != 3 {
		t.Fatalf("series = %d, raw = %d; want 1 and 3", series, raw)
	}
}

func TestInvalidRoundsAreRejected(t *testing.T) {
	s := openTemp(t)
	bad := []round.Round{
		{Target: "", Source: "local", Time: 1, Sent: 1, Lost: 1},
		{Target: "gw", Source: "", Time: 1, Sent: 1, Lost: 1},
		{Target: "gw", Source: "local", Time: 1, Sent: 0, Lost: 0},
		{Target: "gw", Source: "local", Time: 1, Sent: 2, Lost: 3},
		{Target: "gw", Source: "local", Time: 1, Sent: 2, Lost: 0, Timings: []time.Duration{time.Millisecond}},
	}
	for _, r := range bad {
		s.Put(r)
	}
	st := s.Stats()
	if st.Rejected != uint64(len(bad)) || st.QueueDepth != 0 {
		t.Fatalf("stats = %+v; want %d rejected and an empty queue", st, len(bad))
	}
}

func TestFullQueueDropsOldest(t *testing.T) {
	s, err := Open(t.TempDir(), Options{FlushEvery: -1, QueueCap: 3, FlushRows: 1000})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for slot := int64(1); slot <= 5; slot++ {
		s.Put(rnd("gw", slot*60, 0))
	}
	st := s.Stats()
	if st.QueueDepth != 3 || st.Dropped != 2 {
		t.Fatalf("stats = %+v; want depth 3 and 2 dropped", st)
	}
	if err := s.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows := readRaw(t, s)
	if len(rows) != 3 || rows[0].time != 180 || rows[2].time != 300 {
		t.Fatalf("rows = %+v; want the newest three slots 180, 240, 300", rows)
	}
}

func TestFailedFlushKeepsRoundsAndRecovers(t *testing.T) {
	s := openTemp(t)
	if _, err := s.wdb.Exec(`ALTER TABLE raw RENAME TO raw_hidden`); err != nil {
		t.Fatal(err)
	}
	s.Put(rnd("gw", 1000, 0))
	if err := s.Flush(context.Background()); err == nil {
		t.Fatal("Flush succeeded although the table is missing")
	}
	st := s.Stats()
	if st.QueueDepth != 1 || st.LastError == "" {
		t.Fatalf("stats after failed flush = %+v; want the round kept and an error recorded", st)
	}

	if _, err := s.wdb.Exec(`ALTER TABLE raw_hidden RENAME TO raw`); err != nil {
		t.Fatal(err)
	}
	if err := s.Flush(context.Background()); err != nil {
		t.Fatalf("Flush after repair: %v", err)
	}
	if rows := readRaw(t, s); len(rows) != 1 {
		t.Fatalf("rows = %+v; want the retried round", rows)
	}
	if st := s.Stats(); st.LastError != "" {
		t.Fatalf("LastError not cleared: %q", st.LastError)
	}
}

func TestBackgroundWriterFlushesOnRowCount(t *testing.T) {
	s, err := Open(t.TempDir(), Options{FlushEvery: time.Hour, FlushRows: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Put(rnd("gw", 1000, 0))
	s.Put(rnd("gw", 1060, 0))

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(readRaw(t, s)) == 2 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("background writer did not flush after FlushRows rounds were queued")
}

func TestCloseFlushesQueuedRounds(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, Options{FlushEvery: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	s.Put(rnd("gw", 1000, 0))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err = Open(dir, noWriter)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if rows := readRaw(t, s); len(rows) != 1 {
		t.Fatalf("rows after reopen = %+v; want the round flushed by Close", rows)
	}
}
```

- [ ] **Step 7: Run to verify they fail**

Run: `go test ./internal/store/`
Expected: FAIL to compile with `s.Put undefined`, `s.Flush undefined`, `s.Stats undefined`.

- [ ] **Step 8: Implement the writer**

Create `internal/store/writer.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package store

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"github.com/neverprepared/wisping/internal/round"
)

// Stats describes the writer, for the health endpoint.
type Stats struct {
	QueueDepth int       // rounds waiting to be written
	Dropped    uint64    // rounds discarded because the queue was full
	Rejected   uint64    // rounds discarded because they were malformed
	LastWrite  time.Time // last successful write; zero if none yet
	LastError  string    // last write error; empty once a write succeeds
}

// Put queues a round for writing. It never blocks and never fails: a storage
// problem must not stop probing. A malformed round is counted and discarded;
// when the queue is full the oldest rounds are discarded to make room.
func (s *Store) Put(r round.Round) {
	valid := r.Target != "" && r.Source != "" && r.Sent > 0 &&
		r.Lost >= 0 && r.Lost <= r.Sent && len(r.Timings) == r.Sent-r.Lost

	s.mu.Lock()
	if !valid {
		s.rejected++
		s.mu.Unlock()
		return
	}
	if over := len(s.queue) + 1 - s.opts.QueueCap; over > 0 {
		s.queue = s.queue[over:]
		s.dropped += uint64(over)
	}
	s.queue = append(s.queue, r)
	depth := len(s.queue)
	s.mu.Unlock()

	if depth >= s.opts.FlushRows {
		select {
		case s.kick <- struct{}{}:
		default: // a flush is already requested
		}
	}
}

// Stats returns a snapshot of the writer's state.
func (s *Store) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Stats{
		QueueDepth: len(s.queue),
		Dropped:    s.dropped,
		Rejected:   s.rejected,
		LastWrite:  s.lastWrite,
		LastError:  s.lastErr,
	}
}

// Flush writes every queued round in one transaction. If the write fails the
// rounds go back on the queue to be retried, subject to the queue's capacity.
func (s *Store) Flush(ctx context.Context) error {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()

	s.mu.Lock()
	batch := s.queue
	s.queue = nil
	s.mu.Unlock()
	if len(batch) == 0 {
		return nil
	}

	added, err := s.writeBatch(ctx, batch)

	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.lastErr = err.Error()
		merged := append(batch, s.queue...) // failed rounds are older, so they go first
		if over := len(merged) - s.opts.QueueCap; over > 0 {
			merged = merged[over:]
			s.dropped += uint64(over)
		}
		s.queue = merged
		return err
	}
	for key, id := range added {
		s.seriesIDs[key] = id
	}
	s.lastErr = ""
	s.lastWrite = time.Now()
	return nil
}

// writeBatch inserts the rounds and returns the series IDs it had to look up,
// which the caller caches only once the transaction has committed.
func (s *Store) writeBatch(ctx context.Context, batch []round.Round) (map[string]int64, error) {
	tx, err := s.wdb.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() // no effect after Commit

	insert, err := tx.PrepareContext(ctx, `
		INSERT INTO raw (series, time, sent, lost, timings) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT DO NOTHING`)
	if err != nil {
		return nil, err
	}
	defer insert.Close()

	added := map[string]int64{}
	for _, r := range batch {
		key := r.Target + "\x00" + r.Source
		s.mu.Lock()
		id, ok := s.seriesIDs[key]
		s.mu.Unlock()
		if !ok {
			id, ok = added[key]
		}
		if !ok {
			if id, err = seriesID(ctx, tx, r.Target, r.Source); err != nil {
				return nil, err
			}
			added[key] = id
		}
		if _, err := insert.ExecContext(ctx, id, r.Time, r.Sent, r.Lost, EncodeTimings(r.Timings)); err != nil {
			return nil, err
		}
	}
	return added, tx.Commit()
}

func seriesID(ctx context.Context, tx *sql.Tx, target, source string) (int64, error) {
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO series (target, source) VALUES (?, ?) ON CONFLICT DO NOTHING`, target, source); err != nil {
		return 0, err
	}
	var id int64
	err := tx.QueryRowContext(ctx,
		`SELECT id FROM series WHERE target = ? AND source = ?`, target, source).Scan(&id)
	return id, err
}

// loop is the background writer: it flushes on a timer and when Put signals
// that enough rounds are queued.
func (s *Store) loop() {
	defer s.wg.Done()
	ticker := time.NewTicker(s.opts.FlushEvery)
	defer ticker.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-ticker.C:
		case <-s.kick:
		}
		if err := s.Flush(context.Background()); err != nil {
			slog.Error("writing rounds failed; will retry", "err", err)
		}
	}
}
```

- [ ] **Step 9: Wire the writer into Store**

In `internal/store/store.go`:

Add `"sync"` and `"github.com/neverprepared/wisping/internal/round"` to the imports.

Replace the `Store` struct with:

```go
// Store is a handle on one data directory. It is safe for concurrent use.
type Store struct {
	wdb  *sql.DB // single connection; all writes
	rdb  *sql.DB // read-only pool
	lock *os.File
	opts Options

	flushMu sync.Mutex // serialises Flush

	mu        sync.Mutex // guards the fields below
	queue     []round.Round
	seriesIDs map[string]int64 // "target\x00source" -> series.id
	dropped   uint64
	rejected  uint64
	lastWrite time.Time
	lastErr   string

	kick chan struct{} // asks the writer to flush now
	done chan struct{} // closed to stop the writer
	wg   sync.WaitGroup
}
```

In `Open`, replace `s := &Store{lock: lock, opts: opts}` with:

```go
	s := &Store{
		lock:      lock,
		opts:      opts,
		seriesIDs: map[string]int64{},
		kick:      make(chan struct{}, 1),
		done:      make(chan struct{}),
	}
```

and replace the final `return s, nil` of `Open` with:

```go
	if opts.FlushEvery > 0 {
		s.wg.Add(1)
		go s.loop()
	}
	return s, nil
```

Replace `Close` with:

```go
// Close stops the writer, writes anything still queued, and releases the
// database and the directory lock. It is safe to call on a partly opened
// Store, and safe to call twice.
func (s *Store) Close() error {
	var first error
	if s.done != nil {
		close(s.done)
		s.done = nil
		s.wg.Wait()
		if s.wdb != nil {
			if err := s.Flush(context.Background()); err != nil {
				first = err
			}
		}
	}
	for _, db := range []*sql.DB{s.rdb, s.wdb} {
		if db != nil {
			if err := db.Close(); err != nil && first == nil {
				first = err
			}
		}
	}
	if s.lock != nil {
		if err := s.lock.Close(); err != nil && first == nil {
			first = err
		}
		s.lock = nil
	}
	s.rdb, s.wdb = nil, nil
	return first
}
```

- [ ] **Step 10: Run every store test with the race detector**

Run: `go test -race ./internal/store/`
Expected: `ok`. Run it three times (`-count=3`) to shake out timing problems in `TestBackgroundWriterFlushesOnRowCount`.

- [ ] **Step 11: Lint and commit**

```bash
go test -race ./... && git add -A && make lint
git commit -m "Write probe rounds to the raw tier in batches

Put never blocks or fails, because a full disk or a locked database
must not stop measurement; rounds wait in a bounded queue and the
oldest are dropped and counted when it overflows."
```

---

### Task 7: Measure on-disk size and record it in the spec

**Files:**
- Create: `internal/store/sizing_test.go`
- Modify: `docs/superpowers/specs/2026-12-21-wisping-design.md` (the "Sizing" subsection of section 3)

**Interfaces:**
- Consumes: `Open`, `Options`, `Put`, `Flush`, `wdb` from Tasks 5 and 6; `hist.New`, `Add`, `Encode` from Task 4; `round.Round`.
- Produces: measured figures in the spec. No code that other tasks call.

Why this task exists: the spec's size figures for rollup tiers are unmeasured because the histogram encoding is new. The spec says that if a histogram row averages more than twice the 80-byte baseline (that is, more than 160 bytes), the encoding must be revisited before the rollup job is built.

- [ ] **Step 1: Write the measurement**

Create `internal/store/sizing_test.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package store

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/neverprepared/wisping/internal/hist"
	"github.com/neverprepared/wisping/internal/round"
)

// sample draws a latency in microseconds: log-normal around 20 ms, with one
// attempt in a hundred ten times slower, as a congested link behaves.
func sample(rng *rand.Rand) uint32 {
	v := math.Exp(rng.NormFloat64()*0.25 + math.Log(20_000))
	if rng.Intn(100) == 0 {
		v *= 10
	}
	return uint32(v)
}

// TestSizing measures the database size at default retention. It writes
// several hundred thousand rows, so it only runs when asked:
//
//	WISPING_SIZING=1 go test ./internal/store/ -run TestSizing -v -timeout 30m
func TestSizing(t *testing.T) {
	if os.Getenv("WISPING_SIZING") == "" {
		t.Skip("set WISPING_SIZING=1 to run the size measurement")
	}
	const (
		targets    = 5
		pings      = 20
		rawRounds  = 30 * 24 * 60      // 30 days at 60 s
		mediumRows = 365 * 24 * 6      // 1 year of 10-minute buckets
		longRows   = 5 * 365 * 12      // 5 years of 2-hour buckets
		perMedium  = 10 * pings        // attempts pooled into a 10-minute bucket
		perLong    = 120 * pings       // attempts pooled into a 2-hour bucket
	)
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(dir, Options{FlushEvery: -1, QueueCap: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(42))

	// Raw tier, written time-major as the live writer would.
	for slot := 0; slot < rawRounds; slot++ {
		for tg := 0; tg < targets; tg++ {
			timings := make([]time.Duration, pings)
			for i := range timings {
				timings[i] = time.Duration(sample(rng)) * time.Microsecond
			}
			s.Put(round.Round{
				Target: fmt.Sprintf("region-%d/host", tg), Source: "local",
				Time: int64(slot) * 60, Sent: pings, Timings: timings,
			})
		}
		if slot%500 == 499 {
			if err := s.Flush(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	rawBytes := dbSize(t, s, dir)

	// Rollup tiers, with histograms built from the same distribution.
	fill := func(tier, rows, pooled int, bucket int64) {
		for row := 0; row < rows; row++ {
			tx, err := s.wdb.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			for tg := 1; tg <= targets; tg++ {
				h := hist.New()
				lo, hi := uint32(math.MaxUint32), uint32(0)
				for i := 0; i < pooled; i++ {
					v := sample(rng)
					h.Add(v)
					lo, hi = min(lo, v), max(hi, v)
				}
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO rollup (series, tier, time, sent, lost, min, max, hist) VALUES (?, ?, ?, ?, 0, ?, ?, ?)`,
					tg, tier, int64(row)*bucket, pooled, lo, hi, h.Encode()); err != nil {
					t.Fatal(err)
				}
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
		}
	}
	fill(1, mediumRows, perMedium, 600)
	mediumBytes := dbSize(t, s, dir) - rawBytes
	fill(2, longRows, perLong, 7200)
	total := dbSize(t, s, dir)
	longBytes := total - rawBytes - mediumBytes

	var avgMedium, avgLong float64
	s.wdb.QueryRow(`SELECT avg(length(hist)) FROM rollup WHERE tier = 1`).Scan(&avgMedium)
	s.wdb.QueryRow(`SELECT avg(length(hist)) FROM rollup WHERE tier = 2`).Scan(&avgLong)
	s.Close()

	mb := func(b int64) float64 { return float64(b) / targets / 1e6 }
	t.Logf("per target: raw %.2f MB, medium %.2f MB, long %.2f MB, total %.2f MB",
		mb(rawBytes), mb(mediumBytes), mb(longBytes), mb(total))
	t.Logf("100 targets: %.2f GB", float64(total)/targets*100/1e9)
	t.Logf("average histogram blob: medium %.0f bytes, long %.0f bytes (revisit the encoding above 160)",
		avgMedium, avgLong)
}

// dbSize checkpoints the write-ahead log and returns the database file size.
func dbSize(t *testing.T, s *Store, dir string) int64 {
	t.Helper()
	if _, err := s.wdb.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "wisping.db"))
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}
```

- [ ] **Step 2: Confirm it is skipped by default**

Run: `go test ./internal/store/ -run TestSizing -v`
Expected: `--- SKIP: TestSizing` with the message about `WISPING_SIZING`.

- [ ] **Step 3: Run the measurement**

Run: `WISPING_SIZING=1 go test ./internal/store/ -run TestSizing -v -timeout 30m`
Expected: PASS after a few minutes, with three log lines. Copy the three lines; they are the deliverable.

- [ ] **Step 4: Record the result in the spec**

In `docs/superpowers/specs/2026-12-21-wisping-design.md`, replace the whole body of the `### Sizing` subsection (from "Measured by the storage review" to "revisited before step 6.") with a paragraph of this shape, substituting the measured numbers for each letter:

```markdown
Measured on 2026-12-21 with `TestSizing` (5 synthetic targets, 20 pings every
60 seconds, default retention, log-normal latencies around 20 ms): per target,
raw A MB, medium B MB, long C MB, total D MB; about E GB for 100 targets.
Histogram blobs average F bytes in the medium tier and G bytes in the long
tier. Real links with wider latency spread will produce larger histograms.
```

Use the date you ran it.

- [ ] **Step 5: Apply the spec's threshold**

If either average histogram size is above 160 bytes: do not change any code. Add this sentence to the end of the paragraph, then stop and report the numbers to the project owner, because the spec requires the encoding to be revisited before Plan 6:

```markdown
This exceeds the 160-byte threshold, so the histogram encoding is to be
revisited before the rollup job is built.
```

If both are at or below 160 bytes, add instead:

```markdown
Both are within the 160-byte threshold, so the encoding stands.
```

- [ ] **Step 6: Final verification and commit**

```bash
git add -A
make lint && make test && make build && make licenses
./bin/wisping version
git commit -m "Measure storage size and record it in the spec

The histogram rollup encoding was chosen without size data; this
replaces the estimate with a measurement and applies the spec's
threshold for revisiting it."
```

Expected: every make target exits 0 and `wisping dev` is printed.

---

## Done when

- `make lint`, `make test`, `make build` and `make licenses` all pass on a clean checkout of `feat/foundation`.
- `./bin/wisping check-config --config <file>` accepts the example in spec section 6 and rejects each error case in `validate_test.go` with a message naming the target.
- The Store writes rounds to `raw`, survives a failed write without losing or blocking, and refuses a second process.
- The spec's Sizing subsection holds measured numbers.

## Deferred to later plans

| Item | Plan |
|---|---|
| Watching the config file and publishing new snapshots | 2 |
| The `Sink` interface that wraps `Store.Put` | 2 |
| Queries, tier selection, exact quantiles from raw rows | 3 |
| Structured logging setup and the health endpoint | 3 |
| Marking `rollup_dirty`, rejecting rounds past the raw horizon, rollup and retention jobs | 6 |
| `backup` and `licenses` subcommands, third-party notices | 8 |
