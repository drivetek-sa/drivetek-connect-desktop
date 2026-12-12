# Drivetek Connect for the Omarchy bar

A bar widget for the desktop client that is already running: Drivetek Connect,
or the stock Pangolin client it is a rebrand of. It shows the tunnel's state,
address, DNS, routes and every site with how it is reached (local, direct or
relay) and its latency, and it can connect, disconnect and open the app.

It holds no session and no credentials, and runs no `pangolin` CLI. Everything
goes through the two sockets the client's daemon already serves:

| | Socket | What the widget does there |
|---|---|---|
| read | `/run/<client>/olm.sock` (mode 666) | `GET /status`, OLM's own status endpoint |
| act | `/run/<client>/manager.sock` (mode 666) | `A` + a little-endian uint32 UI action, which the daemon hands to *your* running UI (it checks the caller with `SO_PEERCRED`) |

`<client>` is `drivetek-connect` or `pangolin-client`. With `client` set to
`auto` (the default) a live tunnel wins, then a running Drivetek Connect
daemon, then a running Pangolin daemon.

UI actions: 2 opens the window (both clients); 3 connects and 4 disconnects,
through the same code path as the tray's switch (Drivetek Connect only; the
stock client has no such actions, so the widget offers only "Open Pangolin"
there). If no UI is running for you, the widget starts the app and repeats the
action once.

## Install

On a machine running haseen/Omarchy:

```sh
omarchy plugin add https://github.com/t1nk333r/drivetek-connect-desktop --path omarchy-plugin --enable
```

or copy this directory to `~/.config/omarchy/plugins/t1nk33r.drivetek-connect`
and `omarchy plugin enable t1nk33r.drivetek-connect`.

Needs `python3` (standard library only) and a running client daemon.

## Exit nodes

Like the tray's Exit Node menu: *None* or one of the organization's exit nodes
(Pangolin's gateway-mode site resources), applied at once while connected and
saved for the next connect. The widget can't see the tray's state, so the
client's UI writes the exit-node part of it to
`$XDG_RUNTIME_DIR/drivetek-connect/exit-nodes.json` (mode 600) whenever it
changes. Selecting is a UI action: 5 none, 6 reload the list (sent when the
panel opens), 65536 + the resource ID to select one. Needs Drivetek Connect
0.19.0.4 or later; older builds and the stock client write no state, so the
section stays hidden.

## Drop

A Taildrop stand-in over Pangolin: `pgdrop` (homelab repo, `pangolin/drop/`)
keeps an inbox per device on a private resource and a background receiver that
collects this device's inbox into `~/Downloads`. `bin/dtc-drop` wraps it. The
section lists the other devices, each with a send button (the desktop file
chooser, then a notification), files they haven't collected yet, the last five
arrivals here (click to open) and a button for the download folder. Hidden when
`pgdrop` is neither on `PATH` nor in `~/.local/bin`.

Drivetek Connect 0.19.2.2 and later have Drop built in (`DRIVETEK.md`, Drop),
so the section can move off pgdrop: the app writes
`$XDG_RUNTIME_DIR/drivetek-connect/drop.json` (mode 600), the shape of
`pgdrop status` (`device`, `url`, `dir`, `inboxes` with `name`/`waiting`/`me`,
`received` newest first, `error`) plus `enabled`, `available` (on, connected,
and the org has a drop server) and `sending` (sends in progress). UI actions:
7 collects now and refreshes the inbox list; 32768 + an index into
`inboxes` sends to that inbox (the app opens its file picker, titled with the
inbox). The widget doesn't use these yet; `dtc-drop` keeps working.

## Use

- Left click: the panel. Right click: open the client's window.
- IPC: `qs ipc -p <shell> call t1nk33r.drivetek-connect.control <state|refresh|connect|disconnect|show>`,
  `exitNode <id|none>`, `send <inbox>`.

Settings: `refreshIntervalSec` (5–600, default 10; 2 s while an action is
waiting), `client` (`auto`, `drivetek-connect`, `pangolin-client`) and
`brandColor` (teal fold on the D while connected).

## Tests

`tests/run.sh`: `Model.js` under node, or under Qt's JS engine (the one the
shell uses) when node is absent, and `bin/dtc-ctl` against fake OLM and daemon
sockets and a fake exit-node state file. Offline; touches no real client.

## Files

- `bin/dtc-ctl`: the only thing that talks to the sockets.
- `bin/dtc-drop`: the Drop section's bridge to `pgdrop`.
- `Model.js`: OLM status and pgdrop status to view model; pure, tested.
- `Panel.qml`, `DrivetekMark.qml`: the widget and the D mark.

MIT license (this directory only; the client around it is AGPL-3.0).
