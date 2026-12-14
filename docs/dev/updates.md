# Updates (Windows and Linux)

Both platforms share: the signed manifest format, version comparison, the
update state machine (`managers/updatestate.go`), the silent
auto-download-and-install feature, the UI update window and Settings
toggle. They differ in how a package is downloaded and installed.

## Signed manifest

`latest.sig` is signify's embedded format (`signify -S -e`):
```
untrusted comment: ...                      ← not signed
<base64 Ed25519 signature (10-byte header + 64 bytes)>
<b2sum-256 hex>  <file name>  <download location>     ← signed text, one line per file
...
```
`updater/signify.go` `readFileList` verifies with `releasePublicKeyBase64`
(`updater/constants.go`, a `var` so test builds can override it via
`-ldflags -X`). **Any edit to a line, including the URL, breaks the
signature**; re-sign with `scripts/sign-manifest.sh signing-keys/release.sec
[dir]`. Keys: `signing-keys/release.{pub,sec}` locally (gitignored), CI secret
`UPDATE_SIGNING_KEY`. Same key for Windows and Linux.

`findCandidate` (`updater/versions.go`) picks, of the files matching this
machine's `candidatePattern()`, the one with the highest version (numeric dot
parts only; each part parsed as uint16), if that is newer than `version.Number`:
- Windows: `drivetek-connect-<arch>-<ver>.msi` (`drivetek-connect-amd64-…`).
- Linux: `drivetek-connect-client-<goarch>-<ver>` + `.deb` / `.rpm` / `.pkg.tar.zst`
  according to `/usr/share/drivetek-connect-client/package-format` (`deb`, `rpm`,
  `archlinux`, `aur`). AUR and hand-installed copies look at `.deb` entries
  just to learn the latest version.

Note: an `-rc.N` version (from an rc tag) won't parse as numeric in
`versionNewerThanUs`, so rc builds can't be compared. Release manifests should
list plain X.Y files.

Download location: absolute URL, or a path relative to the update server.
Manifests point at the GitHub release assets,
`https://github.com/t1nk333r/drivetek-connect-desktop/releases/download/dtc-<ver>/<file>`
(`scripts/generate-manifest.sh`, `scripts/generate-linux-manifest.sh`,
override with `DOWNLOAD_LOCATION_TEMPLATE`).

### Copies from before 1.5 (Linux)

Until 1.4 the Linux package was `drivetek-connect`, and those versions look
for `drivetek-connect-<goarch>-<ver>.(deb|rpm|pkg.tar.zst)` in
`linux-client/latest.sig`. From 1.5 the package is `drivetek-connect-client`,
which breaks/replaces (deb), obsoletes (rpm) or conflicts with and replaces
(Arch) `drivetek-connect` < 1.5. So that they keep updating,
`scripts/generate-linux-manifest.sh` lists every package a second time under
the old name, in the same signed manifest (same key):

| 1.4 install | Manifest line it matches | Downloads | Installs with | Result |
| --- | --- | --- | --- | --- |
| deb | `drivetek-connect-<arch>-1.5.deb` | `drivetek-connect-client-<arch>-1.5.deb` (same hash) | `apt-get install -y <file>` | apt removes `drivetek-connect` (Breaks) and installs `drivetek-connect-client`. The `dpkg -i` fallback (no apt-get) refuses. |
| rpm | `drivetek-connect-<arch>-1.5.rpm` | `drivetek-connect-client-<arch>-1.5.rpm` (same hash) | `dnf`/`zypper`/`yum install`, `rpm -U` | Obsoletes replaces `drivetek-connect`. |
| Arch | `drivetek-connect-<arch>-1.5.pkg.tar.zst` | the **bridge** package of that name (`packaging/linux/arch-bridge/`) | `pacman -U --noconfirm <file>` | an upgrade of `drivetek-connect` to the bridge (1.4.99), which starts the new service and then runs `pacman -U --noconfirm --ask=4` on the real package it carries, which removes the bridge. |

`pacman -U --noconfirm` answers no to removing a conflicting package, so 1.4
can't install `drivetek-connect-client` directly on Arch; 1.5 and later pass
`--ask=4` (answer yes to that question) and need no bridge. In every case the
new package's postinstall stops and disables the old `drivetek-connect.service`
first (rpm installs before it removes, so the old daemon would still run),
which saves the old daemon's restart state, and moves `/var/lib` and
`/var/log/drivetek-connect` to `drivetek-connect-client`; the new daemon reads
the updater's `restart-ui-after-update` there and reopens the UIs. Keep
publishing the old-name lines and the bridge for as long as 1.4 copies may be
out there. Windows needs nothing: the MSI name, UpgradeCode, services and
folders didn't change.

## Update server

GitHub Pages of this repository, deployed by the release workflow with
actions/deploy-pages (Pages source "GitHub Actions", `github-pages`
environment limited to `dtc-*` tags; no branch):
`https://t1nk333r.github.io/drivetek-connect-desktop/` (`updater/constants*.go`)
with `windows-client/latest.sig`, `linux-client/latest.sig`,
`linux-client/version.json` and `get-linux.sh`. The release workflow
(`.github/workflows/drivetek-release.yml`) publishes them; see `DRIVETEK.md`.

`updateBaseURL` (Linux, `-ldflags -X`) replaces scheme+host for test builds.

Both platforms treat a non-2xx answer as an error and refuse a manifest over
512 KiB (`readLimited`, `checkHTTPStatus` in `updater/update.go`).
`get-linux.sh` refuses to install a package whose sha256 it can't check
(older `--version`, `version.json` unreachable, no sha256 tool) unless run
with `--insecure-skip-verify`.

## State machine (`managers/updatestate.go`, shared)

```
Unknown ──check finds newer──▶ FoundUpdate
FoundUpdate ──auto-download wanted, staged──▶ UpdateDownloaded
UpdateDownloaded ──7 days not installed──▶ InstallReminder   (hourly ticker)
UpdatesDisabledUnofficialBuild (Windows unsigned builds)
```
`HasUpdate()` is true for Found/Downloaded/Reminder. `checkForUpdates`
loop: optional boot jitter 2–5 min (`services.StartedAtBoot`, Windows only),
check, stage if `autoDownloadUpdatesWanted()`, notify UIs on change, sleep
`UpdateCheckInterval` (default 24h, min 1h) ±5%. Errors retry after 4–6 min,
then 25–30 min. Disabled entirely by machine config `autoUpdateChecksEnabled:
false`.

UI side (`ui/ipcevents.go`, `ui/update.go`): `userUpdateState` maps
Downloaded/Reminder to FoundUpdate for a user who hasn't turned on
auto-download themselves (another user's toggle can stage it). Found → one
toast per session; Reminder → update window. UpdateDownloaded is silent.

## Silent auto-download and install

Origin: Windows commit `d1d82ba` "add auto download and install update option"
(on main), merged into the Linux branch 2026-11-06 and ported so Linux behaves
the same.

Setting: `autoDownloadUpdatesEnabled` (default false) in machine or user
`drivetek-connect.json`, toggled in Settings > General (greyed out with instructions on
AUR/hand-installed Linux builds). `autoDownloadUpdatesWanted()` = not a manual
install && (machine config on || **any signed-in user's** config on).
Turning it on calls IPC `AutoDownloadUpdatesTurnedOn` → download now. From a
standard user it counts only if that user's own merged config
(`sessionAutoDownloadUpdates`) has it on; otherwise it is ignored.

Staging (`updater/staged_*.go`): download to `pending.<ext>.part`, verify hash,
commit `pending.<ext>` + `pending.sig` (the manifest it came from; old manifest
removed first so a half pair is never valid). Directory must be trusted
(Linux: `/var/lib/drivetek-connect-client/updates`, root-owned, not group/other
writable, else replaced; Windows: `%ProgramData%\DrivetekConnect\updates` owned by
SYSTEM/Admins). Re-verified (signature + hash + still newer) right before
install. `LoadStagedUpdate()` at manager start keeps a valid staged update and
deletes everything else (including the just-installed one).

`installStagedUpdate(session, launch, onFailure)` runs only if a staged update
exists and that session/UID has auto-download on (session 0 = machine or any
user). It stops active tunnels, installs, and queues UI relaunches. If an
install is already running, launches are queued. On failure: the staged files
are discarded (so it isn't retried every quit; the next check re-downloads),
state goes back to FoundUpdate, and held-back UIs launch on the old version.
Exception (Linux): if systemd is shutting down (`systemctl is-system-running`
= `stopping`), `installStaged` refuses before touching the files, so they stay
on disk and the next daemon start installs them.

### Install triggers

| Trigger | Windows (`service_windows.go`) | Linux (`daemon_linux.go`) |
| --- | --- | --- |
| User quits Drivetek Connect | UI exits, session still alive, Always-On off, no other session's UI → silent msiexec | UI detaches, Always-On off, after 2s `loginctl` says user active/online, no other UI attached → silent install |
| UI launch | `goStartProcess`: no other UI → install with msiexec progress on that desktop instead of launching; new service launches the UI | attach replies `attachUpdating` (3); UI runs `ui.RunInstallingUpdate` ("Updating Drivetek Connect…" window), polls `Q` every 2s (≤15 min), then `syscall.Exec`s itself so the new binary runs |
| Manager start (boot) | install before launching any UI | install before any attach succeeds |
| Always-On relaunch | relaunch path installs first | keepalive launch goes through the attach path |
| Sign-out / reboot / shutdown | never | never (logind check; shutdown check) |
| Manual "Install Update" | admin (UAC token) if nothing staged; **anyone** if staged | admin (root/sudo/wheel/admin) if nothing staged; **anyone** if staged (same as quitting) |

For a standard user `Update` is refused while another user has a UI attached
or a tunnel of theirs running (`otherUsersActive`), since the update
disconnects everyone; then it checks and takes the staged update in one locked
step (`takeStagedUpdate`) and is refused when none is staged, before
`prepareUpdateRestart`. If `DownloadVerifyAndExecute` then refuses (an update
already in progress, a build that can't update itself, no elevation), its
error comes right after "Initializing", before any install step touches the
staged files, and `putBackStagedUpdate` returns the staged update. On Windows the update runs with its own duplicate of
the administrator's elevated token (`holdUpdateToken`), closed when the update
reports completion or an error, since the UI's token is closed when the UI
exits.

## Windows install path

`updater/downloader_windows.go`: WinHTTP to the update server, Authenticode
check of the MSI (`authenticode_windows.go`), `msirunner_windows.go` runs
msiexec: `/qb!-` (basic progress, no cancel) for manual installs, `/qn /norestart` silent for quit/boot,
`runMsiInSession` (SYSTEM, progress on the user's desktop) for launch. The MSI
stops/replaces the service; the new service relaunches UIs from the
restart-ui flag. Unsigned (unofficial) builds get
`UpdateStateUpdatesDisabledUnofficialBuild` (a `DRIVETEK_CONNECT_ALLOW_DEV_UPDATES`
override exists but is commented out).

## Linux install path (`updater/update_linux.go`)

- Download with Go `net/http` (UA `drivetek-connect-linux-<ver>`), 100 MiB cap, BLAKE2b
  check against the manifest.
- Install in a **transient systemd unit** so the package's postinst restarting
  `drivetek-connect-client.service` doesn't kill the install:
  `systemd-run --unit=drivetek-connect-client-update-<ts> --collect --wait --quiet
  --setenv=DEBIAN_FRONTEND=noninteractive --setenv=ZYPP_LOCK_TIMEOUT=300 -- <cmd>`.
  Errors name the unit: `journalctl -u drivetek-connect-client-update-<ts>`.
- Commands (`installCommand`):
  - deb: `apt-get install -y -o Dpkg::Options::=--force-confold -o DPkg::Lock::Timeout=300 <file>` (fallback `dpkg -i --force-confold`)
  - rpm: `dnf install -y --nogpgcheck` / `zypper --non-interactive install --allow-unsigned-rpm` / `yum install -y --nogpgcheck` / `rpm -U --replacepkgs`
  - Arch: wait up to 5 min for `/var/lib/pacman/db.lck` to go away, then `pacman -U --noconfirm --ask=4` (`--ask=4` lets it remove a pre-1.5 `drivetek-connect`)
- Packages aren't signed for the package manager; the signed manifest is what
  vouches for them. A system with pacman `LocalFileSigLevel = Required` will
  refuse the Arch package.
- Before a manual or staged install the daemon records which UIDs have a UI
  open (`prepareUpdateRestart` → `/var/lib/drivetek-connect-client/restart-ui-after-update`);
  the new daemon reopens them with `systemd-run --user --machine=<user>@.host`.
- The UI's update window shows progress; on Linux the "installing" phase is
  the small window shown while waiting.

### Manual-update installs (`updater.ManualUpdate`)

| `package-format` | Behavior |
| --- | --- |
| `deb`, `rpm`, `archlinux` | in-app updates (manual + silent) |
| `aur` (written by the AUR PKGBUILD) | notify only; window shows `yay -Syu drivetek-connect-client-bin` with Copy |
| missing (tar.gz, `make install-linux`, hand builds) | notify only; link to the latest GitHub release |

History: Arch originally was notify-only too (2026-10-30 decision). On
2026-11-05 the owner chose in-app updates for the release `.pkg.tar.zst`
(installed with `pacman -U`), because an AUR account couldn't be created
(registrations restricted), and kept AUR installs on notify-only so the app
and the AUR helper don't fight (`drivetek-connect-client-bin` conflicts with
`drivetek-connect-client`).

## Releasing an update

Push tag `dtc-X.Y`; `.github/workflows/drivetek-release.yml` builds the
packages (with the Arch bridge) and the MSI, makes and signs both manifests
(with the old-name Linux lines), publishes the GitHub release and then
deploys the channel to GitHub Pages. The Windows exe and MSI are signed in
jobs of their own, apart from the build and WiX jobs. See `DRIVETEK.md`.

## Testing updates

See [testing.md](testing.md#end-to-end-update-test-linux): test key + local
HTTP server via ldflags, packages for two versions, systemd containers for
Ubuntu (apt), Fedora (dnf), Arch (pacman). Last full run 2026-11-06: 22 checks
× 3 distros passed (quit, setting off, no logind session, launch, boot, corrupt
staged package rejected, non-admin with/without staged update, failure path).
