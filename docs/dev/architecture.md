# Architecture

## One binary, several roles

The same executable runs in different roles depending on its arguments.

| Role | Windows (`DrivetekConnect.exe`) | Linux (`drivetek-connect-client`) |
| --- | --- | --- |
| Privileged manager | `/managerservice`, Windows service `DrivetekConnectManager`, LocalSystem | `--daemon`, systemd `drivetek-connect-client.service` (or OpenRC), root |
| Tunnel | `/tunnelservice <cfg>`, its own Windows service `DrivetekConnectTunnel$olm` | `--tunnel <cfg>`, child process of the daemon |
| UI | `/ui <r> <w> <ev>`, started *by the service* in the user's session with inherited pipe handles | no args, started *by the user* (menu, autostart); attaches to the daemon's socket |
| UI at login | service launches it at WTS logon if the setting is on | `--autostart` from `/etc/xdg/autostart`; exits unless open-at-login / connect-at-start |
| Installer helper | `/installmanagerservice` (after UAC) | none (packages install the service) |
| Toast click | COM activation (`ui.IsToastActivation`) | n/a |

Entry points: `main.go` (shared `runUI`), `main_windows.go`, `main_linux.go`.

The key inversion: **on Windows the service launches the UI** (it has
SeTcbPrivilege and uses `WTSQueryUserToken` + `CreateProcessAsUser`). **On Linux
a root daemon can't launch a GUI into a user's session**, so the UI starts as
the user and connects to the daemon. Both end up with the same three pipes and
the same gob IPC protocol, so everything above the transport is shared.

```
            Windows                                   Linux
  ┌──────────────────────────┐            ┌──────────────────────────────┐
  │ DrivetekConnectManager service  │            │ drivetek-connect-client --daemon     │
  │ (LocalSystem)            │            │ (root, systemd/OpenRC)       │
  │  ├ IPC server (gob)      │            │  ├ IPC server (gob, same)    │
  │  ├ secret store (DPAPI)  │            │  ├ secret store (root files) │
  │  ├ updater (MSI)         │            │  ├ updater (apt/dnf/pacman)  │
  │  └ named pipes:          │            │  └ /run/drivetek-connect-client/     │
  │     ui-launch, ui-action,│            │       manager.sock           │
  │     cli-secrets          │            │     ('U','A','S','Q' bytes)  │
  └──────┬───────────────────┘            └──────┬───────────────────────┘
         │ CreateProcessAsUser +                 │ UI dials socket,
         │ 3 inherited pipe handles              │ gets 3 pipe FDs via SCM_RIGHTS
  ┌──────▼───────────────────┐            ┌──────▼───────────────────────┐
  │ DrivetekConnect.exe /ui (user)  │            │ drivetek-connect-client (user)       │
  │  Wails + WebView2        │            │  Wails + WebKitGTK (XWayland)│
  │  tray: Wails systray     │            │  tray: own SNI / GNOME ext.  │
  └──────────────────────────┘            └──────────────────────────────┘
  Tunnel: Windows service per tunnel      Tunnel: child process per tunnel
  OLM API: …\DrivetekConnect\olm pipe     OLM API: /run/drivetek-connect-client/olm.sock
```

## Package map

| Package | Role | Per-OS files |
| --- | --- | --- |
| `main` | role dispatch, logging (`logger.go`, daily rotation, 3 days kept) | `main_windows.go`, `main_linux.go` |
| `api` | server HTTP client (session cookie, 401 → session expired) | – |
| `auth` | login flow, accounts, OLM credential lifecycle, device posture IPC | – |
| `config` | `drivetek-connect.json` user + machine config, accounts, paths, server client-settings, the 1.5 name migration | `paths_*.go`, `migrate_*.go` |
| `secrets` | UI-side `SecretManager`, talks to the manager over IPC | – |
| `managers` | the privileged side: IPC server/client, service/daemon, tunnel install, updates state, CLI install, CLI secrets, polkit | many `_windows`/`_linux` |
| `managers/secretstore` | on-disk secrets per OS user + account user | `filestore_*.go`, `dpapi_windows.go` |
| `tunnel` | tunnel config, `Manager` (UI side: connect, status polling over OLM API), `RunTunnelService` (tunnel side, wraps olm) | `run_*.go`, `olmsocket_*.go` |
| `fingerprint` | device posture + platform fingerprint (cached, refreshed every 3h by the manager) | `fingerprint_*.go` |
| `updater` | manifest check, signify verify, download, stage, install | `*_windows.go`, `*_linux.go` |
| `ui` | Wails app, tray popup, windows, bound services, menu model | many; see below |
| `ui/sni` | Linux StatusNotifierItem + dbusmenu over godbus | Linux only |
| `version` | `Number` (ldflags), user agent `drivetek-connect-<goos>-<ver>`, OS name | `os_*.go`, `official_windows.go` |
| `elevate` | Windows UAC ShellExecute / "doas" as SYSTEM | Windows only |
| `services` | `StartedAtBoot()` (boot jitter for update checks) | `boot_*.go` (Linux always false) |
| `icons` | embedded `.ico` files (orange/gray etc.) | – |

`ui/` per-OS split: `app_*.go` (Wails options, `beforeAppStart`), `tray_*.go`
(icon + popup hooks), `dialogs_*.go` (message boxes: Win32 vs GTK cgo),
`darkmode_*.go`, `toastactivation_windows.go`, `webview2_windows.go`, and
Linux-only `gtk_linux.go`, `shell_linux.go`, `wayland_linux.go`,
`plasmaclick_linux.go`, `gtk3_required_linux.go`.

## IPC protocol (UI ↔ manager)

Defined in `managers/ipc_client.go` (client + type enums) and
`managers/ipc_server.go` (server). Three unidirectional pipes:

1. UI → manager: method calls, gob-encoded `MethodType` followed by args.
2. manager → UI: return values (gob), errors as strings (`errToString`, "" = nil).
3. manager → UI events: `NotificationType` + payload, written to every
   attached UI (`notifyAll`). One-second write deadline.

`MethodType` and `NotificationType` are `iota` enums. **Append only**: UI and
manager of different versions can briefly talk during an update. Calls are
serialized by `rpcMutex` on the client.

Methods today: Quit, UpdateState, Update, StartTunnel, StopTunnel,
StopAllTunnels, IsCLIInstalled, InstallCLI, Get/Save/DeleteUserSecrets,
GetDevicePosture, CheckForUpdates, SetAlwaysOn, AlwaysOnEnabled, UpdateVersion,
AutoDownloadUpdatesTurnedOn. The UI asks AlwaysOnEnabled whenever it needs
the value, since the Linux daemon saves it and `--keepalive` can change it.

Notifications: ManagerStopping, UpdateFound, UpdateProgress, TunnelStateChange,
UIAction (carries a session ID; only the UI whose `currentSessionID()` matches
acts; on Linux the "session" is the UID).

`ManagerService` (one per attached UI) carries `clientUserKey` (Windows SID or
Linux UID string), `session` (Windows session ID or UID), and `elevatedToken`
(Windows: elevated token or 0; Linux: `uintptr` 1 if root or in
sudo/wheel/admin, else 0). `notifyAll(..., adminOnly)` skips non-admins.

Side channels outside the gob IPC:
- Windows named pipes, under
  `\\.\pipe\ProtectedPrefix\Administrators\DrivetekConnect\` (a prefix only
  administrators and SYSTEM can create pipes in, so no user can squat the
  names): `manager-ui-launch` (u32 session → 0 launching / 1 already running /
  2 no session), `manager-ui-action` (session, action → 0/1),
  `manager-cli-secrets` (CLI companion mode); the tunnel's OLM API is `olm`
  there. The manager pipes allow Everyone to
  connect; ui-launch and ui-action act only on the caller's own session
  (`GetNamedPipeClientSessionId`).
- Linux socket `/run/drivetek-connect-client/manager.sock` (0666, SO_PEERCRED checks):
  first byte `U` attach, `A` UI action, `S` CLI secrets, `Q` update status.
  See [linux.md](linux.md).

## Tunnel flow

1. UI `tunnel.Manager.Connect()` (`tunnel/manager.go`) builds a `tunnel.Config`
   from the active account, OLM credentials (via secrets IPC), the merged
   settings for the org, and exit node choice. Switching organizations
   while the tunnel is up stops it and connects again
   (`ReconnectForOrgSwitch`), so the manager applies the new org's settings;
   Always-On is left as it is.
2. It calls IPC `StartTunnel(config)`. The manager gathers the device
   posture again, while it fetches the server's settings (below)
   (`currentDevicePosture`: up to 1.5 s, else the cached one; with none
   cached yet up to 10 s, else the connect is refused with "try again in a
   minute"; one refresh at a time, shared by concurrent callers; the
   refresher starts with the service and a refresh runs when a UI attaches,
   so a connect rarely waits the minute Windows can take), takes `tunnelOwnershipLock`, checks the caller is still signed in
   to its session (`callerSignedIn`), attaches the posture (username swapped
   for the connecting user on Linux via `postureForClient`) and calls
   `tunnel.StartTunnel` → `InstallTunnel(configJSON)`. A running tunnel keeps
   the posture it started with: olm has no internal path to take a new one.
3. Windows: creates/starts service `DrivetekConnectTunnel$olm` running
   `/tunnelservice <cfg>`. Linux: writes `/run/drivetek-connect-client/tunnels/<name>.json`
   (0600) and starts `drivetek-connect-client --tunnel <path>` with `Pdeathsig=SIGTERM`.
4. The tunnel process runs olm (`tunnel/build.go`), which serves its HTTP API
   on the OLM socket, restricted (`RestrictAPI`): only `Config.Owner` (the UID
   or SID the manager took from the IPC caller), root or SYSTEM, and on
   Windows administrators get in, and `/connect` and `/metadata` are refused. The
   manager forces `Config.Name` to `DefaultTunnelName` and won't let a
   user replace or stop another signed-in user's running tunnel
   (`tunnelHeldByOther`, under `tunnelOwnershipLock`; the owner is `Owner` in
   the tunnel's config file, so the same user's other Windows session counts
   as the owner). It also drops any posture the client sent, and while the
   machine config sets `userSettingsDisabled` it replaces the client's tunnel
   settings with the machine's plus what the server manages, fetched by the
   manager itself (`enforceMachineTunnelSettings`), including the exit node
   the server locks. It refuses the tunnel then when the account's address
   isn't a plain `https://host[:port]` (`validateLockedEndpoint`; only a
   sanitized copy is logged) or the server's settings can't be fetched
   within 15 s; the MTU is always clamped to 576–9000. The UI polls status
   over that socket (`StartStatusPolling`, `GetOLMStatus`) and selects the
   gateway.
5. Stop: IPC `StopTunnel` → `UninstallTunnel` (Linux: SIGTERM, 30s, then
   kill; olm restores DNS and routes on SIGTERM).

Only one tunnel name is used in practice: `tunnel.DefaultTunnelName = "olm"`.

Quitting from the tray (`quit()` in `ui/actions.go`) clears Always-On (on
Linux that is the saved "pause" the keepalive honours, see
[linux.md](linux.md#always-on-keepalive-drivetek-managerskeepalive_linuxgo)), calls
IPC `StopAllTunnels`, then exits; it does **not** use the IPC `Quit` method
(legacy, see windows.md). If the UI goes away any other way (crash, killed,
update restart), the tunnel keeps running in the manager and the next UI
adopts it (`adoptRunningTunnel`, commit `5ea5fa9`). Signing out of the
account stops it. There is one tunnel name machine-wide, so on a
multi-user Linux box only one user can be connected at a time, and
`StopAllTunnels` stops it regardless of who started it. On Windows, a session logoff stops
tunnels that session started (`stopSessionTunnels`); **Linux has no
equivalent yet** (see [history.md](history.md#known-gaps)).

## UI process

`ui.Run` (`ui/app.go`) creates the Wails app with bound services
(`ui/services.go`: Menu, Settings, Status, Logs, Login, Accounts,
Onboarding, App, Update, CLI, notifier), sets up the tray, registers IPC
callbacks (`ui/ipcevents.go`), then on start: shows startup warning, refreshes
tray, checks for updates, adopts a running tunnel, then onboarding or
Always-On resume or auto-connect.

Windows are routes of one page: `#/tray`, `#/settings`, `#/onboarding`,
`#/cli`, `#/update` (`ui/frontend/src/main.tsx`). The tray popup is a frameless
transparent window that renders `MenuState` (built in Go: `ui/menu.go`
`buildMenuState` from `ui/state.go` `collectMenuInputs`) and posts clicks back
as item IDs (`invokeMenuItem` in `ui/actions.go`). Go pushes state with Wails
events (`menu:state`, `status:update`, `logs:append`, `update:state`, ...;
names in `ui/state.go`).

The same menu model and frontend serve Windows, KDE, XFCE and GNOME. The only
per-platform menu duplication is the one-item right-click "Quit Drivetek Connect" menu
(`ui/tray_windows.go`, `ui/tray_linux.go`, GNOME `extension.js`).

## Configuration layers

`drivetek-connect.json` exists at two levels with the same schema (`config.Config`):

| | Windows | Linux |
| --- | --- | --- |
| Machine (`SystemConfig`, adds `logLevel`) | `%ProgramData%\DrivetekConnect\drivetek-connect.json` | `/etc/drivetek-connect-client/drivetek-connect.json` |
| User | `%LOCALAPPDATA%\DrivetekConnect\drivetek-connect.json` | `~/.config/drivetek-connect-client/drivetek-connect.json` |

Merge: machine first, user overrides (`mergeConfig`). When the machine config
sets `userSettingsDisabled`, the user file keeps only its own state (the user
layer in `userOnlyLayer`: folded sections, onboarding progress, each org's exit
node), and the machine's `userSettingsDisabled` and
`autoDownloadUpdatesEnabled` always win, and `userSettingsDisabled` is
machine-only (ignored in, and removed from, the user file). Saving writes only
the user's own layer, never machine values, and only fields that changed
(`ConfigManager.Update` applies a change under the lock); the file is written
atomically (temp file, fsync, rename), through a symlink to its target (a
relative link resolves against the real folder the link is in). A user
file that can't be read is left alone and, on the next save, kept as
`<name>.broken-<time>`; `accounts.json` gets the same atomic write and
broken-file handling. The privileged readers (the Windows service and the
Linux daemon, below) refuse a symlinked user config that the UI follows,
so for them a linked file's per-user settings (automatic update downloads,
opening at sign-in) fall back to the machine config; the UI logs a warning
when its config is a link. A server-pushed MTU outside 576–9000, or a DNS server
that isn't an IP address, is ignored.
The Windows service reads a user's file while impersonating them, from their
profile folder, never a UNC or device path (`config.CheckLocalDrivePath`).
Some keys are machine-only
in effect because they're read via `LoadSystemConfig()` directly:
`autoUpdateChecksEnabled`, `checkForUpdatesButtonEnabled`,
`updateCheckIntervalSeconds` (min 3600), `logLevel`. Per-org overrides live in
`orgs.<orgId>`; precedence when connecting is server client-settings (`GET
/org/:orgId/my-client-settings`) > org section > global
(`config/clientsettings.go` `EffectiveSettings`). The server's settings are
re-fetched on every connect (`tunnel.Manager.buildConfig`); by the settings
window when it opens or its Connection tab is selected
(`SettingsService.Refresh`, whose return value is used instead of an event
so it can't be missed while the window loads); every 10s while that tab is
showing (`ui/settings.go` `pollServerSettings`, told about the selected tab by
`SettingsService.SetSettingsActive`, pushing changes with `settings:changed`);
and after the account or org changes (`refreshSettingsForCurrentOrg`), so the
window shows, and saves to, the new org.

The settings window splits app-wide settings (General tab: start at login,
connect at start, updates) from tunnel settings (Connection tab). An org uses
the tunnel settings for all organizations until the user clicks "Use Own
Settings" (`SettingsService.UseOwnSettings` → `GiveOrgOwnSettings`), which
copies every one of them into `orgs.<orgId>` so nothing changes and later
global edits don't reach it. While an org has its own settings
(`OrgConfig.HasOwnSettings`), Connection tab changes are saved only for it;
"Reset…" (`ResetOrg` → `ResetOrgConfig`) clears them but keeps the org's exit
node, match domains and prefer-local-routes. There is no per-change prompt.
`userSettingsDisabled` locks both tabs.

The privileged process must read a user's config **for that user** (it can't use
its own env): Windows reads `<profile>\AppData\Local\DrivetekConnect`, the
profile folder coming from the session token's profile directory
(`localAppDataForToken`, which must be a plain local path), not the user's
own `LOCALAPPDATA`, and opens the file while impersonating the user
(`sessionUserConfig`, `config.ReadUserConfigIn`); Linux reads `~user/.config/drivetek-connect-client/drivetek-connect.json`
safely with `O_NOFOLLOW`, regular file owned by that UID, 1 MiB cap
(`managers/autoupdate_linux.go` `readUserConfig`).

## Other paths

| | Windows | Linux |
| --- | --- | --- |
| Logs (manager, tunnels) | `%ProgramData%\DrivetekConnect\logs\drivetek-connect.log` | `/var/log/drivetek-connect-client/drivetek-connect.log` |
| Logs (UI) | same file | `~/.local/state/drivetek-connect-client/logs/drivetek-connect.log` |
| Secrets | `%ProgramData%\DrivetekConnect\Credentials\<SID>\<userId>.secrets.dpapi` (SYSTEM+Admins ACL, DPAPI) | `/var/lib/drivetek-connect-client/credentials/<uid>/<userId>.secrets.json` (root-only) |
| Staged update | `%ProgramData%\DrivetekConnect\updates\pending.msi` + `pending.sig` | `/var/lib/drivetek-connect-client/updates/pending.<ext>` + `pending.sig` |
| Relaunch-after-update list | restart-ui flag file (updater) | `/var/lib/drivetek-connect-client/restart-ui-after-update` (UIDs) |
| Runtime | named pipes | `/run/drivetek-connect-client/` (manager.sock, olm.sock, tunnels/) |
| WebView data | `%LOCALAPPDATA%\DrivetekConnect\WebView2` | WebKitGTK default |

The Logs tab shows the manager/daemon log on Linux (where tunnel problems show
up), not the UI log.

## Names before 1.5 (migration)

Until 1.4 the Linux binary, package, service and folders were
`drivetek-connect` (now the CLI fork's name), the config file `pangolin.json`,
the log `pangolin.log` and the DPAPI description `Pangolin:<SID>:<id>`.
`config/migrate*.go` moves them once, idempotently, logging each step
("Migration to the new names: ..."), before the log file opens:

| | Who | What |
| --- | --- | --- |
| Linux daemon | `config.MigrateSystemNames` from `main_linux.go` (`--daemon`) | waits up to 15 s for an old daemon on `/run/drivetek-connect/manager.sock`; merges `/var/lib/drivetek-connect` and `/var/log/drivetek-connect` into `…-client` (an entry the new folder has wins; the old package's `.removed` marker is dropped); renames the logs; moves `/etc/drivetek-connect/pangolin.json` to `/etc/drivetek-connect-client/drivetek-connect.json`, leaving anything else in `/etc`; removes a stale `/run/drivetek-connect` |
| Linux UI | `config.MigrateUserNames` (no arguments or `--autostart`) | moves only the app's files (`accounts.json`, `pangolin.json`→`drivetek-connect.json`, `fingerprint_cache.json`, `gnome-extension-enabled`) from `~/.config/drivetek-connect`, and `logs/`, `drop-received.json` from `~/.local/state/drivetek-connect`; other files stay (the owner keeps release signing keys in `~/.config/drivetek-connect`); removes the old bar-widget `drop.json` |
| Windows service | `config.MigrateSystemNames` (`/managerservice`) | `%ProgramData%\DrivetekConnect\pangolin.json` and the logs |
| Windows UI | `config.MigrateUserNames` (`/ui`) | `%LOCALAPPDATA%\DrivetekConnect\pangolin.json` |
| Windows secrets | `secretstore.Store.Load` | a file with the old DPAPI description decrypts and is written again with `drivetek-connect-client:<SID>:<id>` |

Until a user's UI has run, readers fall back to the old file
(`config.UserConfigFileFor`, `configFileIn`, `systemConfigPath`). The
packages' postinstall does the `/var/lib`, `/var/log` and `/etc` part too,
after stopping the old service, so the old daemon's restart state comes
along (see [linux-packaging.md](linux-packaging.md)).
