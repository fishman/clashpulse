---
layout: default
title: Usage
nav_order: 3
---

# Usage

One ClashPulse service per machine owns Mihomo, the monitor, and every
download. The GUI, TUI, and CLI talk to it over local IPC.

`./clashpulse` starts the service and opens the window, or attaches the
window to a service that already runs. A second window refuses to start.
Closing the window leaves running a service it did not start.

`./clashpulse tui` attaches to a running service and never starts one. Any
number of TUIs can attach.

The interface is Simplified Chinese when the OS locale is `zh-CN` (also
`zh_CN.UTF-8` and `zh-Hans-CN`), English otherwise.

## GUI

![GUI Overview: sidebar, status pills, and cards for the current node, steady stream, last switch, usage, and health](assets/screenshots/gui-overview.png)

The sidebar switches pages. The top bar shows whether traffic goes through
Mihomo, with pills for Mihomo, the system proxy, and TUN. Clicking the Mihomo
pill starts or stops the service, like the power button; clicking the system
proxy or TUN pill turns that setting on or off. The top-bar menu (the dots at
the right) restarts the service, reloads the config, and opens the activity
view.

Overview cards show the current node with its latency, the steady-stream
download results, the last switch with its reason and evidence, subscription
usage, and health. The Mode and Switch policy cards are dropdowns that change
only that setting; Steady stream uses the stream URL and interval already
configured in Settings. The probe listener is rendered under every policy, so
switching policy does not restart Mihomo. The activity view (top-bar menu or the Health
card) lists this session's sanitized diagnostics and the fields ClashPulse
added, replaced, or removed in the active profile, with a reason but no
values.

![GUI Proxies: group selector, automation toggle, per-node measurements](assets/screenshots/gui-proxies.png)

Proxies shows median latency, jitter, and failures per node for the chosen
group. Enable group automation opts a managed `select` group into switching;
picking a node by hand turns it off. Probe group runs a latency round now.
Probe downloads pulls the stream file through the group's nodes under any switch
policy and needs Mihomo running; only the Steady stream policy lets those
samples switch a node.

![GUI Subscriptions: subscription rows with status, usage, and actions](assets/screenshots/gui-subscriptions.png)

On Subscriptions, Refresh downloads and validates a new snapshot without
touching the running profile; Activate applies it. Filter Lists and Data
Resources work the same way. See [subscriptions and data](sources.html).

![GUI Settings: Monitor section with switch policy and probe settings](assets/screenshots/gui-settings-monitor.png)

| Settings section | contents |
| --- | --- |
| Mihomo binary | system, bundled, or a path; version and capabilities |
| System Proxy | on/off, mixed port on 127.0.0.1, mode Rule, Global, or Direct |
| TUN | Linux only; all host traffic through Mihomo's TUN device |
| Monitor | switch policy and probe settings; see [automatic switching](switching.html) |
| DNS | listener, resolver sets, routes |

The tray menu picks a node in an active managed `select` group and toggles
the system proxy.

## Mihomo debug log

Set `debug_log = true` under `[mihomo]` to keep Mihomo's output in
`~/.local/state/clashpulse/mihomo.log` (5 MB, then one `.1` backup). It contains destination hostnames.

## TUI

![TUI Overview](assets/screenshots/tui-overview.svg)

Keys `1` to `6` select the same six views. `?` shows key help (`F1` in
editors), `~` the session log; `q` closes either.

![TUI Proxies](assets/screenshots/tui-proxies.svg)

![TUI Subscriptions](assets/screenshots/tui-subscriptions.svg)

![TUI Settings](assets/screenshots/tui-settings.svg)

Default keys from `tui/keys.toml`:

| where | keys |
| --- | --- |
| everywhere | `q` / `ctrl+c` quit, `?` help, `tab` / `shift+tab` next/previous tab, `up` / `k` and `down` / `j` move, `enter` activate, `esc` close modal, `1`-`6` views, `~` session log |
| Overview | `s` start, `x` stop, `r` reload configuration, `R` cycle mode, `y` cycle policy |
| Proxies | `r` probe focused group, `a` toggle automation, `d` probe downloads |
| Subscriptions | `r` refresh, `a` activate, `n` new, `e` edit, `d` delete |
| Filter Lists, Data Resources | `r` refresh, `n` new, `e` edit |
| Settings | `b` Mihomo binary, `r` reload configuration |
| Settings: System Proxy | `e` / `d` enable/disable, `P` mixed port, `R` cycle mode |
| Settings: Monitor | `m` / `n` enable/disable, `y` cycle policy, `T` test notification, the rest in [monitor settings](switching.html#monitor-settings) |
| Settings: DNS | `l` listener, `v` add resolver set, `a` add route, `g` edit, `x` remove |
| Settings: TUN | `U` / `D` enable/disable, `A` authorize, `S` stack, `M` DNS mode |
| forms | `up` / `down` field, `space` toggle, `enter` edit, `left` / `right` choice or character, `backspace` delete, `ctrl+s` / `f2` save, `esc` cancel, `f1` help |
| dialogs | `enter` apply, `esc` cancel, `f1` help |
| session log | `up` / `k`, `down` / `j`, `pgup` / `pgdown`, `home` / `end` scroll, `q` close, `?` help |
| help | `up` / `down`, `pgup` / `pgdown`, `home` / `end` scroll, `q` / `esc` close |

## CLI

| command | action |
| --- | --- |
| `clashpulse` | auto-pick: TUI on a terminal, else the GUI |
| `clashpulse gui` | run the GUI |
| `clashpulse daemon` | run the service without a window |
| `clashpulse tui` | attach the TUI |
| `clashpulse version` | print the version |
| `clashpulse activate <profile.yaml>` | run a local profile until Ctrl-C |
| `clashpulse download subscription [id]` | download without activating |
| `clashpulse refresh` | refresh everything and validate the generated config |
| `clashpulse refresh subscription [id]` | refresh subscriptions |
| `clashpulse refresh resource [id]` | refresh resources |
| `clashpulse mihomo-command [--verbose] [--redact]` | print the shell command that runs Mihomo in the foreground |

Without an ID, a command handles every enabled source.

A bare `clashpulse` shows the running window if there is one, attaches the TUI
to a running daemon, and otherwise starts the service with the TUI when stdin
and stdout are terminals, or the GUI when they are not. Without a terminal and
with only a daemon running it prints one line and exits non-zero. `gui`, `tui`,
`daemon`, and `activate` always do what they say; a second `gui` shows the
existing window.

`mihomo-command` prints one line, `mihomo -d <home> -f <config> 2>&1 | tee <state dir>/mihomo-run.log`,
with the binary and home clashpulse itself uses and shell-quoted paths. It always
renders the active subscription with the current settings into a private
`mihomo-command.yaml` in the state dir and starts nothing, so the output is the same
whether or not clashpulse is running (the managed resources must already be
downloaded). Run it to debug connection failures in the foreground. `--verbose`
points it at a private 0600 copy with `log-level: debug`; the rendered config is
not edited. It exits non-zero when there is no active subscription. The ports in
the config (`mixed-port`, `external-controller`) collide with a running clashpulse
Mihomo, so stop that one first.

`--redact` renders the same config and writes a copy for sharing to
`mihomo-redacted.yaml` (0600) instead of printing the run command; it prints that
path with a note that the copy is not for running. Rule types, group and proxy
types, and structure stay. Secrets, hosts, IPs, domains, and home paths are
replaced, and proxy, group, and provider names become stable placeholders
(`proxy-1`, `group-1`, `provider-1`). Only known structural fields keep their
value; any other string is redacted. It cannot be combined with `--verbose`.

`activate` reads the file once, validates it, and prints
`local profile active; press Ctrl-C to stop` when the controller is ready.
The TUI can attach meanwhile. Ctrl-C stops Mihomo and turns the
[system proxy](security.html#system-proxy) off. The file is never edited, its
path never shows in errors, and the generated config is deleted on shutdown.

With the desktop running, `download` and `refresh` hand the work to its
service, which validates but never activates. Otherwise they do the work
themselves. `--show-response` prints up to 4 KiB of the HTTP response to
stderr on failure; it needs the desktop closed.
