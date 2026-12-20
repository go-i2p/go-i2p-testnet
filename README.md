# go-i2p-testnet

Orchestrates an isolated I2P testnet of Docker containers so go-i2p's netDb
behavior can be debugged against other router implementations (i2pd) without
live-network noise. Routers run on an internal-only bridge network
(172.28.0.0/16) with netid 5, so nothing reaches or reseeds from the real I2P
network.

## Prerequisites

- Docker (daemon running)
- Go >= 1.23 (for the testnet tool itself; the go-i2p node image compiles
  go-i2p from upstream master inside Docker with its own Go toolchain)

## Quick start

```shell
make build
./bin/go-i2p-testnet
```

Then, inside the CLI:

```
build                # build the go-i2p-node and i2pd-node docker images (one-time)
start                # create the isolated network and shared volume
add i2pd_router      # repeat for as many i2pd nodes as you want (majority)
add i2pd_router
add i2pd_router
add goi2p_router     # the go-i2p node under test
logs router-i2pd-1   # confirm i2pd started cleanly (Enter stops streaming)
sync                 # wait ~10-15s after add so routers have written router.info
verify_netdb         # RouterInfo counts per router + shared volume
peers                # established sessions between routers (proof they talk)
logs all             # correlate all routers' logs side-by-side
stop                 # tear everything down
```

## Commands

| Command | Description |
|---|---|
| `start` / `stop` | Create/destroy the testnet (network, shared volume, all routers); `start` also boots the status dashboard. `start` refuses to run if leftover network/volumes/containers from a prior run exist (Docker would silently reuse them); remove them with `docker rm -f`/`docker volume rm`/`docker network rm` first |
| `dashboard` | Show the dashboard URL / start it if it was disabled |
| `status` | List router containers |
| `usage` | Memory/CPU usage per router |
| `build` / `rebuild` / `remove_images` | Manage the node docker images |
| `add goi2p_router\|i2pd_router\|i2pjava_router [on\|off]` | Add a router node (config generated per node); optional floodfill mode (see below) |
| `sync` | Full netDb sync: publish every router's netDb to the shared volume, then distribute it to every router |
| `sync_shared` | Publish-only half of `sync` |
| `sync_netdb` | Distribute-only half of `sync` |
| `verify_netdb` | Show RouterInfo counts per router and in the shared volume |
| `peers` | Show established transport sessions between routers and per-router traffic counters |
| `logs all\|<router-name>` | Stream router logs live with colored per-router prefixes |
| `run <scenario-file>` | Run a scripted scenario non-interactively (also `-script <file>`); presets under `scenarios/` |
| `exit` | Cleanup and quit |

## Scenario scripts

A scenario file is plain text: one CLI command per line, `#` comments, run
with `run <file>` or `go-i2p-testnet -script <file>`. Besides the commands
above it supports `sleep <duration>`, `pause <router>` / `resume <router>`
(docker pause/unpause — the churn primitive), `restart <router>`, `echo`
and `require_peers <n>` (fails the run unless every router reports at least
`n` active peers, polling until a deadline — honest failure, no silent
retries). Every step logs its wall-clock duration. Presets mirroring the
FINDINGS.md tests: `scenarios/mixed-churn.txt` (3 i2pd + 1 go-i2p, sync,
pause/resume churn), `scenarios/interop-probe.txt` (SSU2/tunnel-build
probe), `scenarios/churn.txt` (repeated restarts). Recorded sessions can be
compared before/after a change at the dashboard's `/compare` page (or
`/api/compare?a=<old>&b=<new>`), which overlays key series aligned by each
session's start time.

## Floodfill role

Every supported implementation (i2pd, go-i2p, Java I2P) can run as a
floodfill or a regular router. The role is chosen per node on the `add`
command:

```
add i2pd_router on      # floodfill
add i2pd_router off     # regular router
add i2pd_router         # default (see below)
```

An explicit `on`/`off` (also `true/false`, `yes/no`, `1/0`, `floodfill`/
`nonfloodfill`) always wins. With no token, the global default comes from the
`TESTNET_FLOODFILL` environment variable; when that is unset or unrecognised
the default is **off** (regular router). This is a change from earlier builds,
which hard-coded every i2pd router as a floodfill.

What "on" writes per implementation:
- **i2pd**: `floodfill=true` in `i2pd.conf` (advertises the `f` capability and
  serves DatabaseStore lookups).
- **go-i2p**: `--netdb.floodfill-enabled` (authoritative) plus
  `netdb.floodfill_enabled` in the config file.
- **Java I2P**: the floodfill-permitting flag set (`router.dynamic=false`,
  `router.updateable=false`, `router.updateDisabled=false`, `router.hidden=false`,
  high `router.bandwidth`). Java additionally gates the advertised `f` cap on
  *measured* bandwidth/reachability at runtime, so a freshly started isolated
  router may not advertise `f` until it has peers; the dashboard shows the
  **configured** mode, which is what this control sets.

The dashboard's per-router table has a **Floodfill** column (configured mode)
that sorts and filters like the others.

> Java I2P nodes are included for floodfill-configuration coverage across every
> supported implementation. Java netDb sync **is** wired into the shared-volume
> `sync` commands: a Java node's netDb is exported to and imported from the
> shared volume like i2pd's and go-i2p's (Java reads its netDb at startup, so
> `sync` restarts it to load the freshly synced RouterInfos). A Java node
> bootstraps from its own reseed/seed files; the shared-netDb path then lets it
> learn and publish peers across the testnet.

## Log monitoring

Every router's docker logs are captured automatically from the moment the node
is added:

- **Files**: written continuously to `./logs/<router-name>.log` (with docker
  timestamps), truncated at the start of each session. These survive
  `stop`/`exit`, so `grep`, `lnav`, or `diff` work for offline correlation.
- **Live**: `logs all` interleaves every router's output with a colored
  `[router-name]` prefix for side-by-side correlation; `logs router-i2pd-2`
  follows a single router. Press Enter to stop streaming.

## Verifying that routers talk to each other

`peers` is the ground truth. For each router it shows i2pd's own transport
session table (NTCP2 and SSU2, with per-session sent/received bytes), any
established inter-router TCP connections, and the container's interface byte
counters:

```
router-i2pd-1 (172.28.0.2) rx=708250 bytes, tx=673830 bytes
  SSU2 session -> router-i2pd-2 (172.28.0.3:4567) sent=411894 recv=465166 bytes
  SSU2 session -> router-i2pd-3 (172.28.0.4:4567) sent=273642 recv=248266 bytes
```

Notes on interpreting it:
- i2pd tends to prefer SSU2 (UDP) between peers, so an empty TCP view with
  active SSU2 sessions is normal and healthy.
- go-i2p has no webconsole, so its sessions only appear in the TCP view; its
  connection *attempts* show up in the other routers' logs (`logs all`).
- The i2pd webconsole is also available inside each container:
  `docker exec router-i2pd-1 wget -qO- "http://127.0.0.1:7070/?page=transports"`.

## netDb synchronization

Each router container mounts the shared volume at `/shared`. `sync` publishes
each router's RouterInfo/netDb entries into `/shared/netDb` (i2pd layout,
`r<X>/routerInfo-<hash>.dat`), then copies the merged netDb into every
router's own netDb directory (`/var/lib/i2pd/netDb` for i2pd,
`~/.go-i2p/config/netDb` for go-i2p).

`sync` finishes by restarting the i2pd routers: i2pd only reads its netDb from
disk at startup, so without the restart the synced RouterInfos would sit on
disk unloaded (`Routers: 1` in the webconsole). Router identity lives on the
per-router volume, so restarts don't invalidate published RouterInfos.

Notes:
- The go-i2p router now **writes its own `router.info`** and publishes its
  RouterInfo to peers over the live session. It also publishes its netDb
  entries into the shared volume via its `/root/.i2pd` mount (the shared
  volume is bind-mounted into go-i2p containers at **both** `/shared` and
  `/root/.i2pd` — the same filesystem), so the shared volume's count is
  **not** simply the number of i2pd routers; it includes go-i2p's entries
  too. Because go-i2p's RI also reaches the i2pd routers over the session,
  each i2pd router's netDb count is *(number of i2pd routers) + 1* — e.g.
  with 4 i2pd routers, `verify_netdb` shows each i2pd router at 5 while the
  shared volume holds more than 4. The earlier note that go-i2p "only
  consumes RouterInfos" is outdated.
- i2pd >= 2.51 is required (the image uses alpine 3.22 / i2pd 2.56): older
  i2pd hardcodes reserved-IP-range rejection when parsing RouterInfos and
  deletes every peer on a private-subnet testnet regardless of
  `reservedrange = false`.

## go-i2p node behavior

The go-i2p node runs with `--bootstrap.type local`, which imports RouterInfos
from known netDb paths instead of clearnet reseed servers; the shared netDb is
bind-mounted at `/root/.i2pd` (one of those search paths) to make that work.
Current go-i2p master **no longer exits when bootstrap finds no RouterInfos**:
it logs `no valid netdb directory found` as a warning and continues operating
with a limited netDb (`bootstrap failed, continuing with limited NetDB ...
target=2`). The container still wraps the binary in a retry loop, but on a
current build that loop is effectively vestigial — the process stays up from
the first launch (no crash-loop), and the RouterInfos arrive over live NTCP2
sessions shortly after the i2pd peers come up. (On an older build that *did*
exit on empty bootstrap, the retry loop was what kept the container alive until
`sync` published the i2pd RouterInfos.)

> **Note for operators:** the shared volume is bind-mounted into go-i2p
> containers at **both** `/shared` and `/root/.i2pd` (the same filesystem).
> This means `verify_netdb` "per-router" counts for go-i2p are actually
> shared-volume counts, which can be surprising if you expect them to reflect
> only what go-i2p has learned or published independently.

Known upstream go-i2p gaps this testnet currently surfaces (the point of the
exercise):
- **Resolved:** go-i2p now publishes a RouterInfo with a real `host=`/`port=`
  via the `router.external_address` knob (set to the container's bridge IP in
  the generated config), which bypasses the public-routability gate that
  otherwise rejected the private IP and produced a caps-only RI (`host=::`).
  i2pd therefore dials go-i2p **inbound** over NTCP2 (observed in `peers` as
  `ESTABLISHED TCP i2pd:<ephemeral> -> go-i2p:<listening-port>` and in the
  dashboard topology as observed i2pd→go-i2p edges). The old "peers cannot dial
  it inbound" gap is closed at the publish layer.
- go-i2p's outbound NTCP2/SSU2 connection attempts toward i2pd are visible in
  the i2pd logs. The network-ID mismatch that previously caused i2pd to reject
  them (`SessionRequest networkID 2 mismatch. Expected 5`) is resolved by
  setting `netdb.net_id: "5"` (CLI `--netdb.net-id 5`) in the generated go-i2p
  config, so go-i2p advertises and accepts netid 5 like the i2pd routers. This
  requires a go-i2p build with `netdb.net_id` support (image rebuilt from
  latest master).

## Verbosity

Logging of the testnet tool itself is controlled with the `DEBUG_TESTNET`
environment variable (`debug`, `warn`, or `error`; unset disables logging).
This is separate from router logs, which are always captured to `./logs/`.

## Status dashboard

`start` also boots a self-contained monitoring dashboard in the same
process (the web/topology/i2pcontrol layers are stdlib only — no external
web server, database, CDN, or frontend framework, no JavaScript; the
orchestration layer uses the Docker SDK; history is in memory). It polls
every router's
I2PControl interface concurrently (5 s interval, ~5 s per-router timeout —
one down router never delays the others) and shows:

- `http://127.0.0.1:8765/` — network totals (peers, tunnels and bandwidth
  summed across routers), charts of those totals over the last 60 samples,
  and a per-router table (version, net status, uptime, tunnels, peers,
  bandwidth) refreshing every 5 seconds. Column headers are links that sort
  the table; sorting by **State** puts trouble on top.
- `http://127.0.0.1:8765/router/<name>` — one router's peer, tunnel and
  bandwidth charts plus its latest sample and the last 60 samples.
- `http://127.0.0.1:8765/topology` — which router is connected to which.
- `http://127.0.0.1:8765/history` — recorded sessions: replay any session's
  charts over a selectable time range, with CSV export (`/history.csv`).
  Sessions are recorded as JSONL under `logs/sessions/` and reloaded on
  start, so the dashboard survives restarts.
- `http://127.0.0.1:8765/api/topology` — the same graph as JSON.
- `http://127.0.0.1:8765/api/status` — JSON snapshot of everything above.
- `http://127.0.0.1:8765/healthz` — 200 while the dashboard runs.

**Router states.** `up` is green. A router whose poll fails goes **amber
(`stale`)** while its last good sample is still recent — the numbers on
screen are real, just ageing — and **red (`down`)** once that data ages past
three poll intervals, or if it never answered at all. Failures are also
classified (`not-serving`, `timeout`, `auth`, `unreachable`, `protocol`) so
"the control endpoint is not listening yet" is visibly different from "the
router is wedged".

**Charts.** Graphs are server-rendered SVG drawn from the samples the poller
actually collected; nothing is plotted that no router reported. A value an
implementation never exposes is labelled `not served by i2pd` rather than
shown as a dash or a zero — i2pd 2.56 does not serve tunnel in/out or
fast/high-capacity peer counts over I2PControl. Tunnel in/out are recovered
from i2pd's own webconsole pages, which are read inside the container over the
Docker API; fast/high-capacity peer counts have no source in this build at all,
so they stay labelled `not served by i2pd`. The live charts cover 60 samples
(5 minutes at the default interval); recorded sessions under
`logs/sessions/` keep the full history and are replayable at `/history`.

**Topology.** The graph is built from what the routers themselves report:
each i2pd router's transport session table (read inside the container via
the Docker API), each router's netDb contents, and each router's own
`router.info` identity, which yields the base64 hash the netDb file names
and session tables use. An edge is **observed** when a live transport
session exists and **inferred** when a router merely stores that peer's
RouterInfo. The page shows the graph's generation time. There is no
hardcoded peer list: peers that match no router in the roster are shown as
external rather than dropped, and a router that cannot be read produces a
warning instead of silently vanishing.

To disable it: `./bin/go-i2p-testnet -no-dashboard`. To run it standalone
against an already-running testnet (routers discovered from the live Docker
topology, nothing hardcoded): `make dashboard` or
`./bin/go-i2p-testnet -dashboard`.

**How routers are polled:** i2pd serves I2PControl (JSON-RPC on port 7650)
over HTTPS with a self-signed certificate it generates into its datadir; the
dashboard reads that certificate through the Docker API and trusts *only* it
(certificate pinning) — verification is never disabled silently. Use
`-insecure-tls` to opt out of pinning explicitly (it prints a loud warning).
go-i2p is configured for plaintext HTTP on the internal-only bridge, with its
own `allow_plaintext_non_loopback` policy opt-in set in the generated config.

**go-i2p is observable once bootstrapped (floor now configurable).** Upstream
go-i2p gates its I2PControl server (and full startup) on a minimum RouterInfo
count. That floor was historically a hardcoded 40 and not configurable, which
left go-i2p `down` with reason `not-serving` on a small testnet. It is now
configurable via `--bootstrap.emergency-reseed-floor`, and the generated go-i2p
config sets it to `2` (with `--bootstrap.low-peer-threshold 1`), so on a small
testnet go-i2p clears the floor, starts I2PControl, and shows `up` on the
dashboard once it has bootstrapped (confirmed live: go-i2p reaches `up`, and a
direct probe of `http://<go-i2p>:7650/` returns a JSON-RPC response). The
dashboard still reports `not-serving` honestly if a router's control endpoint
is not yet listening, and adds a plain-language explanation derived from the
router's own captured log telling you to run `sync` or add routers.

**Password:** all routers share one I2PControl password. The CLI resolves it
in this order: the `GO_I2P_TESTNET_I2PCONTROL_PASSWORD` environment
variable, then the gitignored file `logs/.i2pcontrol-password`, then a
freshly generated random password written to that file (mode 0600). The
dashboard (including standalone mode) reads the same sources. The
well-known default `itoopie` is refused unless you are doing local testing
and set `TESTNET_ALLOW_DEFAULT_I2PCONTROL_PASSWORD=1`. Passwords and auth
tokens are never logged or rendered by this tool: they appear in no page, no
JSON, no CLI output and no captured log line (captured lines are scrubbed).
Routers run at i2pd's `info` log level by default because i2pd prints the
password it authenticates with at `debug`, and raw `docker logs` output is
outside this tool's scrubbing. Set `TESTNET_I2PD_LOGLEVEL=debug` when you
need that detail; the CLI then warns you that the credential will appear in
container logs.

```shell
export GO_I2P_TESTNET_I2PCONTROL_PASSWORD='pick-a-strong-one'
make build && ./bin/go-i2p-testnet   # then: start; add i2pd_router; ...
# open http://127.0.0.1:8765/
```

## TO DO
 - [ ] Port forwarding
 - [ ] Reseed via file
 - [ ] Reseed via node (i2pd)
 - [ ] Reseed via node (i2p java)
 - [x] i2p java router node (startup + config) — the Java node is launched by
       `add i2pjava_router`, and its netDb is now wired into the shared-volume
       `sync`/`sync_shared` path and read by the topology collector (router.info
       identity + netDb membership), so it participates in the three-implementation
       topology. Reseed-via-node is still open (it bootstraps from its own seed files).
 - [x] go-i2p RouterInfo publishing — go-i2p now writes its own `router.info`
       and publishes its RouterInfo to peers over the live session (i2pd
       accepts it: `NetDb: RouterInfo added`). Remaining nuance: `sync_shared`
       does not yet collect go-i2p's RI into the shared volume, so it reaches
       peers only over the session, not via the shared-netDb `sync` path.
 - Metrics
   - [ ] TCP connection with daemon to relay router information
