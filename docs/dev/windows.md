# Windows

The Windows client predates the Linux port; most shared code was written for
it first. The Linux port (2026-11) moved Windows-specific code into
`*_windows.go` files without changing behavior (verified by comparing symbol
tables of the old and new binaries), upgraded Wails beta.25 → v3.0.0, and made
the update key/server overridable via ldflags.

## Startup flow (`main_windows.go`)

Double-clicking `DrivetekConnect.exe` (no args):
1. `managers.RequestUILaunch()` writes the caller's session ID to
   `\\.\pipe\drivetek-connect-manager-ui-launch`. If the service is running it
   launches the UI in that session and this process exits. Standard users never
   need SCM access or UAC in this path.
2. If the pipe isn't there: open SCM. Access denied or service missing →
   re-run self elevated with `/installmanagerservice` (UAC prompt), which
   installs/starts the service (`managers.InstallManager`) and requests a UI
   launch with retry (15s). Both refuse, with a message box, when the exe is
   not inside Program Files (`managers.CheckManagerLocation`): the service runs
   it as SYSTEM, so a user-writable copy could later be swapped.
3. Service stopped → try `service.Start()`, falling back to an elevated
   `net start` (`cmd.exe` by its full System32 path). Then request the UI launch.

The service (`/managerservice`, `managers/service_windows.go`):
- Enables `SeTcbPrivilege` so `WTSQueryUserToken` works.
- `startProcess(session)`: gets the user token, determines admin-ness (elevated,
  linked token, or Administrators member), creates 3 pipes, calls
  `IPCServerListen(... elevatedToken, SID, session)`, launches
  `DrivetekConnect.exe /ui <fds>` with `CreateProcessAsUser` in the user's profile dir
  (`managers/uiprocess_windows.go`), waits for exit. For an admin with UAC, the
  service keeps the elevated linked token for IPC (admin actions) but starts
  the UI with the filtered token: an elevated UI would read its environment
  and WebView2 settings from places the unelevated user controls, a UAC
  bypass. Only when the session token is itself elevated (UAC off, built-in
  Administrator) does the UI run elevated.
- Always-On: if the UI exits while Always-On is set for that SID, relaunch it.
- On WTS logon: if the user has open-at-login or connect-at-start
  (`launchUIAtLoginForSession` reads that user's LOCALAPPDATA), wait for
  `explorer.exe` in the session (≤60s) so the tray icon can be added, then
  launch.
- On WTS logoff: kill that session's UI, stop tunnels the session started.
- At start: installs a staged update first if appropriate (see
  [updates.md](updates.md)), then relaunches UIs recorded before an update,
  then handles sessions already signed in.
- IPC `Quit` (inherited from wireguard-windows) sends on `quitManagersChan`,
  which stops the service **and uninstalls it** (`UninstallManager`). Nothing
  in the UI calls `IPCClientQuit` today; the tray Quit stops tunnels and exits
  the UI only, and the service keeps running. On Linux nothing reads
  `quitManagersChan` at all. Don't wire up IPC Quit without knowing this.

## Windows-only pieces

| Area | Files | Notes |
| --- | --- | --- |
| Service install/uninstall, tunnel services | `managers/install_windows.go` | Tunnel service name `DrivetekConnectTunnel$<name>`; Wintun driver DLL shipped in MSI |
| UI process creation | `managers/uiprocess_windows.go` | env block from token, inherited handles via `EXTENDED_STARTUPINFO_PRESENT` |
| Named pipes | `managers/ui_launcher_windows.go`, `managers/cli_secrets_pipe_windows.go` | SDDL `D:(A;;GA;;;WD)` (Everyone); ui-launch and ui-action refuse a session other than the caller's (`pipeClientSessionID`); CLI secrets identifies caller by client PID → token SID. The OLM pipe allows only SYSTEM, Administrators and the tunnel's owner SID |
| Data folder | `config/secure_windows.go` | The manager service locks `%ProgramData%\DrivetekConnect` at startup, before logging: Users read, `Tunnels` SYSTEM+Admins only, `logs` create-and-append for Users; entries not owned by SYSTEM/Admins, or reparse points, are renamed `*.untrusted-<time>` |
| Admin token | `managers/token_windows.go` | `userToken = windows.Token` |
| Secrets | `managers/secretstore/dpapi_windows.go`, `filestore_windows.go` | DPAPI as SYSTEM; dir/file SDDL SYSTEM+Admins only |
| Credential Manager migration | `secrets/migrate_windows.go` | moves old Credential Manager entries into the service store |
| CLI install | `managers/cli_installer_windows.go` | downloads CLI release (shared lookup in `managers/cli_release.go`) and runs its installer |
| Elevation | `elevate/` | `ShellExecute` runas; `doas_windows.go` runs as SYSTEM |
| Updater | `updater/downloader_windows.go`, `msirunner_windows.go`, `staged_windows.go`, `authenticode_windows.go`, `winhttp/` | WinHTTP download, Authenticode check, msiexec |
| Tray | `ui/tray_windows.go` | Wails systray; popup primed off-screen at startup (`primeTrayWindow`); WebView2 draws a stale frame when shown, so the popup opens off-screen at -32000, draws, then moves (`trayOpensOffscreen = true`) |
| Toasts | `ui/toastactivation_windows.go` | COM activation launches a new process that forwards the action over the ui-action pipe |
| WebView2 | `ui/webview2_windows.go`, `ui/app_windows.go` | `checkWebView` → `ErrWebView2Missing` → message box with download link; profile in `%LOCALAPPDATA%\DrivetekConnect\WebView2` |
| Dialogs | `ui/dialogs_windows.go` | MessageBoxW |
| Dark mode | `ui/darkmode_windows.go` | registry `AppsUseLightTheme` |
| Official build check | `version/official_windows.go` | Authenticode signer CN "Fossorial" (not a security boundary) |
| Resources | `drivetek-connect.manifest`, `rsrc.syso` (generated by `make rsrc`) | Wails loads the app icon from icon group resource ID 3 |

`allowTaskbarCreated` (`ui/app_windows.go`) lets the elevated-or-not UI receive
`TaskbarCreated` so the tray icon comes back after Explorer restarts.

## MSI (`drivetek-connect.wxs`, WiX 5)

- Installs `DrivetekConnect.exe`, `wintun.dll`, icons, desktop + start menu shortcuts.
- `ServiceInstall` `DrivetekConnectManager` (auto start, `/managerservice`), started on
  install, stopped on install/uninstall, removed on uninstall.
- `MajorUpgrade` (downgrades refused). `Version` comes from `-d Version=X.Y.Z`
  (numeric only; CI strips `-rc.N`).
- Custom actions: `UninstallCleanup` runs `DrivetekConnect.exe /uninstallcleanup` as
  SYSTEM on removal (not upgrade), after `StopServices`, to take the DNS block
  page CA out of LocalMachine\ROOT and delete its key in
  `%ProgramData%\olm\blockpage`.
- Custom actions: install WebView2 via bootstrapper when not present
  (registry search for machine/user WebView2), clean up an orphaned manager
  service from older installs (`WixToolset.Util.wixext`).
- Build by hand: `scripts\build-msi.bat 1.0.3` on Windows.

## Release (CI: `.github/workflows/drivetek-release.yml`)

Tag `dtc-X.Y` → `windows-build` (Ubuntu) cross-compiles `DrivetekConnect.exe`
(`-H windowsgui`, `production` tag); `windows-msi` (windows-latest) fetches
Wintun (pinned SHA256) and the WebView2 bootstrapper (Microsoft signature
checked), builds `drivetek-connect-amd64-X.Y.msi` with WiX 5.0.2 from
`drivetek-connect.wxs`, and signs the exe and MSI only when a code signing
certificate is configured; `release` makes and signs `windows-latest.sig`;
`publish-channel` puts it on `gh-pages` as `windows-client/latest.sig`. See
`DRIVETEK.md` and [updates.md](updates.md#update-server). Upstream's
`windows.yml` (DigiCert signing, `windows-X.Y.Z` tags) was removed.

The 1.5 rename changed nothing a Windows install updates by: the MSI name,
UpgradeCode, component GUIDs, services, pipes and folders were Drivetek's
already. The WiX element IDs were renamed, which a major upgrade allows. The
config file, logs and DPAPI entries are migrated at startup (see
[architecture.md](architecture.md#names-before-14-migration)).

## Adding a Windows feature: checklist

- Put Win32/registry/service code in a `_windows.go` file, and give Linux a
  same-named stub or real implementation in `_linux.go` (even if it just
  returns an error), so shared code compiles on both.
- If the manager needs to read something per-user, use the session's token
  (`localAppDataForSession`), never the service's env.
- Admin-only actions: check `s.elevatedToken != 0` in the `ManagerService`
  method; on Linux the same field means root/sudo/wheel/admin.
- Cross-compile check from Linux: `GOOS=windows go vet -unsafeptr=false ./...`
  and `GOOS=windows go build -tags production -o /dev/null .`. Nobody can run
  Windows from this Linux machine, so ask the owner to smoke-test behavior.
- Frontend strings: `isLinux` in `ui/frontend/src/lib.ts` (user-agent test)
  switches wording, so Linux text doesn't mention Windows. Check both before
  changing user-facing text. The UI imitates the macOS client's look and
  flows (many comments reference macOS Swift files).
