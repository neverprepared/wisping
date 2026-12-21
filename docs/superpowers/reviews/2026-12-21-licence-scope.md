# Review: licence, credit, scope and operability

Spec: `docs/superpowers/specs/2026-12-21-smokeping-ng-design.md` (draft, 2026-12-21)
Reviewer lens: licensing and attribution, scope discipline, operability.
Not legal advice. Items marked **[lawyer]** need a qualified opinion before release.

Upstream checked at `oetiker/SmokePing` HEAD `54e23d2` (2026-08-10, shallow clone).
Dependency licences checked by resolving a real module graph (`go mod tidy` on
go1.27.4) and real npm installs (`npm i --ignore-scripts`) on 2026-12-21, reading
the LICENSE files and `package.json` `license` fields.

---

## Findings, most severe first

### 1. BLOCKER: the name `smokeping-ng` is already taken by a project with the same purpose (§13, §1)

- `github.com/base0x02/smokeping-ng`, created 2026-11-01, description "Modern
  self-hosted SmokePing replacement: fping latency/loss smoke graphs, alerts, and
  SmokePing config + RRD import". Its README calls itself "a modern, self-hosted
  replacement for SmokePing" with smoke graphs coloured by loss. It is the same
  pitch as this spec. No licence declared, 1 star, so small, but first.
- `github.com/carrotis/smokeping-ng` also exists (Python, created 2020, no description).
- Upstream itself has an official re-engineering attempt, `oetiker/smokeping-3.x`
  ("reengineered SmokePing, using Extopus as its frontend", 148 stars, dormant since 2016).
  A third party using "-ng" next to an author's own abandoned successor makes the
  "official next generation" reading more likely, not less.
- There is also an existing Go rewrite, `moyada/SmokePing`.
- Trademark: I found no registration for "SmokePing" in a web search (results only
  showed OETIKER hose-clamp marks owned by Oetiker Schweiz AG, unrelated). I did not
  search USPTO, EUIPO or the Swiss IPI registers directly. Absence of a registration
  does not mean absence of rights: an unregistered mark in long use can still be
  protected, and "SmokePing" has 20+ years of use by one author. **[lawyer]**

The README disclaimer in §9 does not fix this: the binary name, the repository name
and every package name carry "smokeping" without the disclaimer.

**Recommend:** pick a distinct name before any code exists (renaming later touches
the binary, module path, config paths, systemd unit, data dir). Use "inspired by
SmokePing" in the tagline and Origins section, not in the name. If the owner still
wants the name, make the courtesy note to Tobias Oetiker (§13) a precondition, not
optional, and ask him explicitly about the name.

### 2. BLOCKER: no Host-header check, so the no-auth API is readable by any web page via DNS rebinding (§7)

"Bind to localhost, use a reverse proxy" protects against other hosts, not against
the operator's own browser. A malicious page can rebind its hostname to 127.0.0.1
and read `/api/v1/tree` (every monitored internal host, resolver and URL) and
`/api/v1/series`. Loopback binding alone is not a defence. This is the attack that
hit many "localhost-only" dev servers.

Minimum I would require for v1, all cheap:
1. Reject requests whose `Host` is not in an allowlist (`localhost`, `127.0.0.1`,
   `[::1]`, plus names from a `server.allowed_hosts` config key for the proxy case).
2. Send no CORS headers; set `Content-Security-Policy`, `X-Content-Type-Options`,
   `Referrer-Policy`, `frame-ancestors 'none'`.
3. Log a prominent warning at startup when `--listen` is not loopback.
4. Cap `points` and the number of `target` parameters per `/series` request, and the
   time range, so an unauthenticated request cannot make the server scan years of
   rows for hundreds of targets.
5. Ship a documented reverse-proxy example (Caddy or nginx) that includes auth.

The no-auth decision itself (settled in #1540) is acceptable for v1 with these. I am
not reopening it.

### 3. SHOULD-FIX: the dependency allowlist is wrong in both directions and the CI check will fail on day one (§9)

**The FSF claim is accurate.** gnu.org/licenses/license-list.html (#apache2): Apache
2.0 is "compatible with version 3 of the GNU GPL" and "not compatible with GPL
version 2 ... patent termination and indemnification provisions".

**But the conclusion is overstated.** The project is GPL-2.0-**or-later**. A binary
that links Apache-2.0 code can still be distributed, under GPLv3, by exercising the
"or later" option. What an Apache-2.0 dependency actually costs is that the
*distributed binary* is only GPLv3-distributable, while the source stays
GPL-2.0-or-later. That is a real decision, but it is "which GPL version the binary
ships under", not "cannot ship". The spec should say that. **[lawyer]** for
confirmation.

**Actual licences of the likely dependencies** (resolved graph, not guesses):

| Module | Version | Licence | Ships in binary | Notes |
|---|---|---|---|---|
| golang.org/x/net | v0.65.0 | BSD-3-Clause + PATENTS grant | yes | `icmp`, `dns/dnsmessage` |
| golang.org/x/sys | v0.51.0 | BSD-3-Clause + PATENTS grant | yes | |
| modernc.org/sqlite | v1.64.0 | BSD-3-Clause | yes | bundles SQLite (public domain), see its LICENSE-3RD-PARTY.md |
| modernc.org/libc | v1.80.1 | BSD-3-Clause | yes | contains musl (MIT), Go (BSD-3), go-netdb (MIT), nixpkgs (MIT) portions |
| modernc.org/mathutil, memory | | BSD-3-Clause | yes | memory carries extra LICENSE-GO, LICENSE-MMAP-GO |
| github.com/dustin/go-humanize | v1.1.0 | MIT | yes | via modernc |
| github.com/google/uuid | v1.6.0 | BSD-3-Clause | yes | via modernc |
| github.com/mattn/go-isatty | v0.0.24 | MIT | yes | via modernc |
| github.com/ncruces/go-strftime | v1.1.0 | MIT | yes | via modernc |
| github.com/remyoudompheng/bigfft | 2023 pseudo | BSD-3-Clause | yes | via modernc |
| **go.yaml.in/yaml/v3** | v3.0.6 | **Apache-2.0 (most files) + MIT (libyaml port)** | yes | trips the policy |
| github.com/goccy/go-yaml | v1.19.2 | MIT | yes | supports strict unknown-field rejection |
| github.com/miekg/dns | v1.1.74 | BSD-3-Clause | yes | |
| github.com/fsnotify/fsnotify | v1.10.1 | BSD-3-Clause | yes | |
| svelte (runtime) | 5.63.0 | MIT | yes (bundled JS) | |
| svelte deps aria-query, axobject-query | | **Apache-2.0** | no | imported only by `src/compiler/.../a11y`; build-time |
| d3 submodules (scale, array, shape, zoom, selection, axis, color, interpolate, format, time, time-format) | 7.9.2 tree | ISC | yes | |
| d3-ease | | BSD-3-Clause | yes if used | |
| robust-predicates | 3.0.3 | **Unlicense** | only if d3-delaunay is pulled in (the `d3` meta-package does) | |
| vite | 8.4.5 | MIT | no | |
| lightningcss (vite dep) | | **MPL-2.0** | no | build-time |
| typescript | 7.1.2 | **Apache-2.0** | no | build-time; ships a native `@typescript/typescript-<platform>` binary, also Apache-2.0 |
| vitest deps detect-libc, expect-type | | Apache-2.0 | no | test-time |

Consequences:
- A CI check that scans the whole lockfile against "MIT, ISC, BSD" fails immediately
  on typescript, lightningcss, aria-query. It must scan **only what ships**: the Go
  build graph (`go list -deps` of the main package, e.g. `go-licenses report`) and
  the modules Vite actually bundles (e.g. `rollup-plugin-license` over the final
  chunk), not `node_modules`.
- "BSD" is not specific enough. BSD-4-Clause (advertising clause) is
  GPL-incompatible. Allowlist SPDX IDs: `MIT, ISC, BSD-2-Clause, BSD-3-Clause,
  0BSD, Unlicense, CC0-1.0, blessing/public-domain (SQLite)`. Without the last
  three, SQLite and robust-predicates fail the check.
- Use `github.com/goccy/go-yaml` (MIT, has `DisallowUnknownField`) instead of
  `go.yaml.in/yaml/v3`, or record the GPLv3-binary decision.
- Consider `golang.org/x/net/dns/dnsmessage` (already a dependency) instead of
  `miekg/dns`: one query with an rcode check does not need a full DNS library. I did
  not verify miekg/dns's current maintenance status (I recall a v2 move off GitHub,
  unconfirmed).
- Import d3 submodules, never the `d3` meta-package, to keep the bundle and the
  notice list small.

### 4. SHOULD-FIX: §9 says nothing about the third-party notices a binary must carry

Every MIT, ISC and BSD licence above requires its copyright notice and licence text
to accompany binary distributions. A Go binary with embedded minified JS strips all
of them. The spec needs:
- A generated `THIRD_PARTY_NOTICES` (Go graph + Vite bundle), produced in CI, embedded
  in the binary, served from the About page, printed by a `licenses` subcommand, and
  included in every release archive.
- Preserve the PATENTS files of x/net and x/sys and the extra licence files of
  modernc.org/libc, modernc.org/memory and modernc.org/sqlite (it publishes a
  generated LICENSE-3RD-PARTY.md listing what you must carry).
- GPLv2 §3 source obligation for binary releases: release assets should link to the
  exact tagged source, and the archive should state where it is. Whether a link
  satisfies §3 versus a written offer is **[lawyer]**; the usual practice is to
  attach a source tarball to each release, which removes the question.
- The minified UI bundle's "preferred form for modification" is `web/`; say so in
  the notices.

### 5. SHOULD-FIX: the credit section is inaccurate and incomplete (§9)

- **Niko Tyni is listed as a contributor; upstream lists him as an original author.**
  README.md line 10: "Original Authors: Tobias Oetiker ... and Niko Tyni", and the
  POD `=head1 AUTHOR` of `lib/Smokeping.pm` names both. CONTRIBUTORS says only
  "Many Patches". CREDITS must say "SmokePing by Tobias Oetiker and Niko Tyni".
- The other four names do match CONTRIBUTORS exactly. But two of them are credited
  upstream for bundled libraries, not SmokePing itself: Simon Leinen for
  SNMP_Session.pm (its own Artistic-2.0 library), David Schweikert for
  Config::Grammar. Listing them is fine; say what for, as upstream does.
- CONTRIBUTORS is badly out of date. CHANGES (7,843 lines) credits roughly 77
  distinct people/handles; per-probe `authors` blocks name about 25 more, e.g. Niko
  Tyni (most EchoPing/LDAP/Radius/basefork probes), Gerald Combs (Curl), Christoph
  Heine (AnotherDNS, AnotherSSH), Norman Rasmussen (TCPPing), Andre Stolze, Carl
  Elkins, Chris Poetzel, Igor Petrovski (DNS), Joerg Kummer (CiscoRTTMon*), Bill
  Fenner (DismanPing), Pete Heist (IRTT), Steven Wilton (FPingContinuous) and others.
- **Do not** enumerate per-probe authors in CREDITS. With no code copied, naming
  the authors of the upstream DNS/HTTP/TCP probes beside our probes of the same name
  implies derivation that the clean-implementation claim denies, and the list cannot
  be kept accurate. Instead: name the two original authors, reproduce the
  CONTRIBUTORS entries with their stated roles, and say "and the many contributors
  recorded in upstream's CHANGES file and git history", linking both.

### 6. SHOULD-FIX: "clean reimplementation" is not clean in practice; adopt a concrete rule (§1, §9)

The reasoning is sound as far as it goes: copyright protects expression, not the idea
of a smoke graph, so an independent implementation is not a derivative work and
GPL is a choice. **[lawyer]** for the general principle. What undermines "clean"
here: the upstream source is cloned on the implementing machine, reviewers
(including this one) have read it, and LLM implementers reproduce what is in context.
The likely leaks are not whole files but literal tables and text: the loss-colour
table, the smoke-band shading constants, probe parameter names and defaults, help
and documentation prose, the config example.

The saving grace: because this project is GPL-2.0-or-later, accidental derivation
is licence-compatible. The real exposure is a missing copyright notice and a false
"no upstream code is copied" statement, not a licence breach. So the rule should be
about honesty and notices, not a heavyweight clean room:

1. The upstream clone is never placed in an implementing agent's context or prompt,
   and no file under it is opened during implementation. It lives outside the repo.
2. Behaviour comes from this spec. Where a spec value matches upstream on purpose
   (20 pings, loss colour scale), the spec says so and CREDITS lists it.
3. Any upstream text, table or code that is adopted keeps the upstream copyright line
   (`Copyright (c) 2001 Tobias Oetiker` plus the file's authors) next to ours, and
   is listed in CREDITS. Then the statement in §9 stays true.
4. Change §9 from "no upstream code is copied" to "no upstream code is copied except
   as listed in CREDITS".

### 7. SHOULD-FIX: operability gaps a real user hits within a month (§3, §7, §12)

None of these is in the spec or the build order:
- **Disk full / storage failure.** "Storage failure is an error to the log" does not
  say what the batching writer does. Define: bounded queue, drop oldest and count,
  surface in health, keep probing, retry; never block probes, never grow memory
  without bound, never crash-loop.
- **Backup.** Copying a WAL-mode SQLite file while running can produce a corrupt
  copy. Provide `backup --out <file>` (SQLite online backup or `VACUUM INTO`) and
  document it.
- **Upgrade and migration failure.** Startup migrations on a multi-GB database: run
  each in a transaction, refuse to start (clear message) if the schema is newer than
  the binary, recommend or take a backup before migrating, and make a migration
  that takes minutes visible in the log, not a hung start.
- **Single instance.** Lock the data directory so two processes cannot share one DB.
- **Logs.** Specify structured logging (`log/slog`) to stderr, level flag; journald
  picks it up.
- **Service units.** Step 8 is "packaging" but ships no systemd unit or launchd plist.
  The unit is where non-root ICMP is actually solved:
  `DynamicUser=yes`, `StateDirectory=`, `AmbientCapabilities=CAP_NET_RAW` as the
  fallback. Ship it.
- **Non-root ICMP on Linux.** Recent systemd sets `net.ipv4.ping_group_range` to
  allow all groups, but not every distro or container runtime does. Health should
  report which ICMP mode is active and log a clear error naming the sysctl and the
  capability when neither works. (I did not verify per-distro defaults.)
- **Health endpoint semantics.** Return 503 when unhealthy so it works with probes and
  proxies; include last successful write time and writer queue depth.
- **Graceful shutdown.** Flush the batch on SIGTERM.
- **Time zones.** Store UTC (fine). The UI must state the display zone (browser local)
  and offer UTC; linked URLs should carry absolute times so a link means the same
  thing in two zones.
- **Clock steps.** Round time is wall-clock; an NTP step back can produce a duplicate
  `(target, source, time)`. Define the primary key and conflict behaviour.
- **Config watching.** Editors and Kubernetes ConfigMaps replace files by rename or
  symlink swap; watch the directory, not the file.

### 8. SHOULD-FIX: build order defers decisions that early steps depend on (§12)

- **Tiers at step 6, after API (3) and UI (4).** The query's tier selection, the
  `tier` field in the API, and the renderer's handling of rows whose `timings` are
  quantiles of length `pings` rather than raw timings of length `sent - lost` are all
  built before rollups exist and will be tested only on raw rows. Put the full schema
  (all tiers), the tier-selection query and a fixture with rollup rows in steps 1 and
  3; the rollup job can still land later.
- **Licence CI check has no step.** Put it in step 1, because step 1 already picks the
  YAML library and SQLite driver (finding 3).
- **The sizing measurement ("an early implementation task") has no step.** Put it
  with the store in step 1; it decides whether the long tier and retention defaults
  are right.
- **Health, logging, backup and the systemd unit have no step.** The ICMP probe in
  step 2 cannot be tested in Linux CI without settling the non-root mode, which is a
  packaging decision currently in step 8.

### 9. SHOULD-FIX: `Query` is undefined when no tier fits (§3, §7)

"Returns rows from the finest tier whose row count does not exceed maxPoints". For a
5-year range with `points=800`, the long tier holds ~21,900 rows per target, so no
tier qualifies. Say what happens: return the coarsest tier anyway, or downsample
server-side (which contradicts nothing, since the server already computes
quantiles). Also cap `points`.

### 10. CONSIDER: the second renderer and the `renderer` config key are speculative (§6, §8)

The settled decision (#1540) is "visualisations are pluggable". A `Renderer` interface
costs little and should stay. What is speculative is the machinery around it in v1:
a renderer registry, a switcher UI, a localStorage override, and a `renderer` key
inherited through the config tree. A presentation preference in the server config is
the wrong layer, and "percentiles exists to prove the seam" is the definition of
building for a hypothetical. Smallest honest version: keep the interface, ship smoke,
add the percentiles renderer and switcher as the first post-v1 change. I am
challenging the scope, not the settled pluggability; owner's call.

The three tiers are not speculative: dropping the long tier would store 5 years at
10-minute resolution, roughly 5x the medium tier's size.

### 11. CONSIDER: HTTP probe defaults are hostile to third-party sites (§4)

20 fresh TLS connections every 60 seconds per HTTP target is 28,800 handshakes a day
to someone else's server. Default `pings` for `http` (and probably `dns` against
public resolvers) should be lower, e.g. 5, or the interval longer. Upstream's
default step is 300 s (`etc/config.dist`: `step = 300`, `pings = 20`), so the spec's
60 s default is already 5x upstream's rate.

### 12. CONSIDER: smaller ambiguities

- §6: "Reserved setting names cannot be used as child node names" needs the full list,
  which includes every probe-specific key (`host`, `url`, `resolver`, `query`,
  `title`, `probe`, ...). A group child named `host` is otherwise ambiguous.
- §3/§6: path-as-ID means moving a target into a group discards its history. An
  optional explicit `id:` key would avoid that at near-zero cost.
- §4: for the `dns` probe, "name resolution happens once per round" is ambiguous:
  the resolver's address, not the query name, is what gets resolved.
- §3: raw rows have `sent - lost` timings; rollup rows have `pings` quantiles. "Same
  shape" hides a semantic difference renderers must know about; the API should say
  which kind each row is (the `tier` field does this only implicitly).
- §9: "Every source file carries SPDX" should explicitly cover `.svelte`, `.ts`,
  `.css`, YAML and SQL migration files, and say what generated files carry.
- §1: "native ICMP" — Go's standard library has no ICMP; it comes from
  `golang.org/x/net/icmp`. Wording only.

### 13. CONSIDER: LICENSE text and headers (§9)

- Upstream's LICENSE is an old GPLv2 text with the obsolete "675 Mass Ave" address.
  Take the current text from gnu.org/licenses/old-licenses/gpl-2.0.txt rather than
  copying upstream's file.
- `GPL-2.0-or-later` is the correct current SPDX identifier (`GPL-2.0+` is
  deprecated). Using the v2 text with or-later headers is the standard way to express
  "v2 or later". Correct as specified.
- Add a top-level copyright holder line (a `COPYRIGHT` file, or
  `SPDX-FileCopyrightText` per file). SPDX names the licence, not the owner; the GPL's
  own "how to apply" instructions expect a copyright line. Following the REUSE spec
  would make this checkable in CI.

---

## Verified correct

- Upstream project licence is **GPL-2.0-or-later**: `COPYRIGHT` ("either version 2 of
  the License, or (at your option) any later version", Copyright (c) 2001 Tobias
  Oetiker); same wording in `lib/Smokeping.pm` and `lib/Smokeping/Slave.pm` POD.
  `LICENSE` is the GPLv2 text.
- The four contributor names in §9 match `CONTRIBUTORS` exactly (the omission is
  Niko Tyni's original-author status, finding 5).
- The FSF statement that Apache-2.0 is incompatible with GPLv2 and compatible with
  GPLv3 is accurate (gnu.org license list, #apache2).
- Upstream defaults are 20 pings per 300 s, as §3 states.
- Every Go module in the likely runtime graph is MIT, BSD-2/3 or public domain,
  **except** go.yaml.in/yaml/v3 (Apache-2.0 + MIT).
- svelte's Apache-2.0 dependencies are compiler-only and do not ship; typescript,
  vite, lightningcss (MPL-2.0) are build-time only.

### Upstream files with terms other than GPL-2.0-or-later (none affects us unless copied)

- `lib/Smokeping/probes/SendEmail.pm`: **GPL-3.0-or-later** (Copyright 2012 Florian
  Coulmier). So upstream as a whole is not uniformly GPL-2.0-or-later.
- `lib/SNMP_Session.pm`, `lib/BER.pm`, `lib/SNMP_util.pm`: Artistic License 2.0,
  Simon Leinen (FSF: GPL-compatible via its relicensing clause).
- `htdocs/js/prototype.js` 1.7.3 and scriptaculous 1.9.0: MIT. `htdocs/js/cropper`:
  BSD (David Spurr, licence.txt).
- 46 of the 47 probe modules carry no licence header at all; they are covered only by
  the top-level COPYRIGHT.

## Could not verify

- Trademark status of "SmokePing" in USPTO, EUIPO or Swiss IPI (only a general web
  search; no registration found, which is not proof of none).
- Whether Tobias Oetiker would object to the name.
- The full upstream contributor list: the clone is shallow (one commit), so git
  authorship could not be counted; the ~77 figure is a rough count of handles in
  CHANGES.
- miekg/dns current maintenance status and any v2 relocation.
- Per-distro and per-container-runtime defaults of `net.ipv4.ping_group_range`.
- Whether a release-page source link satisfies GPLv2 §3 [lawyer].

## Sources

- Upstream files: `COPYRIGHT`, `LICENSE`, `CONTRIBUTORS`, `README.md`, `CHANGES`,
  `lib/Smokeping.pm`, `lib/Smokeping/probes/*.pm`, `lib/SNMP_Session.pm`,
  `htdocs/js/cropper/licence.txt`, `etc/config.dist`.
- FSF licence list: https://www.gnu.org/licenses/license-list.html (#apache2, #MPL-2.0, #Unlicense)
- Go module LICENSE files in `$GOPATH/pkg/mod` after `go mod tidy`; `modernc.org/sqlite@v1.64.0/LICENSE-3RD-PARTY.md`.
- `npm view <pkg> license` and installed `package.json` files.
- https://github.com/base0x02/smokeping-ng, https://github.com/carrotis/smokeping-ng,
  https://github.com/oetiker/smokeping-3.x, https://github.com/moyada/SmokePing (GitHub API, 2026-12-21).
