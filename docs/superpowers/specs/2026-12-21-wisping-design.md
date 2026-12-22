# Wisping v1 design

Status: revision 2, 2026-12-21, after four design reviews
(`docs/superpowers/reviews/2026-12-21-*.md`). No code exists yet.

The project is named **Wisping** (a wisp of smoke, plus ping). It was drafted
under the working title "smokeping-ng", which earlier documents and the
reviews use; that name was dropped because other projects already use it.

## 1. Purpose

A new latency and packet-loss monitor inspired by
[SmokePing](https://github.com/oetiker/SmokePing) by Tobias Oetiker and Niko
Tyni. It keeps SmokePing's central ideas: repeated probes per round, a graph of
the latency distribution ("smoke") rather than a single line, and loss shown by
colour. It replaces the implementation: Perl, RRDtool and CGI-rendered images
give way to one Go binary, an embedded database and a browser UI that draws
from data.

### Decisions made

| Decision | Choice | Reason |
|---|---|---|
| Relationship to upstream | Clean reimplementation, not a drop-in replacement | Free of RRD's fixed consolidation and the Perl config grammar |
| Language | Go | Stable toolchain, single static binary, ICMP via `golang.org/x/net/icmp`. Zig rejected: pre-1.0 churn, no benefit for an I/O-bound prober |
| Licence | GPL-2.0-or-later, matching upstream | Chosen to honour the original |
| Deployment, v1 | Single node | Smaller first milestone |
| Deployment, v2 | Remote agents reporting to a central server | Must need no restructuring of v1 |
| Storage | Embedded SQLite | One data file, no service to operate |
| UI | Svelte + TypeScript, built with Vite, embedded in the binary | Small output, stays out of the chart code's way |
| Charts | D3 submodules, drawing to canvas with an SVG layer for axes | The smoke graph is bespoke; D3 is the right level |
| Visualisations | Pluggable renderers; smoke is the default; a second renderer ships in v1 | Owner's decision: the seam must be proven by a second implementation |

### Out of scope for v1

Alerting and notifications; remote agents; built-in authentication; editing
targets from the UI; external probe plugins; probes beyond the four listed;
import of SmokePing configs or RRD files; a Prometheus metrics endpoint;
three.js renderers; per-phase HTTP timings; probe intervals longer than
10 minutes.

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
                    Store (SQLite) ◄── Rollup and retention jobs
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
   loss. Only our own faults (invalid config, storage failure) are errors.
3. **A bad config reload never stops measurement.** The process keeps the last
   valid snapshot and reports the validation error.
4. **A storage fault never stops probing.** See section 3, "Failure behaviour".
5. **The server never renders charts.** The API returns data only.

### Command line

```
wisping serve --config <file> --data <dir> [--listen 127.0.0.1:8080] [--log-level info]
wisping check-config --config <file>
wisping backup --data <dir> --out <file>
wisping licenses
wisping version
```

## 3. Data model and storage

### Round

A round is one probe run against one target: `sent` attempts, each producing a
timing or a loss. Its `time` is the scheduled slot (section 5), in Unix seconds
UTC, never the moment the round happened to start.

### Schema

```sql
-- first migration also sets: PRAGMA auto_vacuum = INCREMENTAL

CREATE TABLE series (
  id     INTEGER PRIMARY KEY,
  target TEXT NOT NULL,          -- config path, e.g. europe/dns
  source TEXT NOT NULL,          -- 'local' in v1
  UNIQUE (target, source)
);

CREATE TABLE raw (
  series  INTEGER NOT NULL,
  time    INTEGER NOT NULL,      -- slot, unix seconds
  sent    INTEGER NOT NULL,
  lost    INTEGER NOT NULL,
  timings BLOB NOT NULL,         -- successes, sorted ascending,
                                 -- little-endian uint32 microseconds
  PRIMARY KEY (series, time)
) WITHOUT ROWID;

CREATE TABLE rollup (
  series INTEGER NOT NULL,
  tier   INTEGER NOT NULL,       -- 1 = medium, 2 = long
  time   INTEGER NOT NULL,       -- bucket start, epoch-aligned
  sent   INTEGER NOT NULL,
  lost   INTEGER NOT NULL,
  min    INTEGER,                -- microseconds; NULL if all lost
  max    INTEGER,
  hist   BLOB NOT NULL,          -- see "Histogram encoding"
  PRIMARY KEY (series, tier, time)
) WITHOUT ROWID;

CREATE TABLE rollup_state (      -- per series and tier
  series INTEGER NOT NULL,
  tier   INTEGER NOT NULL,
  watermark INTEGER NOT NULL,    -- buckets starting before this are rolled up
  PRIMARY KEY (series, tier)
) WITHOUT ROWID;

CREATE TABLE rollup_dirty (      -- buckets needing recomputation
  series INTEGER NOT NULL,
  tier   INTEGER NOT NULL,
  time   INTEGER NOT NULL,
  PRIMARY KEY (series, tier, time)
) WITHOUT ROWID;
```

Raw rows do not store min and max: they are the first and last timing.
Raw inserts use `ON CONFLICT DO NOTHING`, so a duplicate slot (clock step, v2
retry) is harmless. Rollup writes use `ON CONFLICT DO UPDATE`.

### Tiers

| Tier | Bucket | Default retention |
|---|---|---|
| raw | every round | 30 days |
| medium | 10 minutes | 1 year |
| long | 2 hours | 5 years |

The medium tier holds the most rows and is the largest on disk.

Rollup rows are keyed by series, so different sources are never pooled.
Each rollup row pools every successful timing from the raw rounds in its
bucket and stores summed `sent` and `lost`, the true `min` and `max`, and a
histogram of the pool. Lost attempts contribute to `lost` only. A bucket with
total loss stores an empty histogram and null `min`/`max`; this is valid.

Both rollup tiers are computed from raw rows, never from another rollup.
Config validation rejects a retention shorter than one day for any tier.

### Histogram encoding

Rollups store a histogram rather than quantiles because the server must merge
rows into display columns at read time (see "Queries"), and histograms merge
exactly while quantiles do not.

- Bucket `i` covers `[1.02^i, 1.02^(i+1))` microseconds, so any value read
  back is within 2% of the truth. The full uint32 range needs about 1,120
  buckets.
- The blob is a sequence of pairs, each an unsigned varint: the bucket index
  delta from the previous pair, then the count. Only non-empty buckets appear.
- Merging two histograms adds counts per bucket.
- A quantile is read by walking cumulative counts and taking the geometric
  midpoint of the bucket reached, clamped to the row's `min` and `max`.

### Rollup and retention jobs

- A bucket is due when `bucket_end + grace` has passed, with `grace` = 2
  minutes (longer than the worst-case round plus the writer's batch delay).
  The rollup job computes due buckets in order and advances the watermark.
- A raw insert whose slot falls in a bucket before the watermark records that
  bucket in `rollup_dirty`. The rollup job recomputes dirty buckets. This is
  what makes late-arriving rounds from v2 agents safe.
- A round older than the raw retention horizon is rejected and counted.
- **Retention never outruns rollup.** Raw rows are deleted only when older
  than the raw horizon *and* older than every tier's watermark for that
  series. Rollup rows are deleted by age. Deletes run in bounded chunks,
  followed by `PRAGMA incremental_vacuum`.

### Queries

`Query(targets, sources, from, to, points)` returns at most `points` display
columns per series. `points` is per target and capped at 2,000.

1. `step = ceil((to - from) / points)` seconds.
2. Source tier: the coarsest tier whose row width is at most `step` (raw if
   none), provided its retention covers `from`. If it does not, use the finest
   tier whose retention covers `from`. One tier per request; no stitching.
3. `step` is rounded up to a whole multiple of the source row width (the
   target's interval for raw, the bucket for a rollup tier), so every column
   pools whole rows.
4. Columns are aligned to multiples of `step` since the epoch. Each column
   pools its rows: sums of `sent` and `lost`, true `min` and `max`, and
   quantiles of the pooled timings. From raw rows the quantiles are exact;
   from rollup rows they are within the 2% histogram error.
5. Columns newer than the tier's watermark are computed from raw rows, so the
   right edge of a long-range view is never missing.
6. A column with no rows is omitted (a gap). A column whose rows are all lost
   is returned with `lost == sent`, empty quantiles and null `min`/`max`.

Each returned column carries **21 quantiles** at positions `i/20` for
`i = 0…20`, linearly interpolated (Hyndman–Fan type 7), whatever the source
tier and whatever the target's `pings`. Position 0 is the minimum, 10 the
median, 20 the maximum. Renderers therefore handle exactly one row shape.

With the defaults and an 800-point request this gives: 3 hours → raw, 180
columns; 30 hours → raw pooled to 180 s, 600 columns; 10 days → medium pooled
to 20 minutes, 720 columns; 1 year → long pooled to 12 hours, 730 columns.

### Mechanics

- `modernc.org/sqlite` (pure Go, BSD-3-Clause) so the binary cross-compiles
  without a C toolchain. Its pinned `modernc.org/libc` version is never
  upgraded independently.
- Write-ahead log mode with `synchronous = NORMAL` and a `journal_size_limit`.
  One writer goroutine batches inserts and flushes every 5 seconds, every 100
  rows, and at shutdown; it also runs checkpoints. An application crash can
  lose at most the unflushed batch.
- Read transactions are short: one per API request.
- The data directory is locked so two processes cannot share a database.

### Failure behaviour

- **Disk full or write error.** The writer keeps a bounded in-memory queue,
  drops the oldest rounds when it overflows, counts the drops, reports the
  state in health, and retries. Probing continues. Memory does not grow
  without bound and the process does not exit.
- **Migrations.** Embedded, applied at startup, each in a transaction, with
  progress logged. If the database schema is newer than the binary, the
  process refuses to start with a clear message.
- **Backup.** `wisping backup` uses SQLite's online backup so a copy can
  be taken while the service runs. Copying the file directly is unsafe and the
  documentation says so.

### Target identity

The config path is the series key. Renaming or moving a target starts a new
series; the old rows are unreachable from the UI and age out with retention.
This is documented behaviour.

### Sizing

Measured on 2026-12-21 with `TestSizing`: 5 synthetic targets, 20 pings every
60 seconds, default retention. Latencies are log-normal around 20 ms, with 1%
of samples ten times slower. A histogram blob costs about 2 bytes per occupied
bucket, so its size follows the spread of latencies pooled into the bucket,
not the number of samples.

| Jitter (log-normal sigma) | Raw | Medium | Long | Total per target | 100 targets | Medium blob | Long blob |
|---|---|---|---|---|---|---|---|
| 0.25 (noisy link) | 4.63 MB | 7.83 MB | 5.21 MB | 17.67 MB | 1.77 GB | 112 B | 195 B |
| 0.05 (stable link) | 4.63 MB | 3.17 MB | 2.09 MB | 9.90 MB | 0.99 GB | 33 B | 64 B |

Real links fall between and beyond these: a stable link stays near the second
row, while two hours of drifting or heavy-tailed latency can exceed the first.
The noisy-link case exceeds the 160-byte threshold in the long tier, so the
histogram encoding is to be revisited before the rollup job is built.

## 4. Probes

### Contract

```go
type Probe interface {
    Round(ctx context.Context, t ResolvedTarget, s RoundSettings) Result
}
type Result struct {
    Sent, Lost int
    Timings    []time.Duration // successful attempts only
    Unmeasured bool            // the round did not measure the network; do not store it
}
```

A probe never returns an error. An attempt that fails is a lost attempt. A round that could not measure the network at all, because the probe has no socket or the round was cut short, is returned with `Unmeasured` set; the scheduler discards it, leaving a gap, and counts it on the health endpoint.

### Pacing

All probes are **open loop**. Attempt `k` is sent at
`roundStart + k × spacing` on the monotonic clock regardless of outstanding
attempts; attempts may overlap; each has its own deadline `sendTime + timeout`.
A reply after its deadline is dropped and the attempt is lost. The round
returns as soon as every attempt is settled.

Defaults: `spacing` 1 s, `timeout` 3 s. Validation rejects a target whose
worst case, `resolveTimeout + (pings − 1) × spacing + timeout`, exceeds its
interval.

### Name resolution

- Once per round, before any timed section, with a 2 second limit.
- `family: auto | ipv4 | ipv6`. `auto` uses IPv4 if the name has an A record,
  otherwise IPv6. The choice is deterministic so a series never flips between
  address families.
- Of several addresses, the lowest in a stable sort is used.
- If resolution fails or times out, the round is recorded with every attempt
  lost. A local resolver outage therefore looks like total loss on every
  named target; this is intended and documented.
- For the `dns` probe, "the name" is the resolver's own hostname, not the
  query name.

### The four probes

| Probe | Timed interval | Loss | Default `pings` |
|---|---|---|---|
| icmp | Immediately before the send syscall to echo reply received | No matching reply before the deadline | 20 |
| tcp | Connect started to connection established, then closed | Refused, unreachable, or not established within `connect_timeout` | 20 |
| dns | Immediately before the UDP send to a matching response received | Deadline passed, or response code other than expected (default NOERROR). A truncated response counts as success | 20 |
| http | Connect start to first response byte: TCP handshake, TLS handshake and server time. GET on a fresh connection per attempt | Deadline passed, connection or TLS failure, connect phase over `connect_timeout`, status outside 2xx/3xx. Redirects are not followed | 5 |

**ICMP.**

- One shared socket and one reader goroutine per address family, delivering
  replies to waiting attempts.
- Unprivileged datagram ICMP sockets are used where available: always on
  macOS; on Linux when `net.ipv4.ping_group_range` permits (it governs IPv6
  too, defaults to closed in the kernel, and is set per network namespace, so
  containers have their own value). Otherwise a raw socket, which needs
  `CAP_NET_RAW` on Linux. The process never needs to run as root. The active
  mode is reported in health, and failure of both modes logs an error naming
  the sysctl and the capability.
- **Reply matching.** A reply matches an attempt on reply source address,
  sequence number and a token in the payload (a per-process random 64-bit
  value plus a per-attempt counter). Only Echo Reply types are accepted. The
  echo ID is checked on raw and macOS sockets and ignored on Linux datagram
  sockets, where the kernel rewrites it. Sequence numbers run continuously per
  socket and are never restarted per round. A second reply for the same key is
  ignored. Both behaviours were confirmed by experiment on 2026-12-21: on
  Linux (kernel 7.2, in a container) the kernel rewrites the ID to the
  socket's local port and delivers a reply only to the socket that sent the
  request; on macOS the ID is preserved and every ICMP datagram socket sees
  every reply.
- Payload is 56 bytes including the token.
- Timestamps are taken in user space. A test compares against the system
  `ping` to a LAN target **under load** (300 targets, writer active); kernel
  receive timestamps are added if the median offset exceeds 50 µs or the 99th
  percentile exceeds 500 µs.

  **Measured on 2026-12-21, and not yet settled.**
  `internal/scheduler/accuracy_test.go` pings one address from Wisping and
  from the system `ping` at the same time, 200 ms apart, idle and then while
  300 loopback targets (20 pings a second apart, every 30 seconds, about 190
  rounds in flight) are probed and their rounds stored. The system `ping` is
  the reference because it takes its receive time from the kernel. An offset
  is Wisping's figure minus `ping`'s.

  | Path, platform | Samples | Condition | Median offset | 99th percentile offset |
  |---|---|---|---|---|
  | Loopback, macOS (Darwin 27.2), arm64 | 500, two runs | under load | +26, +34 µs | +144, +45 µs |
  | Loopback, macOS (Darwin 27.2), arm64 | 500, two runs | idle | +52, +57 µs | +132, +52 µs |
  | Loopback, Linux 7.2, arm64, in a container | 150, one run | under load | +15 µs | +153 µs |
  | Loopback, Linux 7.2, arm64, in a container | 150, one run | idle | +29 µs | not usable |

  What this shows: on loopback under load, which is the condition the rule
  names, both figures are inside the limits. What it does not show:

  - **The LAN case, which is what the rule asks for, has not been measured.**
    Loopback has no network card and no interrupt path. The only LAN host
    available was behind Wi-Fi, with a 3.5 ms median and a 70 ms 99th
    percentile; across four runs the median offset there ranged from −211 µs
    to +367 µs, which is jitter, not timestamp error. The test withholds its
    verdict when the path is that noisy.
  - **Idle on macOS, the median offset is at or just over the 50 µs limit.**
    Idle is how a small installation mostly runs. The cause is not
    established.
  - **The 99th percentile varies a lot between runs.** Earlier runs of 150
    samples gave +232, +293 and −9 µs on the same machine.

  So kernel receive timestamps are **not added now, and the question stays
  open**. It is to be decided from several runs against a wired LAN host on
  Linux and on macOS. If the idle median stays over the limit there, they are
  added.

**TCP.** `connect_timeout` defaults to 900 ms, below the kernel's 1 second
initial retransmission timer. Without this a lost first packet would be
retried by the kernel and recorded as about one second of latency instead of
as loss. Raising it above 1 s is allowed with that caveat documented. A refused
connection counts as loss: the service is not answering.

**DNS.** UDP only, built on `golang.org/x/net/dns/dnsmessage`. A fresh random
source port per attempt; responses are matched on transaction ID, source
address and port, and question section. Repeated queries for one name measure
the resolver's cached path; this is stated in the documentation.

**HTTP.** The pre-resolved address is dialled through a custom dialer, with
the hostname kept for SNI, certificate verification and the `Host` header, so
no name lookup happens inside the timed section. Proxy settings from the
environment are ignored. Keep-alives and the TLS session cache are off, so
every attempt pays the full handshake and attempts are comparable. The body is
not read. This probe measures three to four round trips plus server time and
is not comparable with ICMP figures; the UI labels it accordingly. It differs
from upstream on purpose: upstream's curl probe also times name lookup and the
body transfer.

## 5. Scheduling

- Each target has a fixed offset within its interval: a hash of its ID modulo
  the interval in milliseconds. Offsets are pseudo-random and stable across
  restarts; changing a target's interval recomputes its offset.
- The next fire time is computed from the **wall clock** as the next slot `t`
  with `(t − offset) mod interval = 0`, so the phase survives sleep and
  restarts. The round's stored `time` is that slot.
- A global cap of 512 limits concurrently running rounds. A round that cannot
  get a slot at its fire time, or whose predecessor for the same target is
  still running, is **skipped and counted**. Rounds never queue or start late.
- A slot the scheduler reaches more than 1 second late, because the machine
  slept or the clock was stepped forward, is **missed and counted**, not run
  late; every slot that passed meanwhile is counted. Timers run on the
  monotonic clock, which stops during sleep, so the scheduler looks at the
  wall clock at least every 5 seconds and resumes at the first slot after
  waking. After a backward step, slots that lie ahead again are run again;
  the store ignores a second round for a slot it already holds.
- Offsets are fixed, so when the cap is reached the same targets tend to be
  skipped at every slot. The first time a target is skipped for the cap, and
  when it recovers, is logged by name.
- On shutdown, rounds in flight are cancelled and discarded.
- At startup and on reload, the expected concurrency,
  `Σ worstCaseRound / interval`, is compared with the cap and a warning is
  logged if it is higher.
- **Suspend and clock jumps.** At round end, elapsed wall time is compared
  with elapsed monotonic time. If they differ by more than 2 seconds the round
  is discarded, leaving a gap, and the event is logged. Loss that did not
  happen on the network is never recorded.
- On a new config snapshot, unchanged targets keep running undisturbed;
  removed targets stop after their current round; new and changed targets
  start at their next slot.

## 6. Configuration

One YAML file, parsed strictly with `github.com/goccy/go-yaml`: an unknown key
is an error.

```yaml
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
```

- A node with a `probe` key is a target. A node without one is a group.
- Inheritable settings (`interval`, `pings`, `spacing`, `timeout`,
  `connect_timeout`, `family`, `renderer`) flow from `defaults` down through
  groups to targets; the nearest value wins. Where no value is set anywhere,
  the probe's own default applies (so `http` uses 5 pings unless told
  otherwise).
- Every setting key of every probe is a reserved word and cannot be a child
  node name. `check-config` reports collisions.
- The slash-joined path is the target's stable ID.
- `interval` may not exceed 10 minutes in v1.
- The file is checked by path every 2 seconds for a change of identity, size
  or modification time, so editors and tools that replace the file by rename
  are handled without a file-notification dependency. A changed file is
  loaded once two checks in a row find it the same, so a file that is still
  being written is not loaded; a truncated file would otherwise load as a
  valid config with fewer targets. `SIGHUP` reloads at once, and forces a
  reload the check did not see.

## 7. HTTP API

Read-only JSON under `/api/v1`. Default bind `127.0.0.1:8080`. No
authentication in v1.

### Protection without authentication

Binding to localhost does not stop a hostile web page from reading the API
through DNS rebinding, which would expose the monitored network's layout.

- Requests whose `Host` header is not `localhost`, `127.0.0.1`, `[::1]` or
  listed in `server.allowed_hosts` are rejected.
- No cross-origin headers are sent. Responses carry a content security policy,
  `X-Content-Type-Options`, `Referrer-Policy` and `frame-ancestors 'none'`.
- `/series` accepts at most 100 targets and 2,000 points per request.
- A warning is logged at startup when `--listen` is not a loopback address.
- The documentation includes a reverse-proxy example with authentication.

### Endpoints

| Endpoint | Returns |
|---|---|
| `GET /api/v1/tree` | The target tree: IDs, titles, probe types, effective settings, default renderer |
| `GET /api/v1/series` | Display columns for one or more targets |
| `GET /api/v1/health` | Status; HTTP 503 when unhealthy |

`/series` parameters: `target` (repeatable), `source` (repeatable, default
`local`), `from`, `to` (Unix seconds), `points` (per target).

```json
{
  "series": [
    {
      "target": "europe/dns",
      "source": "local",
      "tier": "medium",
      "step": 1200,
      "columns": [
        [1798000800, 400, 3, 812, 40211, [812, 901, "…21 values…", 40211]],
        [1798002000, 400, 400, null, null, []]
      ]
    }
  ],
  "unknown": ["no/such/target"]
}
```

A column is `[time, sent, lost, min, max, quantiles]`. Times are Unix seconds;
latencies are integer microseconds; `step` is the column width in seconds. A
missing column is a gap (no data); a column with `lost == sent` is total loss.

`/health` reports: config status and last reload error; skipped and discarded
round counts; the active ICMP mode; writer queue depth, dropped rounds and
last successful write time; rollup watermark lag; database size; version.

Responses are gzip-compressed when the client accepts it. Errors use standard
status codes with a body `{"error": "..."}`.

## 8. UI

A single page. All view state lives in the query string
(`/?target=europe/dns&from=…&to=…&renderer=smoke`), so there are no client
routes and any view can be linked. Linked URLs carry absolute times.

### Layout

- Left: target tree with a search box.
- Group selected: a small graph for each child target, each with its own
  vertical scale, sharing one crosshair.
- Target selected: one large graph and summary figures for the visible range,
  as real text:
  - median: the pooled median over the range, weighting columns by successes;
  - loss: `Σlost / Σsent`;
  - minimum and maximum: the true extremes.

### Interaction

- Range presets: 3 hours, 30 hours, 10 days, 1 year, plus "reset to preset".
- Drag draws a selection and zooms to it. Shift-drag or the wheel pans.
  Double-click or Escape steps back. Arrow keys pan and `+`/`−` zoom.
- Hover shows the column's time, median, minimum, maximum, `lost/sent`, tier
  and step.
- Times are shown in the browser's zone with the zone labelled, with a UTC
  toggle.
- Light and dark themes follow the system setting, live.

### Fetching

- A group view is fetched in one request.
- Live views poll at the larger of the shortest target interval in view and
  the current `step`. Polls are incremental: they request columns from the
  last one held, and a full refetch happens only when range or tier changes.
- Polling stops when the tab is hidden (with one catch-up fetch on return) and
  when the view's end is in the past.

### Renderer seam

```ts
interface Renderer {
  id: string;
  label: string;
  multiTarget?: boolean;            // can draw more than one series
  mount(el: HTMLElement, ctx: RenderContext): RendererInstance;
}
interface RendererInstance {
  update(state: {
    series: SeriesData[];
    domain: [number, number];       // visible time range
    theme: Theme;
    yScale: 'linear' | 'log';
  }): void;
  resize(size: { width: number; height: number; dpr: number }): void;
  setCursor?(t: number | null): void;   // shared crosshair
  destroy(): void;
}
interface RenderContext {
  onZoom(domain: [number, number]): void;
  onHover(t: number | null): void;
}
```

The host owns resize observation, pixel density, theme, time range and the
URL; renderers are pure views. The registry maps an ID to a loader
(`() => Promise<Renderer>`) so later renderers stay out of the main bundle.
There is no data-shape negotiation: every renderer receives the same columns.
A renderer is not guaranteed to work in the group view; each declares whether
it does.

Which renderer is used, in order: the URL's `renderer`; the user's stored
override for that target (browser local storage); the inherited `renderer`
config key; `smoke`. A stored ID that no longer exists is discarded. Storage
access is wrapped so a blocked store does not break the page.

### Renderers shipped in v1

**smoke** (default). It follows upstream's drawing rules, restated here from
the UI review's reading of upstream; matching them is deliberate and is
acknowledged in CREDITS.

- Each column's 21 quantiles are treated as a quantile function. Band `k`
  spans quantile `k` to quantile `20 − k`, for `k = 0…9`.
- Bands are **opaque** fills drawn outermost first, from a ramp interpolated
  between the theme's background and foreground, lightest outside and darkest
  near the median. Column edges snap to device pixels.
- The median (quantile 10) is drawn on top as a line at least 2 CSS pixels
  thick, coloured by the column's loss percentage in eight steps: 0; up to 1;
  up to 5; up to 10; up to 25; up to 50; under 100; 100.
- The palette is the project's own: eight colours of steadily changing
  lightness running green, blues, purple, magenta, red, dark red, defined per
  theme. The exact values are fixed in build step 4 and checked with a
  colour-vision-deficiency simulator and for contrast on both backgrounds.
- A column with total loss is drawn as a full-height marker in the 100%
  colour. A missing column stays empty.
- Vertical scale: 0 to 1.2 × the highest column median in view. Values above
  it are clipped to the top edge, not dropped, so spikes stay visible. The log
  toggle uses a lower bound of 1 ms.
- Departure from upstream: upstream thins the smoke when pings are lost. Here
  the smoke always shows the distribution of the successes, and loss is shown
  only by the median colour and the figures.

**percentiles**. Three lines: median, 90th percentile (quantile 18) and
maximum, with loss as a separate strip beneath. The 90th percentile is of
successful attempts only.

### Accessibility

- Loss is never conveyed by colour alone: the tooltip, the summary and the
  percentiles renderer's strip carry the number.
- Each graph container has `role="img"` and a generated label (target, range,
  median, loss, maximum). Presets and the renderer switch are real controls.

## 9. Operations

- **Logging:** structured, to stderr, via `log/slog`, with a level flag.
- **Shutdown:** on `SIGTERM` the writer flushes and the process exits cleanly.
- **Service files:** a systemd unit (`DynamicUser=yes`, `StateDirectory=`,
  `AmbientCapabilities=CAP_NET_RAW` as the ICMP fallback) and a launchd plist
  ship in the repository.
- **Health:** as in section 7; suitable for a proxy or supervisor check.
- **Backup, migrations, disk-full behaviour:** as in section 3.

## 10. Licence and credit

- `LICENSE` holds the current GPL version 2 text from gnu.org. Every source
  file, including `.svelte`, `.ts`, `.css`, YAML and SQL, carries
  `SPDX-License-Identifier: GPL-2.0-or-later` and a copyright line. A
  `COPYRIGHT` file names the copyright holder.
- `CREDITS.md` says: SmokePing by Tobias Oetiker and Niko Tyni, its original
  authors; reproduces upstream's CONTRIBUTORS entries with their stated roles
  (Simon Leinen, SNMP_Session; David Schweikert, Config::Grammar; Jack
  Cummings, graphs for long pings); and acknowledges "the many contributors
  recorded in upstream's CHANGES file and git history", linking both. It does
  not list per-probe authors, which would imply derivation.
- `CREDITS.md` also lists what was adopted from upstream on purpose: the
  concept, the smoke drawing rules, the loss thresholds, and the default of 20
  pings per round.
- The README opens with an "Origins" section saying the same and that this is
  an independent project, not affiliated with or endorsed by upstream. The
  UI's About page repeats the credit and link.

### Keeping the implementation independent

1. Upstream's source is never opened during implementation and never placed in
   an implementing agent's context. Behaviour comes from this spec.
2. Where this spec matches upstream on purpose, it says so, and CREDITS lists
   it.
3. If any upstream text, table or code is ever adopted, it keeps upstream's
   copyright line beside ours and is listed in CREDITS.
4. The project's claim is therefore: "no upstream code is copied except as
   listed in CREDITS".

### Dependencies

- Code that ships in the binary is limited to these SPDX licences: MIT, ISC,
  BSD-2-Clause, BSD-3-Clause, 0BSD, Unlicense, CC0-1.0, and SQLite's public
  domain dedication. This keeps the binary distributable under GPL version 2,
  as upstream is.
- An Apache-2.0 dependency would not block shipping, but the binary could then
  only be distributed under GPL version 3. Adding one requires the owner's
  explicit decision.
- The CI check scans only what ships: the Go build graph of the main package
  and the modules Vite bundles. Build-time tools (TypeScript, Vite and their
  dependencies) are not distributed and are not scanned.
- D3 is imported as individual submodules, never the `d3` meta-package.

### Notices and source

- CI generates `THIRD_PARTY_NOTICES` from the same two sources, including the
  patent grants of `golang.org/x/*` and the extra licence files of the
  `modernc.org` modules. It is embedded in the binary, printed by
  `wisping licenses`, linked from the About page, and included in every
  release archive.
- Every binary release has the exact source tarball attached.

## 11. Repository layout

```
cmd/wisping/          entry point
internal/config/      parse, validate, watch
internal/hist/        histogram
internal/round/       the round value shared by probes, sink and store
internal/scheduler/
internal/probe/       icmp, tcp, dns, http
internal/sink/
internal/store/       SQLite, histogram, rollups, retention, migrations
internal/api/         JSON handlers; serves the embedded UI
web/                  Svelte + TypeScript + D3 source
web/dist/             built UI; a placeholder index.html is committed
packaging/            systemd unit, launchd plist, reverse-proxy example
docs/
```

`go build` works on a fresh clone because of the placeholder. `make build`
(install, Vite build, Go build) is the real path and needs Node; the README
says so.

## 12. Testing

- **Config:** table tests for inheritance, probe defaults, strictness,
  reserved names and every validation failure.
- **Histogram:** encode, decode, merge and quantile read-back against a
  reference computation, including the 2% bound.
- **Probes:** each against local listeners, including timeout, refusal and
  late-reply cases; ICMP matching with a second process pinging concurrently;
  the TCP connect-timeout rule against a listener that drops the first packet.
- **Scheduler:** fake clock and fake probes; slot computation, the cap,
  skip-on-overrun, discard on clock jump, snapshot changes.
- **Store:** temporary database; writes, duplicate slots, rollup against a
  reference, dirty-bucket recomputation, watermark-gated retention, every
  query rule in section 3 for each UI preset, including ranges older than the
  raw horizon and the not-yet-rolled-up tail.
- **API:** handlers against a seeded Store that includes rollup rows; Host
  rejection; request caps.
- **Integration:** start the real binary against local listeners and confirm
  rows arrive and are served.
- **UI:** unit tests for data-to-drawing transforms with fixed inputs; one
  browser test that loads a seeded instance and confirms both renderers draw
  and switch.
- Go tests run with the race detector. CI runs lint, type checks, all tests,
  the licence check and a full build on every push.

## 13. Implementation conventions

- Series data is held outside Svelte's deep reactivity (`$state.raw` or a
  plain variable) and replaced, never mutated; the draw loop reads no reactive
  state.
- Renderers are mounted from an effect with `destroy` in its cleanup.
- Zoom gestures update the view immediately and re-query once the gesture
  ends.

## 14. Build order

1. Skeleton; licence CI check; config loading; Store with the **full schema**
   (all tiers), histogram code and the raw write path; sizing measurement
   recorded in section 3
2. ICMP probe (after confirming Linux socket behaviour) and Scheduler; the
   systemd unit, so non-root ICMP is settled where it is tested
3. Query rules and API, tested against fixtures that include rollup rows;
   Host protection; health; logging
4. UI shell and smoke renderer (first usable version)
5. TCP, DNS and HTTP probes
6. Rollup and retention jobs
7. Percentiles renderer and the switcher
8. Backup command, notices generation, packaging for Linux and macOS on amd64
   and arm64, documentation

## 15. Decisions and assumptions

All three were confirmed by the owner on 2026-12-21.

1. **The name: decided, Wisping.** The working title was already used by
   `github.com/base0x02/` and `github.com/carrotis/` projects of that name,
   and upstream has its own `oetiker/smokeping-3.x`. Checked on 2026-12-21 for
   "wisping": no package on npm, PyPI, crates.io or Homebrew; no Go package of
   that name on pkg.go.dev; no Docker Hub account; one unrelated GitHub
   repository (`sriaro/wisping`, a Windows maintenance tool, no stars). The
   GitHub account name `wisping` is taken by an inactive user, so the project
   cannot have an organisation of that exact name. `wisping.com` is registered
   and parked; `.org`, `.net` and `.io` were unregistered. No trademark
   register has been checked.
2. **Fidelity of the smoke renderer: decided.** upstream's drawing rules
   with the project's own palette.
3. **Dependency licences: decided.** strict allowlist for shipped code.

Other assumptions:

- The repository lives at `github.com/neverprepared/wisping` (decided), which
  is also the Go module path.
- Whether it is public or private is not yet decided, and it sets the CI
  runners. Public: GitHub-hosted runners, which are free for public
  repositories and keep pull requests from forks off the organisation's
  persistent self-hosted machines. Private: the organisation's self-hosted
  pool (`[self-hosted, Linux, X64]` and `[self-hosted, macOS, ARM64]`), since
  hosted runners on its private repositories depend on billing state.
- "Switch visualisation per probe" means a per-target default from config plus
  a per-target user override.
- Whether attaching a source tarball fully satisfies the GPL's source
  requirement for binary releases should be confirmed by a lawyer before the
  first binary release.

## 16. Review findings not adopted

- **Drop the second renderer from v1** (licence and scope review, "consider").
  Kept: the owner asked for it explicitly.
- **An optional explicit `id:` per target** to survive renames. Deferred;
  rename behaviour is documented.
- **A global minimum gap between any two packets**, as fping has. Deferred;
  millisecond-granular offsets spread rounds, and the concurrency warning
  covers overload.
- **Closing TCP probes with a reset** to avoid lingering sockets. Deferred;
  the accumulation is harmless at these rates.
- **Storing fixed quantiles in rollups with approximate merging** (storage
  review's lighter alternative). Histograms were chosen so that merged columns
  and percentile lines can be trusted.
