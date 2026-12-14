# Windows

The Windows client predates the Linux port; most shared code was written for
it first. The Linux port (2026-11) moved Windows-specific code into
`*_windows.go` files without changing behavior (verified by comparing symbol
tables of the old and new binaries), upgraded Wails beta.25 → v3.0.0, and made
the update key/server overridable via ldflags.

## Startup flow (`main_windows.go`)

Double-clicking `DrivetekConnect.exe` (no args):
1. `managers.RequestUILaunch()` writes the caller's session ID to
   `\\.\pipe\ProtectedPrefix\Administrators\DrivetekConnect\manager-ui-launch`.
   If the service is running it
   launches the UI in that session and this process exits. Standard users never
   need SCM access or UAC in this path.
2. If the pipe isn't there: open SCM. Access denied or service missing →
   re-run self elevated with `/installmanagerservice` (UAC prompt), which
   installs/starts the service (`managers.InstallManager`) and requests a UI
   launch with retry (15s). Both refuse, with a message box, when the exe is
   not inside Program Files (`managers.CheckManagerLocation`): the service runs
   it as SYSTEM, so a user-writable copy could later be swapped. The check
   and the service registration use the exe's final path
   (`GetFinalPathNameByHandle`), so no junction in the path the exe was
   started through ends up in the service's command line.
3. Service stopped → try `service.Start()`, falling back to an elevated
   `net start` (`net.exe` by its full System32 path, run in System32). Then
   request the UI launch.

The service (`/managerservice`, `managers/service_windows.go`):
- First secures `%ProgramData%\DrivetekConnect` (`config.SecureSystemDirs`,
  see Data folder below). If that fails it doesn't run at all: it writes why
  to the Application event log (source `DrivetekConnectManager`) and stderr,
  not to its log file, which is in the folder it couldn't secure, and exits
  with code 1. The log is opened by handle (`logfile_windows.go`), refusing
  a reparse point or hard link, since users can create files in `logs`.
- Gives its own service SYSTEM+Administrators-only permissions
  (`RestrictManagerService`, also done by `InstallManager`; the MSI creates
  it that way too, see below): Windows' default lets every user open it, and a handle held open keeps a deleted
  service, so a repair or upgrade couldn't reinstall it. No standard user
  needs it: the UI and CLI use the pipes, and only an elevated process opens
  the SCM (`main_windows.go`).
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
  (`launchUIAtLoginForSession`, which reads that user's config with
  `sessionUserConfig`), wait for `explorer.exe` in the session (≤60s) so the
  tray icon can be added, then launch. `sessionUserConfig` takes the folder
  from the user's profile directory (`<profile>\AppData\Local`, not
  LOCALAPPDATA from their environment, which their own registry sets),
  requires a plain drive-letter path (`config.CheckLocalDrivePath`: no UNC,
  `\\?\`, `\\.\` or device names) and opens the file while impersonating the
  user (`asSessionUser`), so a junction or link there gets only the user's
  access and no network login as the computer.
- On WTS logoff: kill that session's UI, stop tunnels the session started.
- At start: installs a staged update first if appropriate (see
  [updates.md](updates.md)), then relaunches UIs recorded before an update,
  then handles sessions already signed in. A staged install set off by a
  UI launch or quit is held back while another user's UI or signed-in
  user's tunnel is running (`otherUsersActiveForSession`).
- At start it also stops and removes any running tunnel service whose
  config names no owner (`stopUnownedTunnels`): only versions before owners
  start those, and after an upgrade no UI could reach or stop one. Once
  (marker `blockpage\old-ca-removed`), at a start with no tunnel running, it
  takes the pre-1.7 block page CA out of the trusted roots
  (`removeOldBlockPageCA`): `blockpage.Uninstall` on `%ProgramData%\olm\blockpage`.
  That removes every olm CA by subject, the current one too; the next tunnel
  re-adds the current one, which olm would otherwise never do while it is
  trusted, so the old one would stay.
- IPC `Quit` (inherited from wireguard-windows) sends on `quitManagersChan`,
  which stops the service **and uninstalls it** (`UninstallManager`). Nothing
  in the UI calls `IPCClientQuit` today; the tray Quit stops tunnels and exits
  the UI only, and the service keeps running. On Linux nothing reads
  `quitManagersChan` at all. Don't wire up IPC Quit without knowing this.

## Windows-only pieces

| Area | Files | Notes |
| --- | --- | --- |
| Service install/uninstall, tunnel services | `managers/install_windows.go` | Tunnel service name `DrivetekConnectTunnel$<name>`; Wintun driver DLL shipped in MSI. Tunnel and manager services get a DACL for SYSTEM and Administrators only (`serviceSDDL`), set right after `CreateService` and on any existing one found, since a handle anyone holds open keeps a deleted service, and its name, around. When the old tunnel service is still marked for deletion (already, or after a 30 s wait), the new one is created as `DrivetekConnectTunnel$<name>~<random hex>`; `tunnelServiceNames`/`openTunnelService` find either, so running, stop, uninstall and cleanup cover both. `CheckManagerLocation` also checks, by handle, that the exe, every entry in its folder (`wintun.dll` included) and each folder up to Program Files is owned by SYSTEM, Administrators or TrustedInstaller, and that only those (or OWNER RIGHTS) are allowed to write, append, delete, or change its DACL or owner (inherit-only entries skipped) |
| UI process creation | `managers/uiprocess_windows.go` | env block from token, inherited handles via `EXTENDED_STARTUPINFO_PRESENT` |
| Named pipes | `managers/ui_launcher_windows.go`, `managers/cli_secrets_pipe_windows.go` | All four are under `\\.\pipe\ProtectedPrefix\Administrators\DrivetekConnect\` (`manager-ui-launch`, `manager-ui-action`, `manager-cli-secrets`, `olm`), where only SYSTEM and administrators can create pipes, so no user can take a name first. The manager pipes' SDDL is `D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;0x12019b;;;WD)`: Everyone may read and write but not create another instance (FILE_APPEND_DATA, part of GW on a pipe) or change the DACL or owner, so clients dial with `GENERIC_READ|FILE_WRITE_DATA` (`managerPipeClientAccess`; the CLI fork must use the same for cli-secrets) and refuse a pipe not served by SYSTEM (`tunnel.CheckPipeServedBySystem`). ui-launch and ui-action refuse a session other than the caller's (`pipeClientSessionID`); ui-action and CLI secrets also identify the caller by client PID → token SID (time taken right after Accept, to refuse a reused PID), and ui-action requires that SID to be the session's user. The CLI fork dials the same cli-secrets and olm names. The OLM pipe allows only SYSTEM, Administrators and the tunnel's owner SID; the UI's `dialOLM` (`tunnel/olmsocket_windows.go`) also refuses a pipe whose server process isn't SYSTEM (or, when a standard user can't read that process's token, whose owner isn't SYSTEM or Administrators) |
| Data folder | `config/secure_windows.go` | The manager service locks `%ProgramData%\DrivetekConnect` at startup, before logging: Users read, `Tunnels` SYSTEM+Admins only, `logs` create-and-append for Users, OWNER RIGHTS entries so owning something never gives WRITE_DAC. Entries not owned by SYSTEM/Admins, reparse points and hard links are renamed `*.untrusted-<time>`, except a machine config (`drivetek-connect.json`, `pangolin.json`) that is a single-link file owned by an account in Administrators (an admin who edited it as themselves): its contents go into a new SYSTEM-owned file with the root's file DACL, and the original is set aside (`adoptAdminConfigFile`). The folder is found with `FOLDERID_ProgramData`, not `%PROGRAMDATA%`. All checks and DACLs go through handles opened on the entry itself (`FILE_FLAG_OPEN_REPARSE_POINT`) and nothing is propagated to existing children (files in `Tunnels` and `logs` are set one by one). An existing `updates` folder gets the updater's SDDL (`config.UpdatesDirSDDL`) and its files SYSTEM+Admins only. Files directly in the root (the machine-wide config, a legacy `pangolin.json`, the restart flag) get SYSTEM+Admins full, Users read, through their handles. `blockpage` (created if missing) is SYSTEM+Admins only; tunnels keep the DNS block page CA in `blockpage\ca` (olm's `BlockPageDir`, set in `tunnel/build.go`), not olm's default `%ProgramData%\olm\blockpage`, a tree users can create entries in. The `ca` level matters: olm restricts its CA folder's parent too, which must not be the root. Fails closed: if something can't be moved aside (each rename is retried for about 5s, and every stuck entry is listed, not just the first), or the root, `Tunnels` or `logs` isn't a SYSTEM/Admins-owned folder afterwards, the service doesn't run; the event log message names each path and says to close the app and delete or take ownership of it |
| Admin token | `managers/token_windows.go` | `userToken = windows.Token` |
| Secrets | `managers/secretstore/dpapi_windows.go`, `filestore_windows.go` | DPAPI as SYSTEM; dir/file SDDL SYSTEM+Admins only. `Credentials` and each user's folder are checked (folder, not a reparse point, SYSTEM/Admins owner) and get their SDDL again on every use; otherwise the store fails |
| Credential Manager migration | `secrets/migrate_windows.go` | moves old Credential Manager entries into the service store |
| CLI install | `managers/cli_installer_windows.go` | downloads CLI release (shared lookup in `managers/cli_release.go`) into a new SYSTEM-only folder in `%WINDIR%\Temp` and runs its installer with System32's `msiexec.exe`, as a copy of the administrator's elevated token (closed when done). Like the updater's msiexec, it gets a fixed environment (`updater.MsiexecEnv`: system values from the service, System32 PATH and ComSpec, TEMP `%WINDIR%\Temp`), not the one `CreateEnvironmentBlock` would build from the user's `HKCU\Environment` |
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
  install, stopped on install/uninstall, removed on uninstall. Its
  `PermissionEx` (`MsiLockPermissionsEx`, Windows Installer 5) creates it
  with `serviceSDDL`'s DACL, SYSTEM and Administrators only, so there is
  no window before its first start when any user can open it; the manager
  still re-applies it when it starts (an install from before this MSI).
- `MajorUpgrade` (downgrades refused). `Version` comes from `-d Version=X.Y.Z`
  (numeric only; CI strips `-rc.N`).
- Custom actions: `UninstallCleanup` runs `DrivetekConnect.exe /uninstallcleanup` as
  SYSTEM on removal (not upgrade), after `StopServices`, to take the DNS block
  page CA out of LocalMachine\ROOT (found by subject, wherever its key was)
  and delete its key in `%ProgramData%\olm\blockpage`, where versions
  before the move to `%ProgramData%\DrivetekConnect\blockpage\ca` kept it.
  The key is left alone if that folder or its parent isn't owned by
  SYSTEM/Administrators or is a link; the NRPT cleanup (and, on Linux, the
  DNS forwarding guard's removal) runs either way.
- Custom actions: install WebView2 via bootstrapper when not present
  (registry search for machine/user WebView2), clean up an orphaned manager
  service from older installs (`WixToolset.Util.wixext`): two `WixQuietExec`
  actions run `[System64Folder]sc.exe` stop and delete directly, only on a
  fresh install or major upgrade (`NOT Installed`), never a repair, which a
  standard user can start. Never run a
  command through `[%ComSpec]` or any `[%VAR]`: the installing user's
  environment sets them.
- Build by hand: `scripts\build-msi.bat 1.0.3` on Windows.

## Release (CI: `.github/workflows/drivetek-release.yml`)

Tag `dtc-X.Y` → `windows-build` (Ubuntu, no secrets) cross-compiles
`DrivetekConnect.exe` (`-H windowsgui`, `production` tag);
`windows-sign-exe` (windows-latest, `release` environment) signs it when a
code signing certificate is configured; `windows-msi` (windows-latest, no
secrets) fetches Wintun (pinned SHA256) and the WebView2 bootstrapper
(Microsoft signature checked) and builds `drivetek-connect-amd64-X.Y.msi`
with WiX 5.0.2 from `drivetek-connect.wxs` around the signed exe;
`windows-sign-msi` (`release` environment) signs the MSI, again only with a
certificate. Each runs on a fresh runner, so WiX and what it downloads never
share a machine with the certificate. Each job hands the next its files by
artifact name plus a SHA-256 list in its job outputs, which the next checks
first (`scripts/artifact-sums.sh`, `scripts/verify-artifact.sh`), since any
job can replace an artifact. `windows-sign-msi` also reads the unsigned MSI
read-only through msi.dll (`scripts/verify-msi.ps1`) and signs it only if it
holds the signed exe by hash, the pinned `wintun.dll` and WiX util DLL, and
custom actions, files, service (with its `MsiLockPermissionsEx` DACL) and
registry values exactly as
`drivetek-connect.wxs` at the tag declares them. Changing the `.wxs` needs no
change there unless it uses something the script doesn't check yet (it says
so); bumping WiX or Wintun means updating `WIX_UTIL_CA_X64_SHA256` and
`WINTUN_DLL_SHA256` in that job. `release` (`release` environment)
makes and signs `windows-latest.sig`; `publish-channel` deploys the update
channel site to GitHub Pages with actions/deploy-pages (`github-pages`
environment, no branch), where it is `windows-client/latest.sig`. See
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
- If the manager needs to read something per-user, find it from the
  session's token (`localAppDataForToken`) and open it while impersonating
  the user (`asSessionUser`, as `sessionUserConfig` does), never as SYSTEM
  and never from the service's or the user's environment.
- Admin-only actions: check `s.elevatedToken != 0` in the `ManagerService`
  method; on Linux the same field means root/sudo/wheel/admin.
- Cross-compile check from Linux: `GOOS=windows go vet -unsafeptr=false ./...`
  and `GOOS=windows go build -tags production -o /dev/null .`. Nobody can run
  Windows from this Linux machine, so ask the owner to smoke-test behavior.
- Frontend strings: `isLinux` in `ui/frontend/src/lib.ts` (user-agent test)
  switches wording, so Linux text doesn't mention Windows. Check both before
  changing user-facing text. The UI imitates the macOS client's look and
  flows (many comments reference macOS Swift files).
