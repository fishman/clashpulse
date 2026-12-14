# ClashPulse: feature dossier and comparison with Clash Verge Rev

Source material for a blog post. Everything here is grounded in the ClashPulse
repository at commit `fb64f17` (master, 2026-10-24), in the Clash Verge Rev
reference checkout (v2.5.6) under `references/clash-verge-rev`, and in
measurements and end-to-end runs done during development. File references point
at the ClashPulse tree unless marked "CVR". Extract what is useful; nothing here
is final copy.

---

## 1. One-paragraph pitch

ClashPulse is a desktop client for the Mihomo proxy core, written in Go as a
single binary. Its job is narrow: keep a proxy selection trustworthy. It
measures the nodes of your groups on a schedule, switches only when a better
node is proven better, and can now judge nodes by whether real HTTPS downloads
finish rather than by ping alone. Everything that does work (process
lifecycle, probing, subscription refresh, config generation) lives in one
service; the Fyne desktop GUI, the terminal UI, and the CLI are thin clients of
that service over a private local socket. It is event-driven by design: idle
means idle, and a two-minute measurement of the running service showed 0.01 s
of CPU time.

Clash Verge Rev (CVR) is the most popular Mihomo desktop frontend: a Tauri 2 +
React 19 application with a far larger feature surface (profile scripting,
connection and rule views, media-unlock tests, WebDAV backup, themes, 13
languages). ClashPulse is not a clone of it and deliberately omits most of
that surface. The interesting differences are in what happens after you pick
a node: CVR leaves health and switching to Mihomo's own group types and to
the user; ClashPulse adds its own measured, evidence-gated switching.

---

## 2. Architecture at a glance

### ClashPulse

- **One binary, several faces.** `cmd/clashpulse` provides `gui` (default),
  `tui`, `activate <profile.yaml>`, `refresh [subscription|resource [id]]`,
  `download [subscription [id]]` and `version`. Local Linux build is about
  36 MB.
- **One lifecycle owner.** The `app` package is the only code that starts,
  stops, configures, or restarts Mihomo. A per-user state lock (`flock`)
  guarantees one owner per machine; a separate window lock guarantees one GUI
  window. Launching the GUI while a service is already running makes the GUI a
  pure client of it.
- **Mihomo is a child process, never a library.** Started with an explicit
  executable and argv (no shell), stopped with SIGTERM and a 3 s grace so TUN
  routes are cleaned, then killed.
- **Controller on a private socket.** On Unix the Mihomo controller listens on
  a Unix socket inside a 0700 directory (Mihomo creates the socket 0666 and
  does not check the secret on it, so the directory is the access control).
  On Windows it is a random loopback TCP port. A 32-byte random secret is
  generated per start. Non-loopback controller URLs are rejected in code.
- **Directional packages.** `cmd -> app -> core -> mihomo`, plus `monitor`,
  `subscriptions`, `resources`, `filters`, `dns`, `ipc`, `ui`, `tui`,
  `sysproxy`, `tun`, `config`, `localize`. `ui` and `tui` never import the
  process or controller code; they only speak IPC.
- **Dependencies (go.mod):** Go 1.26.6, Fyne v2 (currently a pinned fork via
  `replace` for Wayland fixes), tcell v3 + lipgloss v2 as TUI primitives (no
  Bubble Tea), BurntSushi/toml, fsnotify, urfave/cli v3, go-i18n, beeep for
  notifications, and small libraries from the author's notmutt project
  (`localipc`, `tui`, `xdg`).

### Clash Verge Rev (reference v2.5.6)

- Tauri 2.11 Rust backend + React 19, MUI 9, Vite 8, SWR, Monaco editor
  front end, rendered in the system webview (WebKitGTK on Linux, WebView2 on
  Windows, WKWebView on macOS). CVR `package.json`, `src-tauri/Cargo.toml`.
- Ships `verge-mihomo` and `verge-mihomo-alpha` as sidecar binaries and can
  upgrade the core in-app. For TUN it uses a separately installed privileged
  service (`clash-verge-service`), falling back to the sidecar when the
  service is not installed. CVR `core/manager/lifecycle.rs`, `state.rs`.
- Talks to Mihomo over a local socket / named pipe; the TCP controller
  (`127.0.0.1:9097`, placeholder secret `set-your-secret`) is off unless the
  user enables it for external dashboards. CVR `config/clash.rs`,
  `enhance/mod.rs:645-650`.
- GUI only: no CLI control surface, no TUI. Inputs are the window, tray,
  global hotkeys, and `clash://` deep links.

### Side by side

| | ClashPulse | Clash Verge Rev |
|---|---|---|
| Language / UI stack | Go, Fyne (native GPU canvas), tcell TUI | Rust + React in system webview |
| Processes at runtime | `clashpulse` + `mihomo` | app + webview helper processes + core (+ service for TUN) |
| Mihomo binary | system-installed (preferred on Arch), or explicit path; capability-inspected | bundled sidecars (stable/alpha), in-app upgrade |
| Control surfaces | GUI, TUI, CLI, all over one IPC protocol | GUI, tray, hotkeys, deep links |
| Config format | four strict TOML files, live reload | app YAML + per-profile merge/script chain |
| Own health monitoring | yes (three switch policies) | display-only delay tests |

---

## 3. The headline: measured, evidence-gated automatic switching

### What Mihomo already offers, and what CVR adds

Mihomo has `url-test`, `fallback`, and `load-balance` groups. They work, but
they are blunt: `url-test` picks the lowest last delay within a tolerance on
every interval, from one sample per node.

CVR adds delay testing in the UI: test a node or "check all" in a group (up to
10 in flight, 10 s timeout, results cached 30 minutes; CVR
`src/services/delay.ts`), and an optional "auto delay detection" that, every N
minutes (default 5), re-tests only the currently selected node and refreshes
the number on the home card. It does not switch anything. Beyond Mihomo's
group types, CVR has no switching logic of its own (CVR
`components/home/current-proxy-card.tsx`; no auto-switch found in the code).

### What ClashPulse does

ClashPulse runs its own monitor over Mihomo's `select` groups. Every
measurement goes through Mihomo's controller delay endpoint
(`GET /proxies/<name>/delay`), never a direct request from ClashPulse,
because a direct request would test the wrong network path.

- **Probe everything, move only what you opted into.** All managed `select`
  groups are measured read-only when the monitor is on. A group is switched
  automatically only if it is listed in `automated_groups` (or you use the
  tray's "Auto-select fastest connection", which opts in every managed select
  group in one write). Mihomo's own `url-test`/`fallback` groups are left to
  Mihomo; ClashPulse can only adjust their `interval` and `tolerance`.
- **Windows, not single samples.** Each node keeps its last `window_size`
  probes (default 5). Decisions use the median and a jitter figure (median
  absolute deviation), never one fast sample.
- **Three policies:**
  - **Fastest (`lowest_latency`, default).** Move to a node whose median
    latency is better by at least `min_improvement` (100 ms), with at least
    `min_candidate_samples` (3) successful probes, fewer than `max_failures`
    (2) failures, and a successful latest probe.
  - **Failover (`failover`).** Stay put until the current node fails or
    exceeds `threshold` (800 ms) for `consecutive_bad_samples` (3) rounds in a
    row, or fails `max_failures` of its window. A replacement must be steadier.
  - **Steady stream (`steady_stream`).** Leave a node whose HTTPS downloads
    break (section 4). Under this policy the failover rule stays active as a
    floor, so a dead node still leaves on latency evidence without waiting
    for a download round.
- **Guards that stop flapping.** One switch at a time per group; a 5 minute
  cooldown after a switch; a circuit breaker that refuses to switch when every
  candidate's latest probe failed ("all candidates failed" - usually your own
  uplink is down); and a stale-decision check that drops a decision if the
  group's selection changed meanwhile.
- **Manual always wins.** Selecting a node yourself turns automation off for
  that group and persists the opt-out until you re-enable it.
- **Every switch explains itself.** A switch event carries the exact reason
  ("materially better candidate", "steadier HTTPS downloads", ...), the old
  and new node, and the probe and download samples that justified it. The
  last 16 switches are kept and shown in GUI and TUI.
- **Dial failures trigger early probes.** ClashPulse watches Mihomo's warning
  log for `dial <group>` failures (payloads, i.e. destinations, are discarded
  immediately). After `max_failures` real failures it probes that group early,
  at most once every 15 s. You do not wait a full interval when traffic is
  already failing.
- **Notifications that mean something.** A desktop notification after a
  proven lower-latency switch, and one when every measured node is slower than
  `alert_threshold` (250 ms), re-armed only after recovery.

All of these knobs are visible defaults in `config.toml` and editable in GUI
Settings > Monitor and in the TUI; none is hidden.

---

## 4. Steady stream: judging nodes by whether downloads finish

### The problem

Latency probes answer "how fast does this node answer a tiny request?". A node
can answer a 204 in 20 ms and still reset every long download, stall video, or
drop a call after a few seconds. For streaming, calls, and large transfers,
the question that matters is "does a real download complete?".

### How it works

When `switch_policy = "steady_stream"`:

1. **A private probe path through Mihomo.** The generated config gains a
   hidden `select` group `clashpulse-stream-probe` with `include-all: true`
   (so Mihomo itself resolves static and provider nodes) and a mixed listener
   on `127.0.0.1`, pinned to that group, protected by a random username and
   password generated at start and held only in memory and in the private
   generated file. ClashPulse points the probe group at one node through the
   controller, downloads through the listener, and moves on. The user's
   selection and rules are untouched; ordinary traffic never uses the probe
   path.
2. **A real HTTPS download.** Default `stream_url` is
   `https://speed.cloudflare.com/__down?bytes=262144` (256 KiB), TLS
   verification on. Each pull is classified as `success` (exactly
   `Content-Length` bytes), `reset`, `stall` (no bytes for 5 s), `truncated`,
   `tls`, `timeout` (30 s total), or `error`. A response without
   `Content-Length` is an error because truncation could not be detected.
   Throughput and time to first byte are recorded.
3. **Bounded, serialized rounds.** Every `stream_interval` (default 5 min,
   minimum 4 min) one global round pulls through each automated group's
   selected node plus its 3 fastest healthy alternatives, deduplicated across
   groups and capped at 8 pulls, one at a time. The starting group rotates per
   round so no group's candidates are starved. Built-ins like `DIRECT` and
   nested groups are never pulled.
4. **The rule.** Leave the current node only after 2 of its last 5 downloads
   broke, and only for a node with strictly fewer broken downloads, at least
   3 completed, and a completed latest pull. Ties go to higher median
   throughput, then lower latency.
5. **Budget.** About 12 MB per hour for one automated group, at most 24 MB per
   hour at the cap. Nothing is downloaded unless the policy is selected.

### Engineering details worth a paragraph

- **Capability gate by behavior, not version string.** At inspection,
  ClashPulse runs the selected Mihomo's own `-t` validation on a tiny fixture
  with a pinned, authenticated listener. Only if that passes is
  `pinned-listener` recorded; otherwise selecting `steady_stream` fails with a
  named compatibility error and never silently degrades.
- **Hidden everywhere.** The probe group is stripped from group and proxy
  snapshots, the tray, GUI, TUI, monitor roster, dial-failure watcher, and
  even from Mihomo's `GLOBAL` group member list.
- **Stable bytes, no needless restarts.** The listener port and credential are
  reused across renders, so an unchanged configuration renders identical
  bytes and reloads do not restart Mihomo. The listener is re-derived from the
  generated file actually started, so a rollback never desynchronizes it.
- **Verified against the real thing.** Checked on Mihomo v1.19.31: a pinned
  listener follows the probe group regardless of rules; wrong or missing
  credentials are refused for HTTP and SOCKS; `include-all` covers provider
  nodes; `DIRECT` cannot be selected in the probe group.

### End-to-end run (real Mihomo, real Cloudflare pulls)

Setup: Mihomo v1.19.31, group `main` with two nodes, each a local throwaway
HTTP CONNECT proxy: `clean-node` relays normally, `flaky-node` resets every
tunnel after exactly 64 KiB. `flaky-node` starts selected; `stream_interval`
at the 4 minute minimum.

| Round | flaky-node | clean-node | Group `main` |
|---|---|---|---|
| 18:03:27 | download cut short, 0/1 | completed, 1359 KB/s | stays (one break is not enough) |
| 18:07:27 | cut short, 0/2 | completed, 2/2 | stays (clean has only 2 completions) |
| 18:11:27 | cut short, 0/3 | completed, 3/3 | switches to clean-node, reason "steadier HTTPS downloads", 6 download samples as evidence |

Latency to both nodes was ~20 ms throughout, so a latency-only policy would
never have moved. Proxy logs confirmed every flaky tunnel stopped at
65536 bytes and every clean one relayed the full file. During the run Mihomo
listened only on `127.0.0.1` (mixed port and probe port), the probe listener
refused unauthenticated connections, and shutdown left nothing behind.

---

## 5. Async by construction

The design rule: no user action, IPC request, or UI frame ever waits on the
network, a subprocess, or the filesystem.

- **One service loop.** All runtime state (snapshot, group selections,
  automation flags) is mutated on a single `select` loop in `app/serve.go`.
  Background work happens on owned workers and results are applied back on
  the loop.
- **IPC handlers only enqueue.** Commands go into a 32-slot intent queue; a
  full queue is an immediate error, never a block. The acknowledgement carries
  a server-assigned job ID; clients read the outcome from the snapshot's
  `Jobs` and bounded `FinishedJobs` (last 32), so even a client that missed a
  coalesced event can learn what happened.
- **Coalesced events.** Snapshots to each client, config changes, monitor
  batches, and refresh requests use capacity-1 "keep the newest" channels: a
  slow client or a busy loop sees the latest state, never a growing backlog.
  Stream batches have their own channel so a latency update cannot overwrite a
  pending steady-stream decision.
- **Bounded workers.** Probe rounds use a worker pool of `concurrency` (default
  3, max 64); stream pulls use exactly one worker; subscription and resource
  refresh share one timer-owned scheduler with 2 workers; a separate lane
  keeps a TUN privilege prompt from blocking other work.
- **Every goroutine has an owner, a cancel path, and a wait.** Stopping the
  service cancels in-flight probes, pulls, and downloads.
- **UI discipline.** The Fyne GUI applies snapshots with `fyne.Do` on its own
  thread and never does I/O there. The TUI has its own small command worker
  (queue 8, 8 s timeout) and shows a pending indicator instead of freezing.
- **CLI through the service.** `clashpulse download` and `refresh` hand their
  work to a running service over IPC, wait for each job's outcome, and print
  failures. Without a service they take the state lock and work directly.

---

## 6. The TUI

- `clashpulse tui` connects to the running service; it is a client, never a
  second owner, and reports clearly when no service is running.
- Six tabs mirror the GUI: Overview, Proxies, Subscriptions, Filter Lists,
  Data Resources, Settings. Overlays for help (`?`, `F1` in editors) and the
  session activity log (`~`).
- **Keybindings are data.** `tui/keys.toml` declares every binding per context
  (global, overview, proxies, subscriptions, filters, resources, settings,
  form, dialog, log, help). The loader rejects unknown contexts and actions;
  the help screen and key hints are generated from the same table, so help
  cannot drift from behavior. Every action has a default binding.
- **Same features as the GUI.** Monitor policy (cycle with `y`), stream URL and
  interval (`O`, `I`), proxy mode (`R`), mixed port, system proxy, TUN, DNS
  routes, subscriptions, resources, filters. The project rule is that no
  setting exists only in one client.
- **Event-driven rendering.** No refresh ticker; the TUI redraws on snapshot
  events, keeps cursor and modal state across unrelated updates, and caches
  rendered rows. A test asserts that an unrelated job event on a 300-proxy
  list allocates no more than 100 objects.
- **Built on primitives.** tcell + lipgloss as renderers, with the state-machine
  and keymap lessons of the notmutt mail client; no Bubble Tea.
- Use cases: headless boxes, SSH sessions, tiling-WM users, and anyone who
  wants to control the proxy without a GUI process.

CVR has no equivalent.

---

## 7. Low CPU, measured

### Design rules (from AGENTS.md, enforced in code)

- No busy loops, no polling while idle, no unconditional redraw timers, no
  goroutine per item.
- The monitor scheduler owns one `time.Timer` armed to the next deadline
  (latency round or stream round) and stops it when nothing is due.
- Subscription and resource refresh share one timer-owned scheduler that
  sleeps until the next due item.
- Configuration changes arrive through an fsnotify watch of the config
  directory (not polling), debounced 50 ms; an unchanged reload does nothing.
- Snapshots are pushed, not pulled; unchanged state causes no re-render, no
  re-sort, no file write. A `304 Not Modified` refresh writes nothing and does
  not restart Mihomo. The tray menu is rebuilt only when its state signature
  changes.

### Measurement

Machine: the development VM (QEMU virtual CPU, Linux 7.0). Headless service
via `clashpulse activate` with a two-node profile, monitor on with the default
Fastest policy (one probe round per minute), one automated group. Measured
from `/proc/<pid>/stat` after a 20 s warm-up.

| Metric | ClashPulse service | Mihomo child |
|---|---|---|
| CPU time over 120 s | 0.01 s (about 0.008% of one core) | 0.02 s (about 0.017%) |
| Resident memory | 29.2 MiB | 42.0 MiB |
| OS threads | 13 | - |
| Context switches over 60 s, all threads | 180 (about 3/s), including one probe round | - |

Caveats to state in the post: the CPU clock resolution is 10 ms, so the CPU
figures are at the limit of what this method can show; this was the headless
service without the Fyne window (the GUI process was not measured here); CVR
was not measured on the same machine, so no head-to-head number exists yet.

### How CVR approaches the same problem

CVR's front end is a web app that keeps live WebSocket streams to Mihomo for
traffic (throttled to 200 ms), memory (500 ms), logs, and connections (500 ms),
plus periodic queries (proxy view every 15 s while visible, system state every
30 s and a 3 s query, a 5 s ticker on connection times). It pauses the traffic
graph when the window is unfocused. Its main answer to idle cost is
"lightweight mode", which destroys the webview window entirely after a
configurable time (default 10 minutes after close) so its timers and sockets go
away (CVR `module/lightweight.rs`, `hooks/use-*-data.ts`). That is a
reasonable design for a dashboard-style app; ClashPulse instead avoids the
periodic work in the first place and has no dashboard streams to pause.

A fair head-to-head for the post would measure both apps on the same machine:
idle with window open, window closed / lightweight, and during a probe round.

---

## 8. Subscriptions done carefully

- HTTPS by default; HTTP and invalid TLS are per-subscription opt-ins, never
  global. URL userinfo rejected.
- At most 5 redirects, each re-validated; conditional validators and custom
  User-Agent are sent only to the original origin.
- Size caps (10 MiB default profile, 32 MiB absolute), bounded reads, timeouts
  (30 s default).
- Conditional refresh with ETag/Last-Modified; a 304 is a successful unchanged
  refresh with no writes and no restart. Identical bodies are detected by hash.
- **The last good snapshot is never replaced by a bad one.** A failed fetch,
  parse, or validation keeps it; a profile with no proxies and no providers
  (how many providers answer an expired account) is rejected.
- Refresh and activation are separate: refresh validates and stores; only an
  explicit activation renders, validates with `mihomo -t`, and applies.
- **Explicit download route, no silent fallthrough.** `auto` (default): through
  the running Mihomo; while Mihomo is stopped, terminal commands honor
  `http_proxy`/`https_proxy`/`no_proxy` and the service connects directly.
  Also `direct`, `system_proxy`, `mihomo_proxy`. The route is chosen before
  the request, never as a retry.
- Traffic and expiry from `Subscription-Userinfo` are shown as optional
  metadata; a bad header never rejects a profile.
- One timer-owned refresh scheduler with jitter and a small worker pool.

CVR differences: profile auto-update interval floor of 24 h with a warning
below; default timeout 20 s; an update fallback chain that tries direct, then
through the Clash proxy, then through the system proxy; deep-link and QR
import; per-profile User-Agent; usage metadata display. CVR also offers a
profile enhancement pipeline ClashPulse does not have (section 12).

---

## 9. Transactional configuration and strict TOML

- **Four shallow files** in the config directory: `config.toml` (app, Mihomo,
  monitor, DNS, TUN, system proxy), `subscriptions.toml`, `resources.toml`,
  `filters.toml`. Seeded with annotated examples on first start.
- **Strict decode.** Unknown keys, invalid enums, out-of-range values,
  duplicate IDs, malformed URLs, and dangling cross-file references are
  rejected with file and key named.
- **Live reload, all or nothing.** The directory is watched; a burst of
  editor saves is debounced; the full file set is parsed and validated in the
  background. Any error keeps the previous configuration running and shows the
  error in GUI and TUI.
- **Generated config is a transaction.** Render to a private temp file,
  validate with the selected Mihomo's own `-t`, atomically replace, restart;
  on any failure restore the previous binary, config, resources, system proxy
  state, and group selections.
- **Live mode switch.** Rule / Global / Direct switches through
  `PATCH /configs` without restarting Mihomo, so open connections survive;
  the generated file is updated in the same step.
- **Override report.** "Generated config changes" lists which managed keys
  ClashPulse added, replaced, or removed relative to your profile, with a
  fixed reason and no values.

---

## 10. Data resources, filters, and DNS routing

- One typed registry for GeoIP, GeoSite, Country.mmdb, and rule-set/rule-provider
  files: source, format, interval, optional SHA-256 pin, last result.
- Downloads are staged, validated against the complete generated config, and
  promoted with a journaled, fsync'd, crash-recoverable transaction; a bad
  download never replaces the last good file; symlinks and path traversal are
  rejected.
- Filter lists are declarative references to registry resources; ClashPulse
  generates deterministic provider names and `RULE-SET` rules.
- DNS routing as data: resolver sets and routes (domain suffix, GeoSite, or a
  managed rule-set) render a deterministic `nameserver-policy`. The DNS
  listener must be loopback; loops back to it are rejected; an optional
  external DNSCrypt endpoint is probed with a real query before the policy is
  applied, and an unavailable endpoint fails the change instead of silently
  using another resolver.
- Nothing China-specific is enabled silently; the `cn` list is downloaded but
  not routed until configured.

---

## 11. Security and privacy posture

- Loopback only: controller (socket or loopback port), mixed port
  (`bind-address 127.0.0.1`, `allow-lan false` forced), DNS listener, and the
  authenticated stream-probe listener.
- Secrets (controller secret, probe credentials) never in logs, snapshots, or
  IPC. Subscription URLs only in authenticated local edit requests, never in
  snapshots, events, or logs.
- **Node names are treated as data, not copy.** A provider's node name can
  contain the provider's domain, and a published domain is a blocked domain.
  Over IPC nodes are opaque SHA-256 IDs; display labels mask anything that
  looks like a host as `[redacted]`, and odd names fall back to "Proxy N".
- IPC is a Unix socket in an exact-0700 directory with peer credential checks,
  or a Windows named pipe restricted to the user's SID. No TCP.
- Private state: 0700 directories, 0600 files, atomic writes.
- No telemetry, no crash upload, no cloud backend, no automatic updates.
- No shell interpolation anywhere: Mihomo, `gsettings`, `networksetup`,
  `pkexec` are run with explicit argv.

CVR is also careful here (local-socket controller, TCP controller off by
default, encrypted WebDAV credentials), so this is a difference of emphasis,
mostly the node-name masking and the absence of any network-facing helper.

---

## 12. Platform features

- **System proxy, owned not borrowed.** Enabling writes the desktop proxy
  settings; disabling resets them; a failed apply resets only what ClashPulse
  wrote. It never captures and replays your previous settings. Applied only
  after Mihomo's listener accepts connections. Linux support is GNOME
  `gsettings`; macOS `networksetup`; Windows registry + WinINet.
- **TUN on Linux without a standing service.** ClashPulse keeps a private copy
  of the Mihomo binary and grants it `cap_net_admin` once through a single
  `pkexec setcap` prompt; automatic starts never prompt again. Stacks
  gvisor/mixed/system, DNS modes, a fixed `clashpulse0` device, and a check
  that Mihomo actually enabled TUN. macOS/Windows TUN is not supported.
- **Tray.** Status line, Profiles, Proxies (per group: automatic switching
  toggle and members with latency), Proxy mode, Service start/stop, System
  Proxy, TUN, "Auto-select fastest connection", Show, Quit. Sections never
  disappear; they disable when the service is unreachable.
- **GUI.** Overview, Proxies, Subscriptions, Filter Lists, Data Resources,
  Settings; follows system light/dark; virtualized lists. The header shows
  whether the proxy is actually on (stopped, on via system proxy and/or TUN,
  requested but not applied, or off) rather than an IPC status.
- **Languages.** English and Simplified Chinese (embedded catalogs; machine
  IDs, node names, and URLs are never translated).
- **Builds.** CI builds and tests Linux, macOS, and Windows natively; artifacts
  are unsigned.

---

## 13. Feature comparison table

| Area | ClashPulse | Clash Verge Rev v2.5.6 |
|---|---|---|
| Automatic node switching beyond Mihomo groups | Yes: Fastest, Failover, Steady stream; opt-in per group | No (Mihomo url-test/fallback/load-balance only) |
| Delay testing | Scheduled, windowed (median + jitter), through controller | Manual and per-group, max 10 parallel; optional periodic re-test of the current node (display only) |
| Real-download health check | Yes (steady stream, 256 KiB HTTPS, reset/stall/truncation detection) | No |
| Switch evidence and history | Reason + samples, last 16 switches | No |
| Early probe on real dial failures | Yes (Mihomo log watch, 15 s spacing) | No |
| TUI | Yes, full feature parity | No |
| CLI | `activate`, `refresh`, `download`, through running service | No |
| UI tech | Fyne native canvas, single binary | Tauri + React in system webview |
| Idle strategy | Event-driven, no polling | WebSocket streams + periodic queries; lightweight mode drops the webview |
| Config | Strict split TOML, live reload, file+key errors | App YAML; profile merge/script/sequence enhancement |
| Config scripting | None by design | YAML merge, JavaScript (embedded Boa engine), prepend/append/delete files, built-in scripts |
| Profile editor | Field editors in GUI/TUI | Monaco with YAML schema, visual node/rule/group editors |
| Subscription safety | HTTPS default, redirect/size caps, last-good retention, empty-profile rejection, explicit route | Fallback chain direct -> Clash proxy -> system proxy, 24 h interval floor |
| Generated-config validation | `mihomo -t` before every apply, full rollback | Script failures fall back to the unscripted config; pre-apply validation not checked for this document |
| Resource integrity | SHA-256 pins, journaled atomic promotion | Not checked for this document |
| DNS routing | Declarative resolver sets + routes, DNSCrypt endpoint probing | DNS override editor (per-profile, hash-confirmed) |
| System proxy | Owned (reset on disable), GNOME/macOS/Windows | Set + optional guard re-apply, PAC server, bypass lists, all desktops supported by sysproxy-rs |
| TUN | Linux, one-time setcap, no resident service | All platforms via privileged service helper |
| Mihomo binary | System or path, capability-inspected; bundled not shipped yet | Bundled stable + alpha, in-app core upgrade |
| Connections / rules / logs views | Activity log only | Full live views |
| Traffic and memory graphs | No | Yes |
| Media unlock tests | No | 12 services |
| Backup | No | WebDAV + local zip, scheduled |
| Hotkeys, themes, autostart, updater | No hotkeys/updater; system theme | Yes |
| Languages | 2 (en, zh-CN) | 13 |

---

## 14. What CVR does that ClashPulse does not (be fair in the post)

- Rich dashboard: connections, rules, logs, traffic and memory graphs, IP info,
  reachability test card, media-unlock checks for 12 services.
- Profile enhancement: YAML merge, JavaScript scripts, rule/proxy/group
  sequence editing, built-in scripts, Monaco editor with schema hints.
- Bundled Mihomo (stable and alpha) and in-app core upgrade; app auto-updater.
- TUN on Windows and macOS through a privileged service.
- PAC, bypass lists, proxy guard; broader Linux desktop coverage for system
  proxy.
- WebDAV and scheduled local backups, global hotkeys, deep links, QR import,
  theme customization, 13 languages, external dashboard launcher.

The honest framing: CVR is a full-featured control panel. ClashPulse is a
focused, always-on health manager with a small, auditable surface, plus GUI,
TUI, and CLI front ends over one engine.

### CVR's service checks ("media unlock") in detail

The Unlock page answers a different question from ClashPulse's monitor:
"which region-locked services work through my current route, and which
country do they think I am in?".

- **Services (12):** Netflix, Disney+, Prime Video, YouTube Premium, TikTok,
  Spotify, Bilibili (China mainland), Bilibili (Hong Kong/Macau/Taiwan),
  Bahamut Anime (Taiwan), ChatGPT web, Claude, Gemini (CVR
  `crates/clash-verge-media-unlock/src/lib.rs`, one module per service).
- **Route:** requests go through CVR's own mixed port
  (`http://127.0.0.1:<port>`), so they follow the current rules and the
  currently selected node. Other nodes are not tested. Requests use a
  Chrome-on-macOS User-Agent (CVR `src-tauri/src/cmd/media_unlock_checker/mod.rs`).
- **Per-service heuristics:** each check is reverse-engineered probing of
  service-specific URLs. Example, Netflix: try the CDN check; then request two
  specific title pages; both 404 means "Originals Only", a 403 means "No",
  200/301 means available, and a third title page is read for the region (CVR
  `netflix.rs`).
- **Result per service:** a status ("Yes", "No", "Originals Only", "Failed",
  ...), a region with a flag emoji (for example a JP flag plus "JP"), and a
  timestamp.
- **When it runs:** only on demand, from a button in the Unlock page (all
  services, or one at a time). At most 4 checks in parallel, 15 s limit per
  check. Nothing runs in the background and nothing switches nodes.
- **Maintenance cost:** the checks depend on undocumented service behavior
  (specific title IDs, endpoints, status codes), so they break whenever a
  service changes and need ongoing upkeep.

**How it relates to ClashPulse.** The two features are complementary, not
competing:

| | CVR service check | ClashPulse steady stream |
|---|---|---|
| Question | Can I reach service X from this node's country? | Does a real HTTPS download through this node finish? |
| Nodes tested | Only the current route | Selected node plus the 3 fastest alternatives per automated group |
| Trigger | Manual button | Scheduled rounds (every 5 min by default) |
| Acts on the result | No (display only) | Yes: switches away from nodes whose downloads break |
| Depends on | Undocumented behavior of 12 third-party services | One configurable HTTPS file URL (default Cloudflare speed endpoint) |
| Network cost | A burst of requests when pressed | About 12 MB per hour per automated group |

ClashPulse has no service check today. If one were added in the same spirit,
it would be a declarative list of user-supplied HTTPS URLs probed through the
probe listener per node, rather than built-in reverse-engineered checks for
named services.

---

## 15. Known limitations of ClashPulse (state them)

- No bundled Mihomo yet: `binary = "bundled"` is accepted but reports that it
  is not installed. A system Mihomo or explicit path is required.
- Linux system proxy supports GNOME `gsettings` only (KDE and others are
  reported as unsupported). TUN is Linux-only.
- No automatic restart if the Mihomo child crashes; the service reports the
  exit and restores the system proxy.
- The Fyne dependency is currently a pinned fork for Wayland fixes.
- Unsigned build artifacts.
- Steady stream: the probe port comes from the ephemeral range and can, rarely,
  collide at restart, which fails the change with a named error; a node that
  accepts a connection but never sends headers costs the 30 s pull timeout
  rather than 5 s; a stream round is dropped when the group list changes
  mid-round (samples still count next round).
- No measured comparison against CVR yet (see section 7).

---

## 16. Story beats and angles for the post

- **"Ping lies."** The e2e table: two nodes at 20 ms each; one resets every
  download at 64 KiB. Fastest never moves; Steady stream leaves it after the
  third round with six downloads of evidence.
- **"Switch only on proof."** Medians over windows, minimum improvement,
  cooldown, circuit breaker, manual override wins, every switch explains
  itself.
- **"Idle means idle."** 0.01 s of CPU in two minutes; one timer at the next
  deadline; event-driven UI. Contrast politely with dashboards that stream
  traffic data and need a "lightweight mode".
- **"One engine, three faces."** Same versioned IPC protocol for GUI, TUI, and
  CLI; download from a terminal while the GUI is open.
- **"Your subscription is sensitive."** HTTPS default, no URL in logs,
  last-good retention, masked node names because a published domain is a
  blocked domain.
- **"Transactions, not hope."** Every change validated by Mihomo itself before
  it replaces anything; rollback restores the full prior runtime.
- **"Reachable is not the same as working."** CVR's service check tells you
  Netflix answers from Japan through your current node, once, when you press
  a button. Steady stream keeps asking whether downloads through each
  candidate actually finish, and acts on the answer.

## 17. Numbers cheat sheet

| Item | Value |
|---|---|
| Default latency probe | every 1 min, 5 s timeout, 3 in parallel, `http://cp.cloudflare.com/generate_204` |
| Decision window | 5 samples; 3 successes to be a candidate; 2 failures mark unstable |
| Fastest | improve by >= 100 ms median |
| Failover | 3 consecutive bad rounds or > 800 ms |
| Cooldown | 5 min after a switch |
| Dial-failure early probe | after 2 failures, at most every 15 s |
| Steady stream file | 256 KiB HTTPS, Cloudflare speed endpoint |
| Steady stream timing | round every 5 min (min 4), stall 5 s, total 30 s, max 8 pulls |
| Steady stream rule | leave after 2 of last 5 broke; candidate >= 3 completed, fewer broken |
| Data budget | ~12 MB/h per group, <= 24 MB/h |
| IPC | protocol v11, 32-slot intent queue, 32 finished jobs kept |
| Idle measurement | 0.01 s CPU / 120 s; 29 MiB RSS (service); Mihomo 0.02 s / 42 MiB |
| Binary | single Go binary, ~36 MB (Linux, local build) |
| Config | 4 strict TOML files, 50 ms debounced live reload |
| Subscriptions | HTTPS default, 5 redirects, 10 MiB default cap, 12 h refresh, 30 s timeout |
