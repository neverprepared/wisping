# Wisping Plan 2a: ICMP Probe Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A tested ICMP echo probe that runs one round against one address and reports per-attempt latencies and losses, on macOS and Linux, without root.

**Architecture:** `internal/probe` holds what all probes share: the `Probe` contract and name resolution. `internal/probe/icmp` implements the contract with one shared socket per address family, read by a single goroutine that hands each reply to the attempt waiting for it. Nothing calls the probe yet; the scheduler that does is Plan 2b.

**Tech Stack:** Go 1.27, `golang.org/x/net` v0.65.0 (BSD-3-Clause) for ICMP sockets and message encoding. No other new dependency.

**Spec:** `docs/superpowers/specs/2026-12-21-wisping-design.md`. Read section 4 ("Probes") before starting. This plan implements the ICMP half of build step 2 in section 14.

## Plan series

Build step 2 of the spec is split in two, because the probe and the scheduler are independently testable:

1. Foundation (merged)
2. **a. ICMP probe (this plan):** probe contract, name resolution, ICMP engine
   **b.** Scheduler, Sink, config watching, `wisping serve`, systemd unit
3. Query rules, HTTP API, Host protection, health, logging
4. UI shell and smoke renderer
5. TCP, DNS and HTTP probes
6. Rollup and retention jobs
7. Percentiles renderer and the switcher
8. Backup command, notices, packaging, documentation

## How this plan's code was produced

Every code block below was compiled and run before the plan was written, in a scratch copy of `main`:

- macOS (arm64): `go test -race -count=3 ./internal/probe/...` passes; the socket opens in datagram mode.
- Linux container (kernel 7.2), uid 1000 with ping sockets permitted: all tests pass in datagram mode, IPv4 and IPv6.
- Linux container, root with `net.ipv4.ping_group_range` closed: all tests pass in raw mode, IPv4 and IPv6.
- Linux container, uid 1000 with ping sockets closed: no socket can be opened; the tests skip, or fail when `WISPING_REQUIRE_ICMP` is set.

So a test that fails for you is far more likely a transcription slip or an environment difference than a wrong design. Compare your file with the plan before changing anything.

## Verified platform behaviour (why the matcher is built this way)

Confirmed by experiment on 2026-12-21, not assumed:

| | Linux datagram socket | macOS datagram socket | Raw socket |
|---|---|---|---|
| Echo ID in the reply | Rewritten by the kernel to the socket's local port | Preserved | Preserved |
| Which socket gets a reply | Only the one that sent the request | Every ICMP datagram socket on the host | Every raw ICMP socket on the host |
| Needs | `net.ipv4.ping_group_range` to include the process's group (governs IPv6 too) | Nothing | `CAP_NET_RAW` on Linux; root on macOS |

Consequences the code relies on:

- A reply is matched on **source address, sequence number and a token in the payload**. The payload is the one field no kernel rewrites.
- The echo ID is checked only where it is preserved (raw sockets, and any non-Linux system).
- With `ping_group_range` closed, the datagram socket fails even for root, so the raw fallback is what a root or `CAP_NET_RAW` process gets.
- A non-root user given `CAP_NET_RAW` only in the bounding set (Docker `--cap-add` with `--user`) still cannot open a raw socket. The capability must be ambient, which is what the systemd unit in Plan 2b arranges.

## Global Constraints

- Module path `github.com/neverprepared/wisping`. Work on a branch named `feat/icmp-probe` created from `plan/02a-icmp-probe` (the branch that carries this plan), so one pull request delivers the plan and its code. Commit after every task. Do not push.
- Every `.go`, `.sql`, `.sh`, `.yml`, `.yaml` file and the `Makefile` starts with these two lines in its comment syntax: `SPDX-License-Identifier: GPL-2.0-or-later` and `Copyright (C) 2026 The Wisping Authors`. `make lint` enforces both.
- Dependencies that end up in the binary may only be licensed MIT, ISC, BSD-2-Clause, BSD-3-Clause, 0BSD, Unlicense, CC0-1.0, or SQLite's public-domain dedication. The only dependency this plan adds is `golang.org/x/net` v0.65.0. `make licenses` must pass.
- **Never open the upstream SmokePing source**, and never paste any of it into a prompt. Behaviour comes from the spec only.
- Never run `go get -u`. Adding `golang.org/x/net` raises `golang.org/x/sys` to v0.51.0; that is expected. `modernc.org/libc` must not change.
- Probes never return errors: an attempt that fails for any reason is a lost attempt (spec section 2, rule 2).
- All probes are open loop: attempt `k` is sent at `roundStart + k × spacing` regardless of outstanding attempts, each with its own deadline `sendTime + timeout`; the round returns as soon as every attempt is settled (spec section 4, "Pacing").
- The ICMP payload is 56 bytes including the token (spec section 4).
- Run `gofmt -w .` after writing or editing any Go file. `make lint` only sees git-tracked files, so `git add -A` before linting.
- Commit messages: imperative mood, say why.

## File Structure

| File | Responsibility |
|---|---|
| `internal/probe/probe.go` | `Probe`, `RoundSettings`, `ResolvedTarget`, `Result`, `AllLost`, `SettingsFor` |
| `internal/probe/resolve.go` | `Resolver`, `Resolve`: one address per round, by family policy |
| `internal/probe/icmp/packet.go` | Build an echo request; recognise one of our echo replies |
| `internal/probe/icmp/conn.go` | One socket per family: open (datagram, then raw), read loop, reply matching, one ping |
| `internal/probe/icmp/engine.go` | `Engine`: the `Probe` implementation; lazy sockets; open-loop round |
| `.github/workflows/ci.yml` | Permit ping sockets on the runner and forbid skipping the ICMP tests |

---

### Task 1: Probe contract and name resolution

**Files:**
- Create: `internal/probe/probe.go`, `internal/probe/resolve.go`
- Test: `internal/probe/resolve_test.go`
- Modify: `go.mod`, `go.sum`

**Interfaces:**
- Consumes: `config.Target`, `config.Settings`, `config.ResolveTimeout` (2 seconds), `config.Parse` from `internal/config`.
- Produces (package `probe`):
  - `type RoundSettings struct { Pings int; Spacing, Timeout, ConnectTimeout time.Duration }`
  - `func SettingsFor(t *config.Target) RoundSettings`
  - `type ResolvedTarget struct { Target *config.Target; Addr netip.Addr }`
  - `type Result struct { Sent, Lost int; Timings []time.Duration }`
  - `func AllLost(pings int) Result`
  - `type Probe interface { Round(ctx context.Context, t ResolvedTarget, s RoundSettings) Result }`
  - `type Resolver interface { LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) }` (`*net.Resolver` satisfies it)
  - `func Resolve(ctx context.Context, r Resolver, host, family string) (netip.Addr, error)`

- [ ] **Step 1: Create the branch and add the dependency**

```bash
git checkout -b feat/icmp-probe plan/02a-icmp-probe
go get golang.org/x/net@v0.65.0
```

Expected: `go.mod` gains `golang.org/x/net v0.65.0` and `golang.org/x/sys` becomes `v0.51.0`. Nothing imports `x/net` until Task 2, so it is marked `// indirect` for now.

- [ ] **Step 2: Write the failing test**

Create `internal/probe/resolve_test.go`:

```go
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
```

- [ ] **Step 3: Run it to verify it fails**

Run: `go test ./internal/probe/`
Expected: FAIL to compile with `undefined: Resolve`, `undefined: SettingsFor`, `undefined: RoundSettings`.

- [ ] **Step 4: Write the contract**

Create `internal/probe/probe.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

// Package probe defines what every probe has in common: the contract the
// scheduler calls, and name resolution before a round.
package probe

import (
	"context"
	"net/netip"
	"time"

	"github.com/neverprepared/wisping/internal/config"
)

// RoundSettings are the timing rules for one round.
type RoundSettings struct {
	Pings          int
	Spacing        time.Duration // gap between the starts of successive attempts
	Timeout        time.Duration // per attempt, from the moment it is sent
	ConnectTimeout time.Duration // tcp and http only
}

// SettingsFor extracts a target's round settings from its config.
func SettingsFor(t *config.Target) RoundSettings {
	s := t.Settings
	return RoundSettings{Pings: s.Pings, Spacing: s.Spacing, Timeout: s.Timeout, ConnectTimeout: s.ConnectTimeout}
}

// ResolvedTarget is a config target plus the address chosen for this round.
type ResolvedTarget struct {
	Target *config.Target
	Addr   netip.Addr
}

// Result is the outcome of one round. Timings holds one latency per
// successful attempt, in no particular order, so len(Timings) == Sent - Lost.
type Result struct {
	Sent    int
	Lost    int
	Timings []time.Duration
}

// AllLost is the result of a round in which no attempt succeeded, including
// one that could not start because the name did not resolve.
func AllLost(pings int) Result {
	return Result{Sent: pings, Lost: pings}
}

// Probe runs one round against one target. It never returns an error: an
// attempt that fails for any reason is a lost attempt.
//
// Attempts are open loop: attempt k is sent at start + k*Spacing whether or
// not earlier attempts have been answered, and each has its own deadline of
// Timeout after it was sent. Round returns once every attempt is settled.
type Probe interface {
	Round(ctx context.Context, t ResolvedTarget, s RoundSettings) Result
}
```

- [ ] **Step 5: Write name resolution**

Create `internal/probe/resolve.go`:

```go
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
```

- [ ] **Step 6: Run the tests to verify they pass**

Run: `go test -race ./internal/probe/`
Expected: `ok`. It takes about 2 seconds, because `TestResolveGivesUpAfterTheTimeout` waits out the real resolve timeout.

- [ ] **Step 7: Lint, check licences, commit**

```bash
gofmt -w . && git add -A && make lint && make licenses
git commit -m "Define the probe contract and per-round name resolution

Every probe shares the same round shape and the same rule for picking
one address, so a target never flips between address families."
```

---

### Task 2: ICMP echo packets

**Files:**
- Create: `internal/probe/icmp/packet.go`
- Test: `internal/probe/icmp/packet_test.go`

**Interfaces:**
- Consumes: `golang.org/x/net/icmp` (imported as `xicmp`, because this package is itself named `icmp`), `golang.org/x/net/ipv4`, `golang.org/x/net/ipv6`.
- Produces (package `icmp`, all unexported):
  - `const payloadLen = 56`, `const protoICMPv4 = 1`, `const protoICMPv6 = 58`
  - `func buildEcho(v6 bool, id int, seq uint16, token, counter uint64) ([]byte, error)`
  - `type reply struct { id int; seq uint16; token, counter uint64 }`
  - `func parseReply(v6 bool, b []byte) (reply, bool)`

Background: the payload carries a `token` (random per process) and a `counter` (unique per attempt). They are what lets a reply be matched to its request on every platform, since the kernel may rewrite the echo ID.

- [ ] **Step 1: Write the failing test**

Create `internal/probe/icmp/packet_test.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package icmp

import (
	"testing"

	xicmp "golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// asReply turns an echo request built by buildEcho into the reply a host
// would send: same body, reply type.
func asReply(t *testing.T, v6 bool, request []byte) []byte {
	t.Helper()
	proto := protoICMPv4
	if v6 {
		proto = protoICMPv6
	}
	msg, err := xicmp.ParseMessage(proto, request)
	if err != nil {
		t.Fatal(err)
	}
	msg.Type = ipv4.ICMPTypeEchoReply
	if v6 {
		msg.Type = ipv6.ICMPTypeEchoReply
	}
	out, err := msg.Marshal(nil)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestEchoRoundTrip(t *testing.T) {
	for _, v6 := range []bool{false, true} {
		req, err := buildEcho(v6, 0x1234, 65535, 0xdeadbeefcafef00d, 42)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(req) - 8; got != payloadLen {
			t.Errorf("v6=%v: payload is %d bytes, want %d", v6, got, payloadLen)
		}
		got, ok := parseReply(v6, asReply(t, v6, req))
		want := reply{id: 0x1234, seq: 65535, token: 0xdeadbeefcafef00d, counter: 42}
		if !ok || got != want {
			t.Errorf("v6=%v: parseReply = %+v, %v; want %+v, true", v6, got, ok, want)
		}
	}
}

func TestParseReplyRejectsEverythingElse(t *testing.T) {
	req4, _ := buildEcho(false, 1, 1, 1, 1)
	req6, _ := buildEcho(true, 1, 1, 1, 1)
	short, _ := (&xicmp.Message{Type: ipv4.ICMPTypeEchoReply, Body: &xicmp.Echo{ID: 1, Seq: 1, Data: []byte("short")}}).Marshal(nil)
	unreachable, _ := (&xicmp.Message{Type: ipv4.ICMPTypeDestinationUnreachable, Body: &xicmp.DstUnreach{Data: make([]byte, 28)}}).Marshal(nil)

	cases := map[string]struct {
		v6 bool
		b  []byte
	}{
		"an IPv4 echo request":            {false, req4},
		"an IPv6 echo request":            {true, req6},
		"a reply with a foreign payload":  {false, short},
		"a destination-unreachable error": {false, unreachable},
		"an IPv4 reply read as IPv6":      {true, asReply(t, false, req4)},
		"truncated bytes":                 {false, []byte{0, 0, 0}},
		"nothing":                         {false, nil},
	}
	for name, c := range cases {
		if _, ok := parseReply(c.v6, c.b); ok {
			t.Errorf("parseReply accepted %s", name)
		}
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

Run: `go test ./internal/probe/icmp/`
Expected: FAIL to compile with `undefined: buildEcho`, `undefined: parseReply`, `undefined: protoICMPv4`.

- [ ] **Step 3: Implement**

Create `internal/probe/icmp/packet.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

// Package icmp is the ICMP echo probe.
package icmp

import (
	"encoding/binary"

	xicmp "golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// payloadLen is the size of the echo payload: an 8-byte process token, an
// 8-byte attempt counter, and zero padding.
const payloadLen = 56

// IANA protocol numbers, as ParseMessage wants them.
const (
	protoICMPv4 = 1
	protoICMPv6 = 58
)

// buildEcho returns an echo request ready to send.
func buildEcho(v6 bool, id int, seq uint16, token, counter uint64) ([]byte, error) {
	payload := make([]byte, payloadLen)
	binary.BigEndian.PutUint64(payload[0:8], token)
	binary.BigEndian.PutUint64(payload[8:16], counter)

	msg := xicmp.Message{
		Type: ipv4.ICMPTypeEcho,
		Body: &xicmp.Echo{ID: id, Seq: int(seq), Data: payload},
	}
	if v6 {
		msg.Type = ipv6.ICMPTypeEchoRequest
	}
	// A nil pseudo-header leaves the ICMPv6 checksum to the kernel, which
	// fills it in for both datagram and raw ICMPv6 sockets.
	return msg.Marshal(nil)
}

// reply is what parseReply extracts from an echo reply.
type reply struct {
	id      int
	seq     uint16
	token   uint64
	counter uint64
}

// parseReply decodes b and reports whether it is an echo reply carrying one
// of our payloads. Everything else that reaches an ICMP socket (echo
// requests, errors, neighbour discovery, other programs' pings with short
// payloads) yields false.
func parseReply(v6 bool, b []byte) (reply, bool) {
	proto, want := protoICMPv4, xicmp.Type(ipv4.ICMPTypeEchoReply)
	if v6 {
		proto, want = protoICMPv6, ipv6.ICMPTypeEchoReply
	}
	msg, err := xicmp.ParseMessage(proto, b)
	if err != nil || msg.Type != want {
		return reply{}, false
	}
	echo, ok := msg.Body.(*xicmp.Echo)
	if !ok || len(echo.Data) < 16 {
		return reply{}, false
	}
	return reply{
		id:      echo.ID,
		seq:     uint16(echo.Seq),
		token:   binary.BigEndian.Uint64(echo.Data[0:8]),
		counter: binary.BigEndian.Uint64(echo.Data[8:16]),
	}, true
}
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test -race ./internal/probe/icmp/`
Expected: `ok`.

- [ ] **Step 5: Lint, check licences, commit**

```bash
gofmt -w . && go mod tidy && git add -A && make lint && make licenses
git commit -m "Build and recognise ICMP echo packets carrying a process token

The payload token and attempt counter are the only fields no kernel
rewrites, so they are what replies will be matched on."
```

Expected: after `go mod tidy`, `golang.org/x/net` is no longer marked `// indirect` in `go.mod`.

---

### Task 3: ICMP socket and reply matching

**Files:**
- Create: `internal/probe/icmp/conn.go`
- Test: `internal/probe/icmp/conn_test.go`

**Interfaces:**
- Consumes: `buildEcho`, `parseReply`, `reply` from Task 2.
- Produces (package `icmp`):
  - `type Mode string`, `const ModeDatagram Mode = "datagram"`, `const ModeRaw Mode = "raw"` (exported; health reporting uses them later)
  - unexported `type waitKey struct { addr netip.Addr; seq uint16; counter uint64 }`
  - unexported `type conn struct` with fields `pc *xicmp.PacketConn`, `v6 bool`, `mode Mode`, `token uint64`, `id int`, `checkID bool`, `mu sync.Mutex`, `seq uint16`, `waiters map[waitKey]chan time.Time`
  - `func open(v6 bool, token uint64) (*conn, error)`
  - `func (c *conn) deliver(src netip.Addr, r reply, at time.Time) bool`
  - `func (c *conn) ping(ctx context.Context, dst netip.Addr, counter uint64, timeout time.Duration) (time.Duration, bool)`
  - `func (c *conn) close()`
  - `func peerAddr(a net.Addr) (netip.Addr, bool)`

The tests in this task exercise `deliver` and `peerAddr` directly, on a `conn` with no socket, so they run anywhere. `open` and `ping` need a real socket and are covered by Task 4's loopback tests.

- [ ] **Step 1: Write the failing test**

Create `internal/probe/icmp/conn_test.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package icmp

import (
	"net"
	"net/netip"
	"testing"
	"time"
)

// matcher returns a conn with no socket, for exercising deliver directly.
func matcher(checkID bool) *conn {
	return &conn{token: 0xfeed, id: 0x1111, checkID: checkID, waiters: map[waitKey]chan time.Time{}}
}

func (c *conn) wait(addr string, seq uint16, counter uint64) chan time.Time {
	ch := make(chan time.Time, 1)
	c.waiters[waitKey{netip.MustParseAddr(addr), seq, counter}] = ch
	return ch
}

func TestDeliverMatchesOnAddressSequenceAndCounter(t *testing.T) {
	c := matcher(false)
	ch := c.wait("192.0.2.1", 5, 100)
	src := netip.MustParseAddr("192.0.2.1")
	good := reply{id: 0x9999, seq: 5, token: 0xfeed, counter: 100}
	at := time.Now()

	wrong := map[string]struct {
		src netip.Addr
		r   reply
	}{
		"another source address":  {netip.MustParseAddr("192.0.2.2"), good},
		"another sequence":        {src, reply{id: 0x9999, seq: 6, token: 0xfeed, counter: 100}},
		"another counter":         {src, reply{id: 0x9999, seq: 5, token: 0xfeed, counter: 101}},
		"another process's token": {src, reply{id: 0x9999, seq: 5, token: 0xbeef, counter: 100}},
	}
	for name, w := range wrong {
		if c.deliver(w.src, w.r, at) {
			t.Errorf("deliver accepted a reply with %s", name)
		}
	}
	if len(ch) != 0 {
		t.Fatal("a non-matching reply reached the waiter")
	}

	if !c.deliver(src, good, at) {
		t.Fatal("deliver rejected the matching reply")
	}
	if got := <-ch; !got.Equal(at) {
		t.Fatalf("waiter got %v, want %v", got, at)
	}
}

func TestDeliverDropsDuplicatesAndLateReplies(t *testing.T) {
	c := matcher(false)
	c.wait("192.0.2.1", 5, 100)
	src := netip.MustParseAddr("192.0.2.1")
	r := reply{seq: 5, token: 0xfeed, counter: 100}

	if !c.deliver(src, r, time.Now()) {
		t.Fatal("first reply rejected")
	}
	if c.deliver(src, r, time.Now()) {
		t.Fatal("a duplicate reply was accepted")
	}
	// A reply for an attempt nobody is waiting on any more (it timed out
	// and removed itself) is the same case: no waiter.
	if c.deliver(src, reply{seq: 9, token: 0xfeed, counter: 999}, time.Now()) {
		t.Fatal("a late reply was accepted")
	}
}

func TestDeliverChecksIdentifierOnlyWhenAsked(t *testing.T) {
	src := netip.MustParseAddr("192.0.2.1")
	foreignID := reply{id: 0x2222, seq: 1, token: 0xfeed, counter: 1}

	strict := matcher(true) // raw sockets and macOS
	strict.wait("192.0.2.1", 1, 1)
	if strict.deliver(src, foreignID, time.Now()) {
		t.Error("with checkID, a reply carrying another identifier was accepted")
	}

	lax := matcher(false) // Linux datagram sockets: the kernel rewrites the identifier
	lax.wait("192.0.2.1", 1, 1)
	if !lax.deliver(src, foreignID, time.Now()) {
		t.Error("without checkID, a reply was rejected for its identifier")
	}
}

func TestPeerAddr(t *testing.T) {
	cases := []struct {
		in   net.Addr
		want string
	}{
		{&net.UDPAddr{IP: net.ParseIP("192.0.2.1")}, "192.0.2.1"},
		{&net.IPAddr{IP: net.ParseIP("2001:db8::1")}, "2001:db8::1"},
		{&net.IPAddr{IP: net.ParseIP("::ffff:192.0.2.1")}, "192.0.2.1"},
	}
	for _, c := range cases {
		got, ok := peerAddr(c.in)
		if !ok || got.String() != c.want {
			t.Errorf("peerAddr(%v) = %v, %v; want %s", c.in, got, ok, c.want)
		}
	}
	if _, ok := peerAddr(&net.TCPAddr{}); ok {
		t.Error("peerAddr accepted an address type no ICMP socket returns")
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

Run: `go test ./internal/probe/icmp/`
Expected: FAIL to compile with `undefined: conn`, `undefined: waitKey`, `undefined: peerAddr`.

- [ ] **Step 3: Implement**

Create `internal/probe/icmp/conn.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package icmp

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"runtime"
	"sync"
	"time"

	xicmp "golang.org/x/net/icmp"
)

// Mode is how an ICMP socket was opened.
type Mode string

const (
	// ModeDatagram is the unprivileged ICMP socket: always available on
	// macOS, and on Linux when net.ipv4.ping_group_range admits the
	// process's group (the one sysctl governs IPv6 as well).
	ModeDatagram Mode = "datagram"
	// ModeRaw is a raw socket, which on Linux needs CAP_NET_RAW.
	ModeRaw Mode = "raw"
)

// waitKey identifies one outstanding echo request. A reply must match all
// three fields: where it came from, the sequence number, and the attempt
// counter carried in the payload.
type waitKey struct {
	addr    netip.Addr
	seq     uint16
	counter uint64
}

// conn is one ICMP socket for one address family, shared by every round.
// A single goroutine reads it and hands each reply to the attempt waiting
// for it.
type conn struct {
	pc    *xicmp.PacketConn
	v6    bool
	mode  Mode
	token uint64 // identifies this process's packets

	// id is the echo identifier we send. checkID says whether replies must
	// carry it back: true on raw sockets and on macOS, where a socket sees
	// every reply on the host; false on Linux datagram sockets, where the
	// kernel overwrites the identifier and already delivers only our own
	// replies.
	id      int
	checkID bool

	mu      sync.Mutex
	seq     uint16 // last sequence number used; runs on across rounds
	waiters map[waitKey]chan time.Time
}

// open opens the socket for one family, unprivileged if possible, raw if not.
func open(v6 bool, token uint64) (*conn, error) {
	dgram, raw, addr := "udp4", "ip4:icmp", "0.0.0.0"
	if v6 {
		dgram, raw, addr = "udp6", "ip6:ipv6-icmp", "::"
	}

	mode := ModeDatagram
	pc, dgramErr := xicmp.ListenPacket(dgram, addr)
	if dgramErr != nil {
		var rawErr error
		mode = ModeRaw
		pc, rawErr = xicmp.ListenPacket(raw, addr)
		if rawErr != nil {
			return nil, fmt.Errorf("icmp: cannot open a socket (unprivileged: %v; raw: %v); "+
				"on Linux either widen the net.ipv4.ping_group_range sysctl to include this process's group, "+
				"or grant it the CAP_NET_RAW capability", dgramErr, rawErr)
		}
	}

	var idBytes [2]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		pc.Close()
		return nil, fmt.Errorf("icmp: %w", err)
	}
	c := &conn{
		pc:      pc,
		v6:      v6,
		mode:    mode,
		token:   token,
		id:      int(binary.BigEndian.Uint16(idBytes[:])),
		checkID: mode == ModeRaw || runtime.GOOS != "linux",
		waiters: map[waitKey]chan time.Time{},
	}
	go c.readLoop()
	return c, nil
}

// readLoop runs until the socket is closed.
func (c *conn) readLoop() {
	buf := make([]byte, 1500)
	for {
		n, peer, err := c.pc.ReadFrom(buf)
		at := time.Now() // as close to arrival as user space can get
		if err != nil {
			if isClosed(err) {
				return
			}
			continue
		}
		src, ok := peerAddr(peer)
		if !ok {
			continue
		}
		if r, ok := parseReply(c.v6, buf[:n]); ok {
			c.deliver(src, r, at)
		}
	}
}

func isClosed(err error) bool {
	return errors.Is(err, net.ErrClosed)
}

// peerAddr extracts the IP from the address types the two socket kinds use.
func peerAddr(a net.Addr) (netip.Addr, bool) {
	var ip net.IP
	switch a := a.(type) {
	case *net.UDPAddr:
		ip = a.IP
	case *net.IPAddr:
		ip = a.IP
	default:
		return netip.Addr{}, false
	}
	addr, ok := netip.AddrFromSlice(ip)
	return addr.Unmap(), ok
}

// deliver hands a reply to the attempt waiting for it and reports whether
// there was one. A reply for another process, for an attempt that has
// already timed out, or a duplicate of one already delivered matches nothing
// and is dropped.
func (c *conn) deliver(src netip.Addr, r reply, at time.Time) bool {
	if r.token != c.token || (c.checkID && r.id != c.id) {
		return false
	}
	key := waitKey{addr: src, seq: r.seq, counter: r.counter}
	c.mu.Lock()
	ch, ok := c.waiters[key]
	delete(c.waiters, key)
	c.mu.Unlock()
	if ok {
		ch <- at // buffered, never blocks
	}
	return ok
}

// ping sends one echo request and waits for its reply. It reports the round
// trip time, or false if no matching reply arrived within timeout of the
// send, the send failed, or ctx ended.
func (c *conn) ping(ctx context.Context, dst netip.Addr, counter uint64, timeout time.Duration) (time.Duration, bool) {
	ch := make(chan time.Time, 1)
	c.mu.Lock()
	c.seq++
	seq := c.seq
	key := waitKey{addr: dst.WithZone(""), seq: seq, counter: counter}
	c.waiters[key] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.waiters, key)
		c.mu.Unlock()
	}()

	packet, err := buildEcho(c.v6, c.id, seq, c.token, counter)
	if err != nil {
		return 0, false
	}
	var to net.Addr = &net.UDPAddr{IP: dst.AsSlice(), Zone: dst.Zone()}
	if c.mode == ModeRaw {
		to = &net.IPAddr{IP: dst.AsSlice(), Zone: dst.Zone()}
	}

	sent := time.Now() // immediately before the send syscall
	if _, err := c.pc.WriteTo(packet, to); err != nil {
		return 0, false
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case at := <-ch:
		rtt := at.Sub(sent)
		return rtt, rtt <= timeout
	case <-timer.C:
		return 0, false
	case <-ctx.Done():
		return 0, false
	}
}

func (c *conn) close() {
	c.pc.Close()
}
```

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test -race ./internal/probe/icmp/`
Expected: `ok`.

- [ ] **Step 5: Lint and commit**

```bash
gofmt -w . && git add -A && make lint
git commit -m "Open an ICMP socket without root and match replies to attempts

Linux rewrites the echo ID and macOS shows every socket every reply,
so a reply is matched on source address, sequence and payload token."
```

---

### Task 4: ICMP engine and CI

**Files:**
- Create: `internal/probe/icmp/engine.go`
- Test: `internal/probe/icmp/engine_test.go`
- Modify: `.github/workflows/ci.yml`

**Interfaces:**
- Consumes: `open`, `conn.ping`, `conn.close`, `Mode` from Task 3; `probe.Probe`, `probe.ResolvedTarget`, `probe.RoundSettings`, `probe.Result`, `probe.AllLost` from Task 1.
- Produces (package `icmp`):
  - `type Engine struct` (implements `probe.Probe`)
  - `func New() (*Engine, error)`
  - `func (e *Engine) Round(ctx context.Context, t probe.ResolvedTarget, s probe.RoundSettings) probe.Result`
  - `func (e *Engine) Mode(v6 bool) Mode` (empty string when that family's socket is not open)
  - `func (e *Engine) Close()`

These tests ping the loopback address, so they need permission to open an ICMP socket. Where that is impossible they skip. Setting `WISPING_REQUIRE_ICMP=1` turns a missing IPv4 socket into a failure; CI sets it so the suite cannot pass by skipping.

- [ ] **Step 1: Write the failing test**

Create `internal/probe/icmp/engine_test.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package icmp

import (
	"context"
	"net/netip"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/neverprepared/wisping/internal/probe"
)

func target(addr string) probe.ResolvedTarget {
	return probe.ResolvedTarget{Addr: netip.MustParseAddr(addr)}
}

// engine returns an Engine whose socket for the family is open, or skips the
// test when this machine cannot open one (no permission, or no IPv6). With
// WISPING_REQUIRE_ICMP set, as in CI, a missing IPv4 socket fails the test
// instead, so the suite cannot pass by skipping everything.
func engine(t *testing.T, v6 bool) *Engine {
	t.Helper()
	e, err := New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	if _, err := e.conn(v6); err != nil {
		if !v6 && os.Getenv("WISPING_REQUIRE_ICMP") != "" {
			t.Fatalf("WISPING_REQUIRE_ICMP is set but no ICMP socket can be opened: %v", err)
		}
		t.Skipf("cannot open an ICMP socket here: %v", err)
	}
	return e
}

func checkAllAnswered(t *testing.T, res probe.Result, pings int) {
	t.Helper()
	if res.Sent != pings || res.Lost != 0 || len(res.Timings) != pings {
		t.Fatalf("result = %+v; want %d sent, none lost", res, pings)
	}
	for _, d := range res.Timings {
		if d <= 0 || d > time.Second {
			t.Errorf("implausible loopback round trip: %v", d)
		}
	}
}

func TestRoundLoopbackIPv4(t *testing.T) {
	e := engine(t, false)
	res := e.Round(context.Background(), target("127.0.0.1"),
		probe.RoundSettings{Pings: 5, Spacing: 20 * time.Millisecond, Timeout: time.Second})
	checkAllAnswered(t, res, 5)
	if m := e.Mode(false); m != ModeDatagram && m != ModeRaw {
		t.Errorf("Mode = %q", m)
	}
}

func TestRoundLoopbackIPv6(t *testing.T) {
	e := engine(t, true)
	res := e.Round(context.Background(), target("::1"),
		probe.RoundSettings{Pings: 5, Spacing: 20 * time.Millisecond, Timeout: time.Second})
	checkAllAnswered(t, res, 5)
}

func TestRoundIsOpenLoop(t *testing.T) {
	e := engine(t, false)
	start := time.Now()
	res := e.Round(context.Background(), target("127.0.0.1"),
		probe.RoundSettings{Pings: 4, Spacing: 100 * time.Millisecond, Timeout: time.Second})
	elapsed := time.Since(start)
	checkAllAnswered(t, res, 4)
	// Three gaps of 100ms; answered attempts do not wait out their timeout.
	if elapsed < 300*time.Millisecond || elapsed > 700*time.Millisecond {
		t.Fatalf("round took %v, want a little over 300ms", elapsed)
	}
}

func TestRoundCountsSilenceAsLoss(t *testing.T) {
	e := engine(t, false)
	start := time.Now()
	// 192.0.2.0/24 is reserved for documentation and answers nothing.
	res := e.Round(context.Background(), target("192.0.2.1"),
		probe.RoundSettings{Pings: 3, Spacing: 50 * time.Millisecond, Timeout: 300 * time.Millisecond})
	elapsed := time.Since(start)
	if res.Sent != 3 || res.Lost != 3 || len(res.Timings) != 0 {
		t.Fatalf("result = %+v; want 3 sent, 3 lost", res)
	}
	// Worst case is 2 gaps plus one timeout: 400ms.
	if elapsed > time.Second {
		t.Fatalf("round took %v; attempts must time out independently", elapsed)
	}
}

func TestRoundStopsWhenContextEnds(t *testing.T) {
	e := engine(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	res := e.Round(ctx, target("192.0.2.1"),
		probe.RoundSettings{Pings: 10, Spacing: 100 * time.Millisecond, Timeout: 5 * time.Second})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("round took %v after its context ended at 150ms", elapsed)
	}
	if res.Sent != 10 || res.Lost != 10 {
		t.Fatalf("result = %+v; want every attempt lost", res)
	}
}

// Two engines model two processes pinging the same host at once. On macOS
// and on raw sockets each socket sees the other's replies, so this fails if
// replies are matched on anything a neighbour could share.
func TestConcurrentEnginesDoNotStealReplies(t *testing.T) {
	a, b := engine(t, false), engine(t, false)
	s := probe.RoundSettings{Pings: 20, Spacing: 5 * time.Millisecond, Timeout: time.Second}
	var wg sync.WaitGroup
	results := make([]probe.Result, 2)
	for i, e := range []*Engine{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = e.Round(context.Background(), target("127.0.0.1"), s)
		}()
	}
	wg.Wait()
	checkAllAnswered(t, results[0], 20)
	checkAllAnswered(t, results[1], 20)
}

func TestSequenceNumbersRunOnAcrossRounds(t *testing.T) {
	e := engine(t, false)
	s := probe.RoundSettings{Pings: 3, Spacing: time.Millisecond, Timeout: time.Second}
	e.Round(context.Background(), target("127.0.0.1"), s)
	e.Round(context.Background(), target("127.0.0.1"), s)
	c, _ := e.conn(false)
	c.mu.Lock()
	seq, waiting := c.seq, len(c.waiters)
	c.mu.Unlock()
	if seq != 6 {
		t.Errorf("sequence counter = %d after two rounds of 3, want 6", seq)
	}
	if waiting != 0 {
		t.Errorf("%d waiters left registered after their rounds finished", waiting)
	}
}

func TestRoundAfterCloseReopens(t *testing.T) {
	e := engine(t, false)
	e.Close()
	if m := e.Mode(false); m != "" {
		t.Fatalf("Mode after Close = %q, want empty", m)
	}
	res := e.Round(context.Background(), target("127.0.0.1"),
		probe.RoundSettings{Pings: 2, Spacing: time.Millisecond, Timeout: time.Second})
	checkAllAnswered(t, res, 2)
}
```

- [ ] **Step 2: Run it to verify it fails**

Run: `go test ./internal/probe/icmp/`
Expected: FAIL to compile with `undefined: Engine`, `undefined: New`.

- [ ] **Step 3: Implement**

Create `internal/probe/icmp/engine.go`:

```go
// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package icmp

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/neverprepared/wisping/internal/probe"
)

// Engine is the ICMP probe. One Engine serves every ICMP target: it owns one
// socket per address family, opened the first time a target of that family
// is probed. It is safe for concurrent use.
type Engine struct {
	token   uint64        // random per process; marks our packets
	counter atomic.Uint64 // one per attempt, never reused

	mu     sync.Mutex
	conns  [2]*conn // index 0 is IPv4, 1 is IPv6
	warned [2]bool  // an open failure has been logged for this family
}

var _ probe.Probe = (*Engine)(nil)

// New returns an Engine. No socket is opened until the first round.
func New() (*Engine, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	return &Engine{token: binary.BigEndian.Uint64(b[:])}, nil
}

func family(v6 bool) int {
	if v6 {
		return 1
	}
	return 0
}

// conn returns the socket for a family, opening it on first use. A failure
// is logged once and retried on the next round, so granting the permission
// later takes effect without a restart.
func (e *Engine) conn(v6 bool) (*conn, error) {
	i := family(v6)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.conns[i] != nil {
		return e.conns[i], nil
	}
	c, err := open(v6, e.token)
	if err != nil {
		if !e.warned[i] {
			e.warned[i] = true
			slog.Error("ICMP probing is unavailable", "ipv6", v6, "err", err)
		}
		return nil, err
	}
	if e.warned[i] {
		slog.Info("ICMP probing is available again", "ipv6", v6)
	}
	e.warned[i] = false
	e.conns[i] = c
	slog.Info("opened ICMP socket", "ipv6", v6, "mode", string(c.mode))
	return c, nil
}

// Mode reports how the socket for a family was opened, or "" if it has not
// been opened (no target of that family probed yet, or opening failed).
func (e *Engine) Mode(v6 bool) Mode {
	e.mu.Lock()
	defer e.mu.Unlock()
	if c := e.conns[family(v6)]; c != nil {
		return c.mode
	}
	return ""
}

// Close closes the sockets. Rounds in flight finish with their remaining
// attempts lost.
func (e *Engine) Close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i, c := range e.conns {
		if c != nil {
			c.close()
			e.conns[i] = nil
		}
	}
}

// Round implements probe.Probe.
func (e *Engine) Round(ctx context.Context, t probe.ResolvedTarget, s probe.RoundSettings) probe.Result {
	c, err := e.conn(t.Addr.Is6())
	if err != nil {
		return probe.AllLost(s.Pings)
	}

	type outcome struct {
		rtt time.Duration
		ok  bool
	}
	outcomes := make([]outcome, s.Pings)
	start := time.Now()
	var wg sync.WaitGroup
	for k := 0; k < s.Pings; k++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !sleepUntil(ctx, start.Add(time.Duration(k)*s.Spacing)) {
				return
			}
			rtt, ok := c.ping(ctx, t.Addr, e.counter.Add(1), s.Timeout)
			outcomes[k] = outcome{rtt, ok}
		}()
	}
	wg.Wait()

	res := probe.Result{Sent: s.Pings}
	for _, o := range outcomes {
		if o.ok {
			res.Timings = append(res.Timings, o.rtt)
		} else {
			res.Lost++
		}
	}
	return res
}

// sleepUntil waits for the given moment and reports whether it arrived
// before ctx ended.
func sleepUntil(ctx context.Context, at time.Time) bool {
	d := time.Until(at)
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}
```

- [ ] **Step 4: Run the tests to verify they pass, and that none were skipped**

```bash
WISPING_REQUIRE_ICMP=1 go test -race -count=3 -v ./internal/probe/icmp/ 2>&1 | grep -E "^(--- SKIP|--- FAIL|ok|FAIL)"
```

Expected on macOS, and on Linux where ping sockets are permitted: a single `ok` line and no `SKIP` or `FAIL` lines. If `TestRoundLoopbackIPv6` is skipped, the machine has no usable IPv6 loopback; note it in your report and continue.

If every IPv4 test fails with "no ICMP socket can be opened" on Linux, the machine has ping sockets closed. Do not change the code. Either run `sudo sysctl -w net.ipv4.ping_group_range="0 2147483647"` and re-run, or report BLOCKED with the output of `cat /proc/sys/net/ipv4/ping_group_range`.

- [ ] **Step 5: Let CI open ICMP sockets**

In `.github/workflows/ci.yml`, replace the line `      - run: make test` with:

```yaml
      - name: Permit unprivileged ICMP sockets
        run: sudo sysctl -w net.ipv4.ping_group_range="0 2147483647"
      - run: make test
        env:
          WISPING_REQUIRE_ICMP: "1"
```

- [ ] **Step 6: Final verification and commit**

```bash
gofmt -w . && git add -A
make lint && make test && make build && make licenses
git commit -m "Add the ICMP probe engine with open-loop rounds

One socket per address family serves every target, attempts are sent
on a fixed clock so a slow reply cannot delay the next one, and CI
fails if it cannot open a socket instead of skipping the tests."
```

Expected: every make target exits 0.

---

## Done when

- `make lint`, `make test`, `make build` and `make licenses` pass on `feat/icmp-probe`.
- `WISPING_REQUIRE_ICMP=1 go test -race ./internal/probe/...` passes with no IPv4 test skipped.
- CI passes on a GitHub-hosted runner, which is the first run of the ICMP tests on a real Linux host outside a container.

## Deferred to later plans

| Item | Plan |
|---|---|
| Calling `Resolve` then `Round` once per interval; turning a `Result` into a stored round | 2b |
| Reporting `Engine.Mode` on the health endpoint | 3 |
| The timing-accuracy comparison against the system `ping` under load (spec section 4), which needs the scheduler and the store writer running | 2b |
| Granting `CAP_NET_RAW` as an ambient capability in the systemd unit | 2b |
| TCP, DNS and HTTP probes | 5 |
