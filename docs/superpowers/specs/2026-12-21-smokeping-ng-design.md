# smokeping-ng v1 design

Status: draft for review, 2026-12-21. No code exists yet.

## 1. Purpose

smokeping-ng is a new latency and packet-loss monitor inspired by
[SmokePing](https://github.com/oetiker/SmokePing) by Tobias Oetiker. It keeps
SmokePing's central ideas: repeated probes per round, a graph of the latency
distribution ("smoke") rather than a single line, and loss shown by colour.
It replaces the implementation: Perl, RRDtool and CGI-rendered images give way
to one Go binary, an embedded database and a browser UI that draws from data.

### Decisions already made

| Decision | Choice | Reason |
|---|---|---|
| Relationship to upstream | Clean reimplementation, not a drop-in replacement | Free of RRD's fixed consolidation and the Perl config grammar |
| Language | Go | Stable toolchain, native ICMP and HTTP, single static binary. Zig rejected: pre-1.0 churn and no benefit for an I/O-bound prober |
| Licence | GPL-2.0-or-later, matching upstream | Chosen to honour the original, not legally required for a clean implementation |
| Deployment, v1 | Single node | Smaller first milestone |
| Deployment, v2 | Remote agents reporting to a central server | Must need no restructuring of v1 |
| Storage | Embedded SQLite | One data file, no service to operate |
| UI | Svelte + TypeScript, built with Vite, embedded in the binary | Small output, stays out of the chart code's way |
| Charts | D3, drawing to canvas with an SVG layer for axes | The smoke graph is bespoke; D3 is the right level |
| Visualisations | Pluggable renderers; smoke is the default | User can switch per target; more renderers later |

### Out of scope for v1

Alerting and notifications; remote agents; built-in authentication; editing
targets from the UI; external probe plugins; probes beyond the four listed;
import of SmokePing configs or RRD files; a Prometheus metrics endpoint;
three.js renderers.

## 2. Architecture

One process. Six parts with narrow boundaries.

```
 config file ──► Config ──► Scheduler ──► Probes (icmp, tcp, dns, http)
                                │               │
                                │        round results
                                ▼               ▼
                              Sink interface  ◄─┘      (the v2 agent seam)
                                │
                                ▼
                    Store (SQLite) ◄── Rollup job
                                │
                                ▼
                    HTTP API (JSON) ──► embedded Svelte/D3 UI
```

| Part | Responsibility | Depends on |
|---|---|---|
| Config | Parse and validate the config file, watch it, publish immutable snapshots | nothing |
| Scheduler | Fire one round per target per interval; apply new snapshots without restart | Config, Probes, Sink |
| Probes | Run one round against one target and return its result | network only |
| Sink | Accept a finished round tagged with its source | Store (in v1) |
| Store | Persist rounds, answer range queries, roll up, enforce retention | SQLite |
| API + UI | Read-only JSON over Store and Config; serve the embedded UI | Store, Config |

Rules that hold across the system:

1. **The Sink is the only path into storage.** In v2 an agent is Scheduler +
   Probes with a Sink that sends over the network; the server adds a receiver
   that feeds the same Store.
2. **A failed probe is data.** Timeouts and unreachable targets are recorded as
   loss. Only our own faults (invalid config, storage failure) are errors;
   they go to the log and the health endpoint.
3. **A bad config reload never stops measurement.** The process keeps the last
   valid snapshot and reports the validation error.
4. **The server never renders charts.** The API returns data only.

### Command line

```
smokeping-ng serve --config <file> --data <dir> [--listen 127.0.0.1:8080]
smokeping-ng check-config --config <file>
```

## 3. Data model and storage

### Round

A round is one probe run against one target: `sent` attempts, each producing a
timing or a loss.

| Field | Type | Meaning |
|---|---|---|
| target | text | Stable ID: the target's path in the config tree, e.g. `europe/dns` |
| source | text | Where it was measured from. Always `local` in v1 |
| time | integer | Round start, Unix seconds, UTC |
| sent | integer | Attempts made |
| lost | integer | Attempts with no valid result |
| min, max | integer | Smallest and largest timing, microseconds; null if all lost |
| timings | blob | Successful timings, sorted ascending, packed unsigned 32-bit microseconds |

### Tiers

| Tier | Bucket | Default retention |
|---|---|---|
| raw | every round | 30 days |
| medium | 10 minutes | 1 year |
| long | 2 hours | 5 years |

Buckets are aligned to the Unix epoch. A rollup row has the same shape as a
raw row. To build one, the rollup job pools every timing from the raw rounds in
the bucket and stores:

- `sent` and `lost` summed across the bucket;
- `min` and `max` as the true extremes of the pool;
- `timings` as N evenly spaced quantiles of the pool, where N is the target's
  configured `pings` at rollup time.

Both rollup tiers are computed from raw rows, never from another rollup, so
quantiles are exact. This is possible because raw retention (30 days) exceeds
the longest bucket (2 hours). Config validation rejects a raw retention shorter
than the longest bucket.

The rollup job runs periodically over buckets that have closed, and writes with
upsert so a re-run is harmless. Retention deletes rows older than each tier's
limit. Rows carry their own quantile count, so a change to `pings` does not
invalidate older rows; renderers must accept rows of differing length.

### Queries

`Query(targets, source, from, to, maxPoints)` returns rows from the finest tier
whose row count in the range does not exceed `maxPoints`, and names the tier
used. Periods with no rows are gaps; nothing is interpolated.

### Mechanics

- Pure-Go SQLite driver so the binary cross-compiles without a C toolchain.
- Write-ahead log mode; one writer goroutine batching inserts; concurrent readers.
- Schema migrations are embedded in the binary and applied at startup.
- Renaming a target in the config starts a new series. A removed target's rows
  remain until retention expires.

### Defaults and sizing

Default round: 20 pings every 60 seconds (upstream: 20 every 300). Estimated
from row sizes, not measured: 5–6 MB per target for the raw tier and about
7 MB per target per year for the medium tier, so roughly 1.2 GB for 100 targets
at steady state. An early implementation task measures this and corrects the
figure.

### Not stored in v1

Probe-specific detail (HTTP status, DNS response code). A non-success is a loss.

## 4. Probes

### Contract

```go
type Probe interface {
    Round(ctx context.Context, t Target, s RoundSettings) Result
}
type Result struct {
    Sent, Lost int
    Timings    []time.Duration // successful attempts only
}
```

Name resolution happens once per round, before any timed section. If it fails,
the round is recorded with every attempt lost.

| Probe | Timed interval | Loss |
|---|---|---|
| icmp | Echo request sent to echo reply received; IPv4 and IPv6 | No reply within timeout |
| tcp | Connect started to connection established, then closed | Refused, unreachable, timeout |
| dns | UDP query sent to response received, against a configured resolver | Timeout, or response code other than expected (default NOERROR) |
| http | Request start to response headers received; GET on a fresh connection per attempt; TLS verified by default | Timeout, connection or TLS failure, status outside 2xx/3xx. Redirects are not followed |

ICMP specifics:

- Uses the unprivileged datagram ICMP socket where available (macOS; Linux when
  `net.ipv4.ping_group_range` permits). Falls back to a raw socket, which needs
  `CAP_NET_RAW` on Linux. The process is never required to run as root.
- v1 timestamps in user space with Go's monotonic clock. Kernel receive
  timestamps are added only if comparison against the system `ping` during
  testing shows a meaningful error.

### Round timing

Attempts are spaced 1 second apart with a 3 second timeout each (both
configurable). Validation rejects a target whose worst-case round,
`(pings - 1) × spacing + timeout`, does not fit inside its interval.

## 5. Scheduling

- Each target runs at a fixed offset within its interval, derived from a hash
  of its ID. Load is spread evenly and offsets are stable across restarts.
- A global cap limits concurrently running rounds.
- If a target's round is still running when its next one is due, the next is
  skipped and counted. Rounds never queue.
- On a new config snapshot, unchanged targets keep running undisturbed; removed
  targets stop after their current round; new and changed targets start at
  their next offset.

## 6. Configuration

One YAML file, parsed strictly: an unknown key is an error.

```yaml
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
```

- A node with a `probe` key is a target. A node without one is a group.
- Settings (`interval`, `pings`, `spacing`, `timeout`, `renderer`) inherit from
  `defaults` down through groups to targets; the nearest value wins.
- Reserved setting names cannot be used as child node names.
- The slash-joined path is the target's stable ID.
- The file is re-read when it changes and on `SIGHUP`.

## 7. HTTP API

Read-only JSON under `/api/v1`. Default bind `127.0.0.1:8080`. No
authentication in v1; exposure beyond localhost is expected to go through a
reverse proxy.

| Endpoint | Returns |
|---|---|
| `GET /api/v1/tree` | The target tree: IDs, titles, probe types, effective settings, default renderer |
| `GET /api/v1/series?target=<id>&target=<id>&from=<unix>&to=<unix>&points=<n>` | Per target: the tier used and rows of `[time, sent, lost, min, max, [timings…]]` |
| `GET /api/v1/health` | Config status and last reload error, skipped-round counts, database size, version |

Errors use standard status codes with a JSON body `{"error": "..."}`.

## 8. UI

### Layout

- Left: target tree with a search box.
- Group selected: a small smoke graph for each child target.
- Target selected: one large graph and summary figures for the visible range
  (median, loss percentage, minimum, maximum).

### Interaction

- Range presets: 3 hours, 30 hours, 10 days, 1 year. Drag to zoom; pan.
- The URL holds target, range and renderer, so any view can be linked.
- New data is fetched by polling once per target interval. No websockets.
- Light and dark themes follow the system setting.

### Renderer seam

```ts
interface Renderer {
  id: string;
  label: string;
  mount(el: HTMLElement, ctx: RenderContext): {
    update(data: SeriesData): void;
    destroy(): void;
  };
}
```

`RenderContext` carries the theme, the time and value scales' configuration,
and callbacks for zoom and hover. Renderers are held in a registry keyed by
`id`. The effective default comes from the inherited `renderer` config key
(`smoke` if unset). A user's per-target override is kept in the browser's
local storage, because v1 has no accounts.

### Renderers shipped in v1

**smoke** (default). Time on the horizontal axis, latency on the vertical. For
each time column, translucent bands are drawn between matching quantile pairs
(lowest with highest, second-lowest with second-highest, and so on), so the
picture is darkest near the median and fades outward. The median is drawn on
top, coloured by loss from green (none) to red (heavy). The vertical scale
excludes extreme outliers by default; a toggle switches to a logarithmic scale.

**percentiles**. Three lines: median, 90th percentile and maximum, with loss as
a separate strip beneath. It exists to prove the seam with a second
implementation.

## 9. Licence and credit

- `LICENSE` contains the GPL version 2 text. Every source file carries
  `SPDX-License-Identifier: GPL-2.0-or-later`.
- `CREDITS.md` names Tobias Oetiker as the author of SmokePing and lists the
  upstream contributors (Niko Tyni, Simon Leinen, David Schweikert, Jack
  Cummings), with a link to the original project.
- The README opens with an "Origins" section stating what was borrowed (the
  concept, the smoke graph, loss colouring) and that this is an independent
  project, not affiliated with or endorsed by upstream.
- The UI's About page repeats the credit and link.
- No upstream code is copied. Should that change, the copied file keeps its
  original copyright notice.
- Dependencies are limited to licences compatible with GPL version 2 (MIT, ISC,
  BSD), enforced by a CI check, so the binary stays distributable under the
  same terms as upstream. An Apache-2.0 dependency requires an explicit
  decision by the project owner.

## 10. Repository layout

```
cmd/smokeping-ng/     entry point
internal/config/      parse, validate, watch
internal/scheduler/
internal/probe/       icmp, tcp, dns, http
internal/sink/
internal/store/       SQLite, rollups, retention, migrations
internal/api/         JSON handlers; serves the embedded UI
web/                  Svelte + TypeScript + D3 source
docs/
```

## 11. Testing

- **Config:** table tests for inheritance, strictness and validation failures.
- **Probes:** each against local listeners (TCP, UDP DNS, HTTP, loopback ICMP),
  including timeout and refusal cases.
- **Scheduler:** fake clock and fake probes; checks offsets, the concurrency
  cap, skip-on-overrun and snapshot changes.
- **Store:** temporary database; checks writes, tier selection, rollup
  quantiles against a reference computation, idempotent re-rollup, retention.
- **API:** handlers against a seeded Store.
- **Integration:** start the real binary against local listeners and confirm
  rows arrive and are served.
- **UI:** unit tests for the data-to-drawing transforms with fixed inputs; one
  browser test that loads a seeded instance and confirms both renderers draw.
- Go tests run with the race detector. CI runs lint, type checks, all tests,
  the licence check and a full build on every push.

## 12. Build order

1. Skeleton, config loading, Store with the raw tier
2. ICMP probe and Scheduler
3. API
4. UI shell and smoke renderer (first usable version)
5. TCP, DNS and HTTP probes
6. Rollup tiers and retention
7. Percentiles renderer and the switcher
8. Packaging for Linux and macOS on amd64 and arm64; documentation

## 13. Open assumptions

- The repository will be public on GitHub (affects CI runner choice).
- The project name stays `smokeping-ng`. A courtesy note to Tobias Oetiker
  before publishing is recommended but is the owner's decision.
- "Switch visualisation per probe" is read as: a default per target via config
  inheritance, plus a per-target user override.
