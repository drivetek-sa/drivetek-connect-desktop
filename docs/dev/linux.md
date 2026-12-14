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
- `make build-linux` → `build/drivetek-connect-client`. `go build` without the
  Makefile's ldflags reports version `dev`.

## Process model

```
systemd ── drivetek-connect-client --daemon (root)
              ├─ listens /run/drivetek-connect-client/manager.sock (0666)
              ├─ drivetek-connect-client --tunnel /run/drivetek-connect-client/tunnels/olm.json  (child, Pdeathsig)
              │     └─ olm: TUN, routes, DNS; API on /run/drivetek-connect-client/olm.sock
              └─ systemd-run units: drivetek-connect-client-update-<ts> (package installs),
                 drivetek-connect-client-ui-<ts> (UI relaunch in a user's systemd --user)

user session ── drivetek-connect-client           (UI, GDK_BACKEND=x11, attaches to the daemon)
            └── drivetek-connect-client --autostart (from /etc/xdg/autostart; exits unless opted in)
```

`--daemon` refuses to run unless euid 0. It creates `/run/drivetek-connect-client`
(0755), removes a stale socket, listens, then: `loadStagedUpdate()`, tries to
install a staged update before anything else (UIs that connect meanwhile get
`attachUpdating`), relaunches UIs recorded before an update, and starts the
update checker. On SIGTERM/SIGINT: refuse new attaches, save the restart state,
notify UIs (ManagerStopping), stop all tunnel processes (parallel), exit.

Restart state (`managers/restartstate_linux.go`, Drivetek): a package upgrade
outside the app (`pacman -U`, apt, dnf) or `systemctl restart` stops the daemon,
which closes the UIs and stops their tunnels. So at SIGTERM the daemon writes the open UIs' and Always-On
users' UIDs, with the boot ID, to `/var/lib/drivetek-connect-client/restart-state.json`.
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
Only UIDs with a passwd entry are served (a user namespace's subordinate UIDs
have none). A UID inside an `/etc/subuid` range or systemd's dynamic
(61184–65519, `DynamicUser=`) or container (524288–1879048191) ranges also
needs a logind user record (`loginctl show-user`): nss-systemd gives those
passwd entries too, and none is a person; when logind can't be asked such a
UID is refused. The accept loop does no NSS lookup: it refuses a UID
recently found unknown, admits a known UID whose answer expired without a
slot (its request then waits for a slot and looks it up again before it is
served), takes one of the 4 lookup slots for a UID never seen without
waiting (closing the connection when all are busy), and checks the per-UID
and global allowances; the request's own goroutine then runs
`user.LookupId` and gives the lookup slot back. So only UIDs never seen
compete for the slots. Answers are cached, known for 60s and unknown for
5s, since NSS (LDAP, SSSD) may not be up yet; a failed lookup lets the
caller in. A full cache (4096) drops its oldest unknown answer, one at a
time, and the oldest entry only when none is unknown.

| Byte | Request | Reply |
| --- | --- | --- |
| `U` | attach UI | 1 byte: `0` OK (+ 3 FDs via SCM_RIGHTS: reader, writer, events), `1` already running for this uid, `2` failed / daemon stopping, `3` update installing |
| `A` + u32 LE action | ask this uid's UI to do a `UIAction` (e.g. `UIActionShow`) | `0` delivered, `1` no UI |
| `S` + u32 LE uid + CLI secrets request | CLI companion mode | see `managers/cli_secrets.go`; uid must equal the caller's unless caller is root (CLI under sudo sends `SUDO_UID`) |
| `Q` | is an update installing? | `0` ready, `1` still installing |
| `K` + u32 LE uid + op (`s` status, `p` pause, `r` resume) | `drivetek-connect-client --keepalive` (Drivetek) | u8 status (`0` OK, `1` error), u32 LE length, `KeepAliveStatus` JSON or error text; uid rule as `S` |

One UI per UID (`attachedUIs`). A second launch gets `attachAlreadyRunning`,
and `main_linux.go` then sends `A UIActionShow` so the running UI shows a
window, then exits. A second copy started by the daemon (env
`DRIVETEK_CONNECT_STARTED_BY_DAEMON=1`) or by `--autostart` exits without
showing the window. The attach records a polkit subject (`pid,start-time,uid`)
for later authorization prompts.

If the socket can't be reached, the UI still starts but shows a warning with
the start command for this system's init (`daemonUnavailableWarning`: systemd,
OpenRC, or `sudo drivetek-connect-client --daemon`). Sign-in can't persist without the
daemon.

That UI polls the daemon (`managers.WaitForDaemon`, the `Q` request, every 2s)
and, once it answers, re-execs itself (`restartWhenDaemonReturns`) so it
attaches normally. Without this, a UI started during a package upgrade or
service restart stayed disconnected for good and sign-in failed with "failed to
save session token". `DRIVETEK_CONNECT_UI_RECONNECTED=1` is set on the re-exec so a
daemon that is up but refuses the attach can't cause a restart loop. A daemon
that dies without sending the stopping notification still leaves a connected UI
with a dead IPC; that case isn't handled.

### UI detach handling

When the UI's IPC connection closes (`IPCServerListen` returns `done`):
1. Remove from `attachedUIs`.
2. `installStagedUpdateAfterQuit`: if a staged update exists, Always-On is off,
   the daemon isn't stopping, wait 2s, check the user is still signed in at
   the computer (`userSignedIn`, the same session check as for tunnel owners
   below, so sign-out/crash-at-logout doesn't count as quit), and no other UI
   is attached → install silently.
3. Otherwise `keepAliveUIDetached`: after 1s, wake the Always-On keepalive
   (below), which starts the UI again if Always-On is on.

The UI's Quit clears Always-On first, so a quit doesn't trigger a relaunch.

Whether a tunnel's owner is still signed in (so others can't replace or stop
it: `tunnelHeldByOther`, the keepalive's `userTunnels`) is
`userKeySessions` in `managers/install_linux.go`: the owner needs a logind
session with `Class=user` in state `active` or `online` that is either
graphical (`Type` `x11`/`wayland`, local or remote, so xrdp and GNOME Remote
Login count) or local (`Remote=no`) and on a seat (`loginctl list-sessions`,
then `show-session` for each). An SSH session, `ssh localhost` included,
doesn't count, so a user (or anyone with their key) can't keep a signed-out
owner's tunnel up with one. `/run/user/<uid>`
and the user's own `State` don't count: both stay while the user lingers
(`loginctl enable-linger`, open to every user by default) or while a closed
session's processes live on (`KillUserProcesses=no`). When logind can't be
asked the owner counts as signed in. `StartTunnel` checks the same, under
`tunnelOwnershipLock`, for the caller right before it starts the tunnel,
so a connect still on its way when its user signs out (the server settings
fetch and the posture take seconds) doesn't start a tunnel nobody owns.

### Always-On keepalive (Drivetek, `managers/keepalive_linux.go`)

Added 2026-12-13 after a machine lost its tunnel for hours: the daemon was
restarted at 01:10, the UI exited with it, the in-memory Always-On was gone,
and nothing started the UI again (the restart state above fixes that one
case). Upstream also gave up after 5 relaunches in a minute or one failed
launch and cleared Always-On, and a tunnel stopped by an error stayed down.

- **Saved per user.** `/var/lib/drivetek-connect-client/keepalive/<uid>.json`
  (`{"alwaysOn","source","changed"}`, root, 0600). `userAlwaysOn` reads it the
  first time the daemon is asked about a uid; `setUserAlwaysOn` writes it when
  the value changes. A uid with no file gets `config.DefaultAlwaysOn` (true).
  The file is created on a user's first UI attach, so only users who have
  opened the app are looked after. At start the daemon removes the files of
  UIDs inside an `/etc/subuid` range that have no passwd entry (namespace
  UIDs that attached before they were refused); any other UID's file is
  kept, since a directory user may be invisible until NSS is up (the unit
  is ordered `After=nss-user-lookup.target`, OpenRC `after sssd nslcd nscd`).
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
    --unit=drivetek-connect-client-ui-<ms> --setenv=DRIVETEK_CONNECT_STARTED_BY_DAEMON=1
    <exe>`). Not attached 15s later, or systemd-run failed → retry later.
    The 15s grace lets the autostart entry or the post-update relaunch win.
  - No graphical session → wait (logged once).
  Each try counts a failure; the next try waits 1s, doubling to a 2 min cap,
  forever. Every try and every give-up-for-now is logged with the wait.
- The UI still reconnects at once on a lost tunnel (`StopReasonLost`); the
  daemon's 20s grace leaves room for that, an account switch, or a connect
  in progress.
- **Shell:** `drivetek-connect-client --keepalive [status|pause|resume]` (`K`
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
--allow-user-interaction`, action `sa.drivetek.connect.install-cli`,
`auth_admin_keep` = 5 min) using the UI process as subject. Policy file
`packaging/linux/sa.drivetek.connect.policy` must be installed (all packages
and `install-linux` do). pkcheck exit codes: 1 not authorized, 2 no
authentication agent in the session, 3 cancelled, 127 + "is not registered" =
policy missing. The install takes the latest GitHub release of the Drivetek
Connect CLI (`t1nk333r/drivetek-connect-cli`, from the GitHub API), its
`SHA256SUMS` and `drivetek-connect_linux_<arch>` (`managers/cli_release.go`,
shared with Windows), checks the sha256 and that it's an ELF, and renames it
into `/usr/local/bin/drivetek-connect` (where the CLI's install script puts it). Test with network: `DRIVETEK_CONNECT_TEST_CLI_DOWNLOAD=1 go test ./managers -run CLI`.

## Secrets (`managers/secretstore/filestore_linux.go`)

Root-only files `/var/lib/drivetek-connect-client/credentials/<uid>/<accountUserId>.secrets.json`.
There's no DPAPI equivalent for a system service; protection is file
permissions (same as NetworkManager system connections). `ValidateUID`
rejects non-numeric keys (path traversal test exists). Per-UID separation is
tested. `deb purge` deletes `/var/lib/drivetek-connect-client`.

## Device posture and fingerprint (`fingerprint/fingerprint_linux.go`)

Ported from `../cli/internal/fingerprint` on 2026-11-02, then deliberately
diverged (owner: "They should be separate on purpose", 2026-11-06). Gathered by
the root daemon when it starts, when a UI attaches (unless the last one is
under 30s old), again for every `StartTunnel` (waiting up to 1.5s, else the
last one is sent and the refresh finishes in the background; with none yet,
up to 10s, else the connect is refused) and every 3h; concurrent refreshes share one (`startPostureRefresh` in
`managers/ipc_server.go`). A running tunnel keeps the posture it started
with: olm has no internal path to take a new one, so a change (say the
firewall turned off) reaches the server at the next connect.

- Firewall: an active ufw or firewalld, or an input-hook `filter` chain
  (ip, ip6 or inet) that drops traffic, by policy or by a drop/reject rule
  or verdict map (`vmap`, inline or named) entry in it or a chain it jumps
  to (`nft -j list ruleset`); for iptables-legacy, `iptables -S` with an
  INPUT DROP policy or a DROP/REJECT rule in INPUT or a user chain INPUT
  jumps to (one level). The tunnel's
  own `olm_*` tables and NetworkManager's `nm-shared-*` tables are ignored.
  Upstream's CLI counts any nftables or iptables rule, so the tunnel's DNS
  proxy table alone read as a firewall.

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

The Drivetek Connect CLI (`t1nk333r/drivetek-connect-cli`, binary
`drivetek-connect`) can sign in using the desktop app's session, and owns
`drivetek-connect ssh`, which "Copy SSH Command" copies on Linux and Windows
(`ui/resources.go`). What the CLI uses on Linux (NAMING.md in the umbrella
repository):
- Daemon answers `S` on `/run/drivetek-connect-client/manager.sock`; framing
  after the uid is identical to the Windows pipe
  `\\.\pipe\ProtectedPrefix\Administrators\DrivetekConnect\manager-cli-secrets` (shared
  `managers/cli_secrets.go`: u32 length + account user id → u32 status, u32
  length, JSON payload or error).
- The tunnel's OLM API is `/run/drivetek-connect-client/olm.sock` (Windows
  `\\.\pipe\ProtectedPrefix\Administrators\DrivetekConnect\olm`). The socket is 0600 and
  owned by the tunnel's owner, and olm also checks each connection's
  `SO_PEERCRED` and serves only root and that owner
  (`third_party/olm/api/api_peercred_linux.go`).
- Accounts are in `accounts.json` in the user config folder,
  `~/.config/drivetek-connect-client` (Windows
  `%LOCALAPPDATA%\DrivetekConnect`); the agent name is "Drivetek Connect
  Linux".
- **Deliberate difference from Windows** (upstream's CLI): on Linux,
  companion mode only turns on when the desktop client is installed
  (`drivetek-connect-client` on PATH or the daemon socket exists), so
  standalone CLI users (servers) aren't locked out.
- Upstream's CLI was tested in containers with a static daemon harness;
  `up` through companion mode against a real server is untested.

The app had its own `drivetek-connect ssh` from 1.1 to 1.4 (`sshcmd/`); it
went in 1.5 when the CLI fork took the `drivetek-connect` name.

## Names and paths

`drivetek-connect-client` everywhere on Linux (binary, package, service,
`/var/lib`, `/var/log`, `/etc`, `/run`, `~/.config`, `~/.local/state`) because
the CLI fork owns `drivetek-connect` and `drivetek-connect-cli` (with a
conflicting `accounts.json`). Until 1.4 these were `drivetek-connect`; see the
migration in [architecture.md](architecture.md#names-before-14-migration).
Binary `/usr/bin/drivetek-connect-client` (packages) or `/usr/local/bin`
(tar.gz, `make install-linux`). X11 `WM_CLASS` is `drivetek-connect` /
`Drivetek-connect` (desktop file `StartupWMClass=drivetek-connect`): it kept
its pre-1.5 name because a running GNOME Shell keeps the old extension code,
which finds the popup by it, until the user signs out (`ui/app_linux.go`). Desktop
entry `drivetek-connect-client.desktop`; icon `drivetek-connect-client` (256px PNG). User agent
`drivetek-connect-linux-<version>` (server doesn't parse it). OS display name "Linux".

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
