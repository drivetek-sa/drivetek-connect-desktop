# Linux

Target: one codebase with Windows, supporting KDE, GNOME and XFCE (owner's
goal, 2026-10-30), shipped as deb, rpm, Arch package and a tar.gz. UI and tray
details are in [linux-tray-popup.md](linux-tray-popup.md); updates in
[updates.md](updates.md); packaging in [linux-packaging.md](linux-packaging.md).

## Build requirements

- cgo, `gtk3` and `webkit2gtk-4.1` dev packages (Ubuntu: `libgtk-3-dev
  libwebkit2gtk-4.1-dev`; Arch: `gtk3 webkit2gtk-4.1`). Owner's Arch KDE laptop
  already has them.
- Build tags `gtk3 production`. `ui/gtk3_required_linux.go` references an
  undefined symbol under `!gtk3` so a tagless build fails loudly.
- Wails v3.0.0 + `@wailsio/runtime` 3.0.0 (must match). Wails 3.1.0 exists and
  still has GTK3; we stayed on 3.0.0 because that's what was validated.
- Renderer is WebKitGTK (not Chromium), so small rendering differences vs
  WebView2 are possible. RHEL 9 and rebuilds lack WebKitGTK 4.1, so they're unsupported.
- `make build-linux` → `build/pangolin-client`. `go build` without the
  Makefile's ldflags reports version `dev`.

## Process model

```
systemd ── pangolin-client --daemon (root)
              ├─ listens /run/pangolin-client/manager.sock (0666)
              ├─ pangolin-client --tunnel /run/pangolin-client/tunnels/olm.json  (child, Pdeathsig)
              │     └─ olm: TUN, routes, DNS; API on /run/pangolin-client/olm.sock
              └─ systemd-run units: pangolin-client-update-<ts> (package installs),
                 pangolin-client-ui-<ts> (UI relaunch in a user's systemd --user)

user session ── pangolin-client           (UI, GDK_BACKEND=x11, attaches to the daemon)
            └── pangolin-client --autostart (from /etc/xdg/autostart; exits unless opted in)
```

`--daemon` refuses to run unless euid 0. It creates `/run/pangolin-client`
(0755), removes a stale socket, listens, then: `loadStagedUpdate()`, tries to
install a staged update before anything else (UIs that connect meanwhile get
`attachUpdating`), relaunches UIs recorded before an update, and starts the
update checker. On SIGTERM/SIGINT: refuse new attaches, save the restart state,
notify UIs (ManagerStopping), stop all tunnel processes (parallel), exit.

Restart state (`managers/restartstate_linux.go`, Drivetek): a package upgrade
outside the app (`pacman -U`, apt, dnf) or `systemctl restart` stops the daemon,
which closes the UIs and stops their tunnels. So at SIGTERM the daemon writes the open UIs' and Always-On
users' UIDs, with the boot ID, to `/var/lib/drivetek-connect/restart-state.json`.
The next daemon in the same boot restores Always-On before accepting attaches
and reopens those UIs (with the updater's list, for signed-in users only), and
each UI resumes its tunnel through `resumeAlwaysOn`. A state from an earlier
boot is ignored, and package removal deletes it. Always-On itself is now
saved per user (keepalive, below), so the restart state's Always-On list only
matters when upgrading from the version that kept it in memory: a user whose
UI was open with it off keeps it off. The restart state reopens UIs at once;
the keepalive covers everything else (another boot, a UI that failed to
reopen, a crash). The systemd unit
uses `KillMode=mixed` + `TimeoutStopSec=45` so only the daemon gets SIGTERM and
can stop tunnels cleanly (restoring DNS/routes).

## Daemon socket protocol (`managers/daemon_linux.go`, `managers/ui_launcher_linux.go`)

Every connection: 10s deadline, `SO_PEERCRED` gives uid + pid, then one request byte.

| Byte | Request | Reply |
| --- | --- | --- |
| `U` | attach UI | 1 byte: `0` OK (+ 3 FDs via SCM_RIGHTS: reader, writer, events), `1` already running for this uid, `2` failed / daemon stopping, `3` update installing |
| `A` + u32 LE action | ask this uid's UI to do a `UIAction` (e.g. `UIActionShow`) | `0` delivered, `1` no UI |
| `S` + u32 LE uid + CLI secrets request | CLI companion mode | see `managers/cli_secrets.go`; uid must equal the caller's unless caller is root (CLI under sudo sends `SUDO_UID`) |
| `Q` | is an update installing? | `0` ready, `1` still installing |
| `K` + u32 LE uid + op (`s` status, `p` pause, `r` resume) | `drivetek-connect --keepalive` (Drivetek) | u8 status (`0` OK, `1` error), u32 LE length, `KeepAliveStatus` JSON or error text; uid rule as `S` |

One UI per UID (`attachedUIs`). A second launch gets `attachAlreadyRunning`,
and `main_linux.go` then sends `A UIActionShow` so the running UI shows a
window, then exits. A second copy started by the daemon (env
`DRIVETEK_CONNECT_STARTED_BY_DAEMON=1`) or by `--autostart` exits without
showing the window. The attach records a polkit subject (`pid,start-time,uid`)
for later authorization prompts.

If the socket can't be reached, the UI still starts but shows a warning with
the start command for this system's init (`daemonUnavailableWarning`: systemd,
OpenRC, or `sudo pangolin-client --daemon`). Sign-in can't persist without the
daemon.

That UI polls the daemon (`managers.WaitForDaemon`, the `Q` request, every 2s)
and, once it answers, re-execs itself (`restartWhenDaemonReturns`) so it
attaches normally. Without this, a UI started during a package upgrade or
service restart stayed disconnected for good and sign-in failed with "failed to
save session token". `PANGOLIN_UI_RECONNECTED=1` is set on the re-exec so a
daemon that is up but refuses the attach can't cause a restart loop. A daemon
that dies without sending the stopping notification still leaves a connected UI
with a dead IPC; that case isn't handled.

### UI detach handling

When the UI's IPC connection closes (`IPCServerListen` returns `done`):
1. Remove from `attachedUIs`.
2. `installStagedUpdateAfterQuit`: if a staged update exists, Always-On is off,
   the daemon isn't stopping, wait 2s, check `loginctl show-user <uid>
   --property=State` is `active`/`online` (so sign-out/crash-at-logout doesn't
   count as quit), and no other UI is attached → install silently.
3. Otherwise `keepAliveUIDetached`: after 1s, wake the Always-On keepalive
   (below), which starts the UI again if Always-On is on.

The UI's Quit clears Always-On first, so a quit doesn't trigger a relaunch.

### Always-On keepalive (Drivetek, `managers/keepalive_linux.go`)

Added 2026-12-13 after Luna lost its tunnel for hours: the daemon was
restarted at 01:10, the UI exited with it, the in-memory Always-On was gone,
and nothing started the UI again (the restart state above fixes that one
case). Upstream also gave up after 5 relaunches in a minute or one failed
launch and cleared Always-On, and a tunnel stopped by an error stayed down.

- **Saved per user.** `/var/lib/drivetek-connect/keepalive/<uid>.json`
  (`{"alwaysOn","source","changed"}`, root, 0600). `userAlwaysOn` reads it the
  first time the daemon is asked about a uid; `setUserAlwaysOn` writes it when
  the value changes. A uid with no file gets `config.DefaultAlwaysOn` (true).
  The file is created on a user's first UI attach, so only users who have
  opened the app are looked after.
- **Who turns it off:** only the user. Disconnect (tray, window or bar
  widget), Quit, removing the active account, or `--keepalive pause`. Connect
  and `--keepalive resume` turn it on. A failed connect, an error stop or a
  lost tunnel no longer clear it (they did upstream).
- **Loop:** every 5s (and at once after a detach, a resume or a Connect),
  for each uid with a file or an attached UI, while Always-On is on and the
  daemon is not stopping or installing an update:
  - UI attached, a tunnel this uid started is running → nothing. After it has
    been up for 1 min the failure count resets.
  - UI attached, no tunnel (and no other user's) for 20s → send
    `UIActionKeepAliveConnect` (8). The UI (`keepAliveConnect` in
    `ui/alwayson.go`) connects quietly if it is set up, signed in, has an org
    and the server answers; otherwise it does nothing. A connect error goes
    to the status view, and a tunnel error already on screen isn't notified
    again (`quietRepeatedConnectErrors`), since this repeats. If the UI still
    shows the tunnel starting or up, `tunnel.Manager.StopIfTunnelGone` checks
    the OLM API and, if it doesn't answer, stops it as lost so the UI's own
    reconnect runs (status polling only notices a dead tunnel once it reached
    Running, so one that died while starting showed "connecting" for good).
  - No UI, the user has an active X11/Wayland session (`loginctl show-user`
    `Display` → `show-session` `Type`) for 15s → `launchUIForUser`
    (`systemd-run --user --machine=<user>@.host --collect
    --unit=drivetek-connect-ui-<ms> --setenv=DRIVETEK_CONNECT_STARTED_BY_DAEMON=1
    <exe>`). Not attached 15s later, or systemd-run failed → retry later.
    The 15s grace lets the autostart entry or the post-update relaunch win.
  - No graphical session → wait (logged once).
  Each try counts a failure; the next try waits 1s, doubling to a 2 min cap,
  forever. Every try and every give-up-for-now is logged with the wait.
- The UI still reconnects at once on a lost tunnel (`StopReasonLost`); the
  daemon's 20s grace leaves room for that, an account switch, or a connect
  in progress.
- **Shell:** `drivetek-connect --keepalive [status|pause|resume]` (`K`
  request; under sudo it acts for `SUDO_UID`). Pause leaves the tunnel as it
  is; it only stops anything bringing it back.
- Windows is unchanged: Always-On stays in memory and off by default
  (`keepalive_windows.go`), but connect failures no longer clear it there either.

## Admin rights

`tokenForUID` (`managers/identity_linux.go`): root, or a member of `sudo`,
`wheel` or `admin` → non-zero `elevatedToken`. Used for: installing an update
when nothing is staged, receiving admin-only notifications. Anyone may install
an already-staged update (equivalent to quitting).

CLI install (`managers/cli_installer_linux.go`, `managers/polkit_linux.go`):
admins install immediately; others are asked via polkit (`pkcheck
--allow-user-interaction`, action `net.pangolin.client.install-cli`,
`auth_admin_keep` = 5 min) using the UI process as subject. Policy file
`packaging/linux/net.pangolin.client.policy` must be installed (all packages
and `install-linux` do). pkcheck exit codes: 1 not authorized, 2 no
authentication agent in the session, 3 cancelled, 127 + "is not registered" =
policy missing. The install gets the latest CLI version and asset checksums
from the Fossorial API (`api.fossorial.io/api/v1/versions/cli`, as `get-cli.sh`
does), downloads `pangolin-cli_linux_<arch>` from that version's GitHub release
(`managers/cli_release.go`, shared with Windows), checks its sha256 and that
it's an ELF, and renames it into `/usr/local/bin/pangolin` (same place
`get-cli.sh` uses). Test with network: `PANGOLIN_TEST_CLI_DOWNLOAD=1 go test ./managers -run CLI`.

## Secrets (`managers/secretstore/filestore_linux.go`)

Root-only files `/var/lib/pangolin-client/credentials/<uid>/<pangolinUserId>.secrets.json`.
There's no DPAPI equivalent for a system service; protection is file
permissions (same as NetworkManager system connections). `ValidateUID`
rejects non-numeric keys (path traversal test exists). Per-UID separation is
tested. `deb purge` deletes `/var/lib/pangolin-client`.

## Device posture and fingerprint (`fingerprint/fingerprint_linux.go`)

Ported from `../cli/internal/fingerprint` on 2026-11-02, then deliberately
diverged (owner: "They should be separate on purpose", 2026-11-06). Gathered by
the root daemon, cached, refreshed every 3h.

- Reports: root filesystem on dm-crypt (follows LVM/device-mapper; the CLI
  instead says true if *any* crypt device exists), firewall, TPM (`/dev/tpm0` or
  `/dev/tpmrm0`), AppArmor, SELinux, model, serial (junk values like "To be
  filled by O.E.M." filtered, with a cached fallback), OS version (`NAME VERSION`
  from os-release), arch as GOARCH (`amd64`, CLI uses `uname -m`).
- `platformFingerprint` hash: `key=value|…` of os, arch, cpu, DMI sys_vendor,
  product_name, product_sku, board_vendor, board_name, product_serial. The
  only per-unit identifier is `product_serial`, so machines of the same model
  with junk/empty serials (whitebox desktops, cloned VMs) share a hash. A
  session on 2026-11-06 added `uuid=<product_uuid>` (root-only read) with an
  `isUsefulUUID` filter for empty/all-0/all-F/placeholder UUIDs, but **that
  change is not in the code** (never committed; as of `f147784` there's no
  `product_uuid` in `fingerprint/`). Adding it changes every existing Linux
  hash once. Windows has the same gap (fix: `Win32_ComputerSystemProduct` UUID).
- Username: gathered as root, then `postureForClient` swaps in the connecting
  user's name before `StartTunnel` sends it.

## CLI companion mode

The Pangolin CLI (`../cli`) can sign in using the desktop app's session. On
Linux (built 2026-11-02, committed in `../cli` by the owner on 2026-11-05):
- Daemon answers `S` on `manager.sock`; framing after the uid is identical to
  the Windows pipe (shared `managers/cli_secrets.go`: u32 length + Pangolin
  user id → u32 status, u32 length, JSON payload or error).
- CLI side: provider shared between windows/linux, data dir
  `~/.config/pangolin-client` (or the sudo user's home), override setting
  `companion_app_data_dirs.linux`, agent name "Pangolin Linux".
- **Deliberate difference from Windows**: on Linux, companion mode only turns on
  when the desktop client is installed (`pangolin-client` on PATH or the daemon
  socket exists), so standalone CLI users (servers) aren't locked out.
- The CLI checks its own `/var/run/olm.sock` before the app's
  `/run/pangolin-client/olm.sock`. `up` refuses while the app's tunnel runs.
- One-time CLI notice for Linux users without the desktop client, linking
  https://pangolin.net/downloads (`../cli/internal/notice/notices.go`).
- Tested in containers with a static daemon harness; `pangolin up` through
  companion mode against a real server is untested.

## `drivetek-connect ssh` (Drivetek)

`drivetek-connect ssh [user@]<resource> [ssh options] [command]` is the
Pangolin CLI's `pangolin ssh` built into the app (`sshcmd/`, routed in
`main_linux.go`), and "Copy SSH Command" copies it on Linux
(`ui/sshcommand_linux.go`). It runs as the user, with no UI attached:

1. Reads OLM's `/status` on `olm.sock` (0666); no tunnel → error.
2. Reads the active account from `accounts.json` read-only (not
   `NewAccountManager`, which writes the file when it's missing).
3. Gets the session token from the daemon with the companion-mode `S` request
   (`managers.LoadOwnSecrets`), for its own UID only.
4. `POST /jit-connect` on OLM for the resource (errors ignored: older OLMs).
5. Makes an Ed25519 key, `POST /org/{org}/ssh/sign-key`, polls
   `/ws/round-trip-message/{id}` while the server pushes the key to the site.
6. Waits up to 15 s for one of the returned sites to appear in OLM's peers,
   then up to 30 s for it to connect.
7. Writes the key and certificate to a 0700 temp dir and runs the system
   `ssh` on the terminal (`-o HostName=` the server's host, the alias as the
   destination so `~/.ssh/config` matches, no known_hosts), then deletes them.
   With no certificate (manual/PAM authentication) ssh uses the user's own
   keys.

Left out from the CLI: the built-in Go SSH client (`--builtin`), the filter
for options the native SSH server rejects, and `ssh sign`. Tested (13 Dec
2026) against a self-hosted server with a host resource on one site (manual
authentication). The signed-certificate path isn't tested against a real
SSH-mode resource yet. A host resource on two sites gets the server's
"Multiple sites associated with resource" error, as with the CLI.

## Names and paths

`pangolin-client` everywhere on Linux because the CLI already owns
`~/.config/pangolin`, `/etc/pangolin`, `/var/log/pangolin` (with a conflicting
`accounts.json`). Binary `/usr/bin/pangolin-client` (packages) or
`/usr/local/bin` (tar.gz, `make install-linux`). X11 `WM_CLASS` class is
`Pangolin-client` (desktop file `StartupWMClass=pangolin-client`). Desktop
entry `pangolin-client.desktop`; icon `pangolin-client` (256px PNG). User agent
`pangolin-linux-<version>` (server doesn't parse it). OS display name "Linux".

## Opening URLs

`openURL` (`ui/actions.go`) uses `github.com/pkg/browser`, which only tries
`xdg-open`, `x-www-browser`, `www-browser`. A fresh Arch + XFCE has none
(`xdg-utils` isn't in the `xfce4` group), so "Open browser" silently fails
(logged as "failed to open"). Proposed but **not done** (2026-11-05): add
`xdg-utils` to package deps and fall back to `gio open` / `exo-open`. Check
before assuming it's fixed.

## Things that are stubs or missing on Linux

- `services.StartedAtBoot()` always false → no 2–5 min boot jitter before the
  first update check.
- No tunnel stop on user logout (Windows `stopSessionTunnels`).
- `errNotImplemented` in `managers/install_linux.go` is now unused.
- Native Wayland UI: not supported (issue #84); see the tray doc.
