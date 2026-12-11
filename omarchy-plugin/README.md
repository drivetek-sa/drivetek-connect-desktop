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

## Use

- Left click: the panel. Right click: open the client's window.
- IPC: `qs ipc -p <shell> call t1nk33r.drivetek-connect.control <state|refresh|connect|disconnect|show>`.

Settings: `refreshIntervalSec` (5–600, default 10; 2 s while an action is
waiting), `client` (`auto`, `drivetek-connect`, `pangolin-client`) and
`brandColor` (teal fold on the D while connected).

## Tests

`tests/run.sh`: `Model.js` under node, or under Qt's JS engine (the one the
shell uses) when node is absent, and `bin/dtc-ctl` against fake OLM and daemon
sockets. Offline; touches no real client.

## Files

- `bin/dtc-ctl`: the only thing that talks to the sockets.
- `Model.js`: OLM status to view model; pure, tested.
- `Panel.qml`, `DrivetekMark.qml`: the widget and the D mark.

MIT licence (this directory only; the client around it is AGPL-3.0).
