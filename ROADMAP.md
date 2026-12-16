# go-i2p-testnet → I2P Behavior Analysis UI: Evidence-Based Roadmap

Assessment and roadmap for evolving go-i2p-testnet from an orchestration
harness with a minimal status dashboard into a user-friendly UI/UX for
analyzing I2P behavior at every scale and under a wide range of operating
conditions.

All claims about the current state were verified against this tree
(`experimental` @ `4d4159a`, 2026-11-19): `go build ./...`, `go vet ./...`
and `go test -count=1 ./...` are green. Items that cannot be determined from
the repository alone are labeled as such.

## 1. Current-state assessment

### What the project is today (verified)

**Purpose.** An orchestration harness that runs an isolated I2P testnet of
Docker containers (netid 5, internal-only bridge `172.28.0.0/16`) so go-i2p's
netDb behavior can be debugged against i2pd without live-network noise
([README.md](./README.md:1-8)). It is a *developer/research instrument*, not
a product UI.

**Architecture** (all verified by reading the code):

| Layer | Location | What it does |
|---|---|---|
| Interactive CLI | [main.go](./main.go) (1184 lines, readline) | `start/stop/add/sync/verify_netdb/peers/logs/usage/status` against the Docker API — no docker CLI, no compose |
| Container control | [lib/docker_control/](./lib/docker_control/), [lib/i2pd/](./lib/i2pd/), [lib/go-i2p/](./lib/go-i2p/) | Images, per-router config generation, shared-netDb volume sync |
| I2PControl client | [lib/monitor/i2pcontrol/client.go](./lib/monitor/i2pcontrol/client.go:29-70) | JSON-RPC client, 15 properties, cert pinning, token caching, auth-quirk handling |
| Poller | [lib/monitor/web/poller.go](./lib/monitor/web/poller.go) | 5 s concurrent polling, states `pending/up/stale/down`, 6 failure classifications, 60-sample in-memory history |
| Web UI | [lib/monitor/web/server.go](./lib/monitor/web/server.go:84-97) + 4 templates (281 lines total, **0 `<script>` tags**) | Routes `/`, `/router/{name}`, `/topology`, `/api/topology`, `/api/status`, `/healthz`; server-rendered SVG charts |
| Topology | [lib/monitor/topology/topology.go](./lib/monitor/topology/topology.go:173), [lib/monitor/dashboard/collector.go](./lib/monitor/dashboard/collector.go:466-471) | Edges from i2pd webconsole session tables (via `docker exec wget`), netDb contents, router.info hashes; `observed` vs `inferred` edges |

**What works** (verified): `go build ./...`, `go vet ./...`, and
`go test -count=1 ./...` are all green. The monitor packages carry ~2,500
lines of tests across 10 test files; the orchestration packages
(`docker_control`, `i2pd`, `go-i2p` config) have **no tests**. The audit
trail in [docs/feature-audit.md](./docs/feature-audit.md) is unusually
rigorous — claims were verified against live routers, not names.

**Notable positive:** the blocking bug B-1 from the audit (a stopped-then-
restarted router permanently lost in standalone mode) **is fixed in the
current tree** — `st.checkedKF = ""` is now cleared in the vanish branch
([poller.go:441](./lib/monitor/web/poller.go:441), commit `c7a2305`, after
the audit's `067f30c`).

### Known limitations (verified, from code + FINDINGS.md + audit)

1. **Observability is bounded by what routers expose.** i2pd 2.56 does not
   serve tunnel in/out or fast/high-capacity peer counts over I2PControl
   ([docs/monitoring-discovery.md](./docs/monitoring-discovery.md:95-99),
   live-verified in the audit §I-2). Tunnel counts are recovered by scraping
   the webconsole HTML inside the container; fast/high-cap peers have **no
   source at all** and render `not served by i2pd`.
2. **go-i2p is observable once bootstrapped (floor now configurable).** Its
   I2PControl server was gated on a hardcoded 40-RouterInfo floor (not
   configurable); it is now configurable via `--bootstrap.emergency-reseed-floor`
   and the generated config sets it to `2`, so go-i2p reaches `up` on a small
   testnet. go-i2p also now writes and publishes its own `router.info`, so
   i2pd→go-i2p edges are **observed** (i2pd reports the NTCP2 session). The
   remaining gap is one-directional: go-i2p→i2pd edges stay *inferred* because
   the topology collector reads session tables from i2pd's webconsole and
   go-i2p has no webconsole — go-i2p's own outbound sessions surface only in
   `peers` (TCP view), not the topology graph (audit §I-1).
3. **No per-tunnel, per-destination, or latency data.** The `Sample` struct
   ([client.go:103-122](./lib/monitor/i2pcontrol/client.go:103-122)) is 15
   aggregate counters. There is nothing about individual tunnels, tunnel hop
   peers, RTT, or message delivery success — the things that actually
   diagnose I2P *behavior*.
4. **No persistence.** History is 60 in-memory samples (~5 minutes);
   restarting the CLI clears it (README:141-143). No time-range selection, no
   cross-run comparison, no export.
5. **Logs are outside the UI.** Captured to `./logs/*.log` with scrubbing
   ([lib/monitor/logs.go](./lib/monitor/logs.go)), streamed via CLI — but the
   dashboard shows none of it, and there's no event/error correlation.
6. **Topology is a static ring layout**
   ([topology_view.go:68](./lib/monitor/web/topology_view.go:68)), inferred
   edges capped at 20/router
   ([topology.go:168](./lib/monitor/topology/topology.go:168)), sessions
   readable for i2pd only.
7. **No CI** (no `.github/workflows/`), no issues, one merged PR —
   single-maintainer cadence; branch is `experimental` (no `main`).
8. **i2p-java node exists only as a dockerfile**
   ([i2p-java-node.dockerfile](./lib/dockerfiles/i2p-java-node.dockerfile)) —
   not wired into the CLI (README TODO confirms).
9. **Open upstream defects shape what the UI can show:** SSU2 interop is
   still failing (go-i2p never processes i2pd's Retry —
   [FINDINGS.md:135-160](./FINDINGS.md:135-160)). A "network health" view
   will look broken until these are fixed upstream — the UI must make *why*
   visible, which the current failure-classification design already does well.

### What cannot be determined from the repo alone

- Whether real users exist beyond the maintainer (0 issues, 1 PR). **All
  user/task modeling below is a proposal to validate.**
- Whether upstream go-i2p will gain richer I2PControl properties (tunnel
  detail, latency) — the roadmap's Phase 3+ depends on this or on
  scraping/parsing alternatives.
- Performance characteristics of the poller at 20+ routers (tested at 4 live).

## 2. User and task model *(proposal — validate with maintainers)*

| Audience | Key questions | Workflow the UI must support |
|---|---|---|
| **go-i2p contributor** (primary, today) | "Did my change break tunnel building? Which peer rejected which handshake? Is this a go-i2p bug or harness artifact?" | Reproduce a scenario, watch routers during it, correlate events across routers, capture evidence for a bug report |
| **i2pd/interop curious** | "Do two implementations actually talk? Over which transport?" | Boot a small netnet, see observed edges and transport types, drill into one session |
| **Researcher / protocol analyst** | "How does tunnel formation scale with net size? What happens under churn/failure?" | Scripted scenarios (add/stop/pause routers), longer runs, saved/compared results |
| **Operator-in-training** | "Is my testnet healthy? What do these numbers mean?" | A guided overview with plain-language explanations (the dashboard's `not-serving` + log-derived explanation pattern is the model to expand) |

**Key insight from the evidence:** the repo's own artifacts (FINDINGS.md,
feature-audit.md) show the real job is **evidence collection for defect
triage** — "which router, which moment, which protocol step, honestly
labeled." The UI should double down on that, not become a generic Grafana
clone.

## 3. Product and UX vision

The current design language — server-rendered, dependency-free, honest about
missing data (`not served by i2pd` instead of a fake zero) — is a genuine
asset. Keep it; extend it.

**Core screens (extending the existing four):**

1. **Overview (`/`)** — keep totals + charts + sortable table. Add: an
   **event timeline strip** (router added / stopped / state change / sync /
   topology edge change) above the table, so "when did it break" is
   answerable at a glance.
2. **Router detail (`/router/{name}`)** — add per-router event log, transport
   breakdown (NTCP2 vs SSU2 sessions, from the webconsole collector), and a
   "what this router can/cannot observe" panel (the
   `not_served_by_implementation` list already in the API,
   [server.go:904](./lib/monitor/web/server.go:904), just needs rendering
   prominently).
3. **Topology (`/topology`)** — keep observed/inferred distinction; add edge
   tooltips (transport, bytes, since), node drill-down links, and a toggle to
   hide inferred edges. Force-directed layout is optional polish; the ring
   layout is fine at ≤10 routers.
4. **Tunnels (new)** — the biggest gap. i2pd's `?page=tunnels` page is
   already scraped for counts
   ([collector.go:559](./lib/monitor/dashboard/collector.go:559)); the rows
   contain per-tunnel gateway/destination/length data that could become a
   tunnel table: tunnel → hops → peers, with build success/failure events
   from logs.
5. **Compare (later)** — two runs side by side (e.g., "before/after a go-i2p
   commit"), which requires persistence first.

**Interactions:** time-range selector (once persisted), query-string-driven
filters (shareable URLs — cheap in the current architecture), CSV export per
view.

**Accessibility:** already partially present (`role="img" aria-label` on
SVGs, [topology_view.go:114](./lib/monitor/web/topology_view.go:114)).
Extend: `<table>` alternatives for every chart (the 60-row history table on
`/router/{name}` is exactly this pattern), color-blind-safe palette
(green/amber/red alone is insufficient), keyboard-focusable sort links
(already links).

**Newcomers vs experts:** the README's "Notes on interpreting it" prose
(e.g., "an empty TCP view with active SSU2 sessions is normal") should move
*into* the UI as contextual help next to the data it explains. Experts get
the JSON API (already exists) and raw log links; newcomers get the
plain-language diagnosis pattern already proven for `not-serving`.

## 4. Analysis and data plan

### Candidate measures, ranked by observability (verified sources)

| Measure | Source today | Effort to surface |
|---|---|---|
| Peers (known/active), bandwidth, uptime, version, net status | I2PControl — **works today** | already shown |
| Tunnels in/out/participating | I2PControl (go-i2p) / webconsole scrape (i2pd) — **works today** | already shown |
| Transport sessions (NTCP2/SSU2, per-peer bytes) | webconsole `?page=transports` — **collected, only used for topology** | low — it's already parsed in [collector.go:462-471](./lib/monitor/dashboard/collector.go:462-471) |
| Per-tunnel detail (gateway, destination, length) | webconsole `?page=tunnels` HTML — **partially parsed (counts only)** | low-medium — extend the existing parser |
| Tunnel build success/failure, handshake events | router **logs** — captured to files, scrubbed, **not parsed** | medium — structured log parsing |
| RTT / latency / delivery success | **not collected anywhere** | high — needs active probing or upstream support |
| Fast/high-capacity peers | **no source in i2pd 2.56** | stays `not served` |

### Data pipeline & retention

- **Phase 1 stays in-memory** but grows the ring: make `HistorySamples` /
  interval configurable (flag), e.g. 720 samples @ 5 s = 1 h.
- **Phase 2 adds append-only persistence**: JSONL per session in
  `logs/sessions/<timestamp>/` (no database dependency — keeps the zero-deps
  property; SQLite is the alternative if queries get complex). Aggregation
  (1-min rollups) computed at write time.
- **Sampling/retention policy:** raw 5 s samples for the session, rollups
  kept indefinitely (tiny), raw pruned by count. State this in the UI footer
  ("data covers X, resolution Y").

### Uncertainty representation (the repo already does this well — keep and generalize)

- `null` ≠ 0; absent fields excluded from network sums
  ([poller.go:108-127](./lib/monitor/web/poller.go:108-127)).
- Edges labeled `observed` vs `inferred` with match strategy
  (`hash`/`ip`/`netdb`/`external`).
- Generalize into a **provenance field on every measurement**:
  `source: i2pcontrol | webconsole | log | probe`, rendered as a tooltip. A
  scraped value and a control-protocol value are not equally trustworthy;
  say so.
- Webconsole scraping is best-effort and timing-sensitive (empty before
  bootstrap — noted in audit §4.5); mark those series with a distinct visual
  treatment when the scrape failed vs when the value is genuinely zero.

### Privacy/security

- I2PControl password handling is already strong (env → gitignored 0600 file
  → generated; never logged; scrubbed;
  [dashboard.go:177-234](./lib/monitor/dashboard/dashboard.go:177-234)).
  Preserve this invariant in any new endpoint (e.g., log viewing must route
  through the scrubber, never raw `docker logs`).
- Dashboard binds 127.0.0.1 by default — keep; if ever exposed, the
  cert-pinning pattern and auth classification already exist.
- Testnet data is synthetic (netid 5), so privacy risk is low; the risk is
  **credential leakage into new surfaces** (persisted JSONL, exported CSV).

## 5. Phased roadmap

### Phase 0 — Foundations & safety net *(~1 week, essential)* — ✅ DONE

**Goals:** stop regressions before building on the dashboard.

- Add GitHub Actions CI (`go build`, `go vet`, `gofmt`,
  `go test -race ./lib/monitor/...`) — there is none today.
- Add a regression test for the B-1 reappear path (audit explicitly flagged:
  `TestPollerPicksUpNewAndRemovedRouters` never re-adds the router,
  [poller_test.go:202-237](./lib/monitor/web/poller_test.go:202-237)).
- Fix the 6 doc/code mismatches listed in audit §4 (stale claims about
  webconsole JS, chart counts, stop/recover).

**Acceptance:** CI green on `experimental`; docs match code.
**Dependencies:** none. **Risks:** none material.

**Completed:** CI added (`.github/workflows/ci.yml`: build, vet, gofmt,
`go test ./...`, `go test -race ./lib/monitor/...`); the B-1 reappear path is
covered by `TestPollerRepolledAfterReappearingUnchanged`
([poller_test.go](./lib/monitor/web/poller_test.go)); the six audit §4
doc/code mismatches are reconciled in README.md and
`docs/monitoring-{discovery,verification}.md`.

### Phase 1 — Deeper data from sources already in hand *(~2-3 weeks, essential)*

**Goals:** show what's already being collected but not displayed.

- Surface transport sessions as a first-class table/series (data already
  parsed for topology).
- Extend the tunnels-page parser from counts to per-tunnel rows; new
  `/tunnels` view.
- Parse captured router logs into a structured **event stream** (tunnel build
  failures, handshake rejections, state transitions — the exact lines
  FINDINGS.md quotes by hand today); show as a timeline on `/` and per-router.
- Make poll interval + history length configurable flags.

**Deliverables:** `/tunnels`, event timeline, transport table, flags.
**Dependencies:** none external.
**Risks:** webconsole HTML format drifts between i2pd versions → pin the
tested version, fail loudly with `not served` semantics (pattern exists).
**Acceptance:** a live 4-router run shows tunnel rows, NTCP2/SSU2 sessions,
and a tunnel-failure event appearing within one poll interval of the log
line.

**Completed:** transport sessions are cached in `TopologyService` and served
as a first-class table at `/transports` (+ `/api/transports`); the tunnels
parser now yields per-tunnel rows (`ParseTunnelRows`) shown at `/tunnels`
(+ `/api/tunnels`) via a background refresher; captured router logs are
parsed into a structured event stream (`lib/monitor/web/events.go`, i2pd and
go-i2p log formats) rendered as a timeline on `/` and per-router pages;
`-poll-interval` and `-history-samples` are validated CLI flags. Covered by
`lib/monitor/web/phase1_test.go`.

### Phase 2 — Persistence & time travel *(~2-3 weeks, essential)*

**Goals:** answer "what happened over the last hour / across this experiment."

- JSONL session recording (samples + events + topology snapshots) under
  `logs/sessions/`; load-on-start so the dashboard survives restarts.
- Time-range selector on charts; CSV export; `/api/history` endpoint.
- Run metadata (go-i2p image SHA, i2pd version, router counts) recorded per
  session — this is what makes FINDINGS.md-style reports semi-automatic.

**Dependencies:** Phase 1.
**Risks:** scope creep toward "real TSDB" — resist; JSONL+rollups is enough
for a testnet.
**Acceptance:** restart the CLI mid-run; charts continue across the gap with
a visible gap marker.

**Completed:** JSONL session recording is implemented
(`lib/monitor/web/recorder.go`): every sample, network aggregate, log event
and topology snapshot is appended to `logs/sessions/<session-id>.jsonl`,
and `Poller.AttachRecorder` loads a previous run's records back into the
in-memory ring so the charts continue across a restart (the file keeps the
full history; the ring keeps the newest `history-samples`). The `/history`
page replays a recorded session with a time-range selector (presets plus
`?from=`/`?to=` custom windows) and `/history.csv` exports any series as
CSV. Run metadata (go-i2p/i2pd image digests, router counts) is recorded
per session via the `meta` record; `-session-id` resumes a specific
session. Covered by `lib/monitor/web/phase2_test.go`.

### Phase 3 — Scenarios & comparisons *(~3-4 weeks, high-value, partly optional)*

- Scripted scenario runner (non-interactive CLI commands already exist — add
  a `-script` mode or `run <file>`): e.g. "start 3 i2pd + 1 go-i2p, sync,
  pause router-2 for 60 s, resume, stop".
- Scenario presets mirroring FINDINGS.md tests (SSU2 interop probe,
  tunnel-build probe, churn).
- Compare two recorded sessions (before/after a go-i2p commit) — diff view of
  key series.

**Dependencies:** Phase 2.
**Risks:** scenario flakiness (bootstrap races are documented in README) —
report timing honestly rather than retrying silently.

**Completed:** the scripted scenario runner exists (`scenario.go`,
`scenario_routers.go`): `-script <file>` runs a scenario non-interactively
and the `run <file>` CLI command does the same from the interactive loop.
Scenario files are plain text — one CLI command per line, `#` comments —
using the existing lifecycle commands (`start`, `add`, `sync`, `peers`,
`verify_netdb`, `stop`) plus scenario primitives `sleep`, `pause`/`resume`
(docker pause/unpause for churn), `restart`, `echo` and `require_peers`
(a bootstrap gate that polls I2PControl and fails the run with the observed
counts instead of retrying silently). Every step logs its wall-clock
duration; the first failing step aborts. Presets mirroring the FINDINGS.md
tests live under `scenarios/` (`mixed-churn.txt`, `interop-probe.txt`,
`churn.txt`). Session comparison is implemented in
`lib/monitor/web/compare.go`: `/compare?a=<old>&b=<new>` overlays the two
sessions' key network series aligned by each session's own start time and
prints a min/mean/max diff table (Δ of means); `/api/compare` serves the
same data as JSON. Covered by `scenario_test.go` and
`lib/monitor/web/phase3_test.go`.

### Phase 4 — Scale & breadth *(~4+ weeks, optional/enhancement)* — ✅ DONE

- Wire the i2p-java node (dockerfile exists, TODO open) → three-implementation
  topology.
- Topology at 10-30 routers: raise/parameterize the inferred-edge cap,
  consider force layout, validate poller timing (audit tested at 4).
- Active latency/probe measurement (new mechanism — possibly a lightweight
  I2P client inside the netnet sending through tunnels; this is the only way
  to get end-to-end delivery data).

**Dependencies:** upstream go-i2p fixes (SSU2 B2) gate how meaningful
multi-impl views are; router.info publishing is now done (go-i2p writes and
publishes its RI, accepted by i2pd). **Verify with maintainers** how
much upstream roadmap exists.

**Completed:**
- **i2p-java wired into the shared-netDb path and the topology collector.**
  `lib/i2pjava/sync.go` adds `SyncNetDbToShared`/`SyncSharedToNetDb` (the Java
  router keeps the same `r<X>/routerInfo-<hash>.dat` layout as i2pd/go-i2p, so
  it is a straight copy against the `/shared` volume the container already
  mounts); `syncShared`/`syncNetDb` in [main.go](./main.go) now branch on the
  `i2pjava` router type and restart Java routers after a sync (Java reads its
  netDb at startup, like i2pd). The topology collector resolves the Java
  router.info and netDb paths per implementation, so a Java node contributes
  its ident hash and netDb membership — a three-implementation graph.
- **Inferred-edge cap parameterized.** `topology.BuildInput.MaxInferredPerRouter`
  replaces the hardcoded cap (default `DefaultMaxInferredPerRouter` = 20),
  threaded through `TopologyService.SetMaxInferred` and exposed as the
  `-topology-inferred-cap` flag, so a 10-30 router roster can show full netDb
  adjacency instead of a 20-edge sample. Covered by
  `TestInferredCapIsParameterized`.
- **Opt-in force-directed layout.** `-topology-force-layout` selects
  `layoutForce` (deterministic, seeded from the connectivity ring, observed
  edges attract harder than inferred) instead of the ring; connected clusters
  pull together, which is more legible once the inferred cap is raised. The
  ring stays the default (stable, deterministic). Covered by
  `lib/monitor/web/phase4_test.go`.
- **Active latency probe.** Every `Client.Poll` now measures the I2PControl
  RouterInfo round-trip (`Sample.LatencyMs`) — a fresh active probe each poll,
  the only end-to-end timing available without an I2P client inside the netnet.
  It is surfaced as a sortable column on `/`, a field + history column on the
  router page, a "Control latency (probe)" chart, and `latency_ms` in
  `/api/status`. Honest about what it measures (control-plane RTT, not tunnel
  delivery). Covered by `TestPollRecordsLatency`.
- **Poller timing at scale** is held by the existing design rather than a new
  mechanism: each router is polled in its own goroutine, cycles never wait for
  stragglers, and an in-flight router is skipped rather than blocking, so the
  poll cycle stays under the interval regardless of roster size (the audit's
  4-router finding generalizes; the all-but-one-timeout model is unchanged).

**Essential vs optional:** Phases 0-2 are essential to the stated target;
Phase 3 is the bridge from "dashboard" to "analysis tool"; Phase 4 items are
enhancements.

## 6. Technical recommendations

**Keep the current architecture — it is the right fit.** Stdlib-only
server-rendered HTML + SVG, in-process with the CLI, zero external services,
is a differentiator (works offline, no build step, auditable). Do not rewrite
in React/Grafana.

- **Frontend:** stay `html/template` + server-rendered SVG. Add progressive
  enhancement only where interaction demands it (time-range = query params,
  no JS needed; topology tooltips = `<title>` in SVG). If Phase 3 comparisons
  demand more interactivity, introduce a *single* vendored ES module — no
  framework, no CDN (preserves the offline property the audit verified).
- **Backend/API:** the existing JSON API (`/api/status`, `/api/topology`) is
  the contract; add `/api/history?from=&to=`, `/api/events`, `/api/tunnels`.
  Keep `net/http` mux (Go 1.26 — method+pattern routing is available and
  worth adopting for cleaner routes).
- **Storage:** append-only JSONL per session + in-memory ring for live views.
  SQLite only if/when cross-session query needs exceed what JSONL scanning
  handles. No external DB.
- **Data pipeline:** the poller already separates *collect* (I2PControl +
  `EnrichFunc` webconsole scraping) from *store* — persistence slots in as a
  subscriber to `Poller` snapshots; log-event parsing is a new reader over
  the existing `logs.go` tail with the scrubber applied *before* parsing.
- **Testing:** extend the existing pattern (mock I2PControl servers,
  geometry-follows-data chart tests) to the new views; add golden-file tests
  for log-event parsing using the actual `logs/*.log` fixtures in the repo.
  Add orchestration-package tests (config generation is currently untested
  and is where recent commits keep landing fixes).
- **Deployment:** unchanged — one binary. Add `-record` / `-replay` flags
  rather than any service.
- **Observability of the tool itself:** `/healthz` exists; add poll-cycle
  duration + scrape-failure counters to `/api/status` so the dashboard's own
  blind spots are visible.

**Tradeoff summary:** server-rendered simplicity caps interactivity (no live
drag, no streaming updates without meta-refresh tricks) — acceptable for an
analysis tool where correctness and shareable URLs matter more than
app-feel. The webconsole-scraping dependency is the most fragile link; every
scrape-based series must carry provenance and fail-loud semantics.

## 7. Validation plan

- **Usability (cheap, start now):** 3-5 walkthrough sessions with go-i2p
  contributors (the two people active on the repo + any upstream
  contributors). Task: "find why tunnels didn't build in this run" — measure
  time-to-answer with the UI vs today's `grep logs/`. *(No user research
  exists in the repo; this is the first thing to do.)*
- **Representative scenarios (acceptance harness):** the FINDINGS.md cases —
  (a) caps-filter regression: event timeline must show
  `Skipping peer ineligible` within one interval; (b) SSU2 handshake timeout:
  must appear as a per-router failure event, not just log noise; (c)
  `docker pause`/`stop`/`start` churn: state transitions and topology
  demotions must match the audit's verified expectations.
- **Performance targets:** poll cycle < interval at 10 routers (all-but-one-
  timeout model already guarantees straggler isolation); page render < 500 ms
  at 720 samples; memory < 100 MB at 30 routers × 720 samples.
- **Measures of success:** % of FINDINGS.md-style evidence gatherable from
  the UI without leaving it; time-to-first-diagnosis for a new user; number
  of defect reports citing exported UI data; CI catching dashboard
  regressions.

## First three implementation steps

1. **CI + the B-1 reappear regression test** — ~1 day each, zero risk,
   protects everything downstream. (CI is absent; the test gap is explicitly
   named in the audit.)
2. **Transport-session + per-tunnel views from the already-parsed webconsole
   data** — highest data-value-per-line-changed in the repo; the parsing
   exists
   ([collector.go:462-471, 559](./lib/monitor/dashboard/collector.go:462-471)),
   only the presentation is missing.
3. **Log→event pipeline + timeline strip on `/`** — turns the tool's richest
   evidence source (scrubbed logs) into UI data and directly serves the
   primary user's actual job (defect triage), replacing the manual
   log-reading that FINDINGS.md documents.

**Before implementing, verify with maintainers:** (a) whether the audience is
only go-i2p devs or broader; (b) upstream go-i2p roadmap for I2PControl
properties and router.info publishing (gates Phases 3-4); (c) whether
cross-run comparison or single-session depth matters more — that decides
Phase 2's schema.
