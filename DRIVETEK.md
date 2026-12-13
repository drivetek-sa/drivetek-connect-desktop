# Drivetek Connect (Windows and Linux)

A rebranded build of the [Pangolin client for Windows and Linux](https://github.com/fosrl/windows-linux)
(AGPL-3.0, © Fossorial, Inc.) for Drivetek's self-hosted Pangolin at
`p.aloqaili.xyz`. The `drivetek` branch carries the rebrand on top of
upstream; `main` follows upstream. The Android and Apple builds are the sibling
forks `drivetek-connect-android` and `drivetek-connect-apple`.

## What differs from upstream

- Name "Drivetek Connect" in the tray, menus, windows, notifications, installer,
  app menu entries and GNOME Shell extension. The Drivetek "D" is the tray icon
  (teal when connected, grey otherwise, as upstream's orange and grey) and the
  app icon (white D with the teal fold on navy). The "DRIVETEK." wordmark
  replaces Pangolin's. Teal `#00B8A9` is the accent, with navy `#0A1F44` text
  on it and a deeper teal for links on light backgrounds. About links to this
  source.
- It installs beside the stock client rather than over it:

  | | Upstream | Drivetek Connect |
  |---|---|---|
  | Windows exe, MSI | `Pangolin.exe`, `pangolin-amd64-*.msi` | `DrivetekConnect.exe`, `drivetek-connect-amd64-*.msi` |
  | MSI product | "Pangolin", Fossorial, its UpgradeCode | "Drivetek Connect", Drivetek, a new UpgradeCode and component GUIDs |
  | Windows services | `PangolinManager`, `PangolinTunnel$…` | `DrivetekConnectManager`, `DrivetekConnectTunnel$…` |
  | Windows data | `%ProgramData%\Pangolin`, `%LOCALAPPDATA%\Pangolin` | `…\DrivetekConnect` |
  | Named pipes | `\\.\pipe\pangolin-*` | `\\.\pipe\drivetek-connect-*` |
  | Linux binary, package, service | `pangolin-client` | `drivetek-connect` |
  | Linux data | `/var/lib`, `/var/log`, `/run`, `~/.config` `…/pangolin-client` | `…/drivetek-connect` |
  | polkit, D-Bus, GNOME extension | `net.pangolin.client`, `net.pangolin.Client`, `pangolin@pangolin.net` | `sa.drivetek.connect`, `sa.drivetek.Connect`, `drivetek-connect@drivetek.sa` |
  | Tunnel interface | `Pangolin` | `Drivetek` |

  `config.AppName` is the display name; the new `config.AppID`
  (`DrivetekConnect`) names the Windows services and directories.
- Its own update channel and signing key (below), not `static.pangolin.net`.
- On Hyprland the tray menu opens at the pointer. Quickshell-based bars
  (haseen, Omarchy) send a tray click without a position, and upstream then
  uses the X pointer, which under XWayland is wherever the pointer last
  crossed an X window. `ui/hyprland_linux.go` asks Hyprland for the pointer and
  maps it onto the X screen by output name, held off the bar's reserved edge.
- The tunnel library olm is a patched copy, `third_party/olm` (v1.11.2 plus one
  fix, see its `DRIVETEK-PATCH.md`), used through a `replace` in `go.mod`.
  Upstream never refreshes a site's `lastSeen` and RTT while the client reaches
  it on a local (LAN) endpoint, so the status showed it frozen at the moment it
  went local.
- The tunnel reports its agent as "Drivetek Connect Linux" / "Drivetek Connect
  Windows" (upstream "Pangolin Linux" / "Pangolin Windows"), which the Pangolin
  dashboard shows as the client's Agent (owner's request, 13 Dec 2026).
- On Linux a package upgrade outside the app (`pacman -U`, apt, dnf) or a
  service restart reconnects. Upstream's daemon forgets Always-On when it
  stops, so the tunnel stayed down until someone opened the app. The daemon now
  saves the open UIs and Always-On users at stop and restores them in the same
  boot (`managers/restartstate_linux.go`, `docs/dev/linux.md`).
- Linux has its own `drivetek-connect ssh [user@]<resource> [ssh options]
  [command]`, so SSH resources need no Pangolin CLI, and "Copy SSH Command"
  copies it instead of `pangolin ssh`. It does what `pangolin ssh` does with
  the app's session (`sshcmd/`, `docs/dev/linux.md`). Windows still copies
  `pangolin ssh`: `DrivetekConnect.exe` is a GUI program and can't hold a
  terminal session.
- The built-in server is Drivetek's, `https://p.aloqaili.xyz`
  (`config.DefaultHostname`), in place of Pangolin Cloud. Add Account offers
  "Drivetek" (the default) or "Self-hosted" with a URL; Pangolin Cloud is gone
  from the choices but can still be typed as a self-hosted URL. Accounts saved
  under the server's earlier name, `pangolin.aloqaili.xyz`, count as Drivetek
  (`config.IsDefaultServer`): its API still answers on that name.

Unchanged, so the server sees a stock client: the device-auth application name
("Pangolin Windows Client" / "Pangolin Linux Client"), the
HTTP user agent (`pangolin-windows-<version>`), the config file name
`pangolin.json` and the DPAPI and keyring entry names. Links to Pangolin's
documentation, terms and privacy policy, and the "Pangolin CLI" and "Pangolin
server" wording, also stay: they name Pangolin's products.

**Trade-off:** the stock Pangolin CLI hard-codes the stock app's directories,
binary, sockets and pipes, so its companion mode (signing in with the app's
session) does not find Drivetek Connect. The CLI still works with its own
sign-in, and on Linux `drivetek-connect ssh` covers its SSH command. The AUR files (`packaging/linux/aur/`, `aur.yml`) are upstream's and
unused.

## Always-On keepalive

The tunnel comes back by itself, as `tailscale-keepalive` did for Tailscale,
unless you paused it (Linux):

- Always-On is on by default and saved per user by the daemon
  (`/var/lib/drivetek-connect/keepalive/<uid>.json`), so a daemon restart, an
  update or a reboot doesn't lose it.
- While it is on and you are signed in to the desktop, the daemon starts the
  app if it isn't running and asks it to connect if your tunnel has been down
  for 20 s, retrying from 1 s up to every 2 minutes, without giving up.
- Disconnect or Quit in the app (or the bar widget's disconnect), or signing
  out of the account, pauses it until you connect again. From a shell:

  ```sh
  drivetek-connect --keepalive          # status
  drivetek-connect --keepalive pause    # nothing reconnects until you connect or resume
  drivetek-connect --keepalive resume   # start the app and connect if needed
  ```

  Pause leaves a running tunnel up; disconnect in the app to take it down.
- The log (`/var/log/drivetek-connect/pangolin.log`) has an `Always-On:` line
  for every try and every wait.

Details: [docs/dev/linux.md](docs/dev/linux.md#always-on-keepalive-drivetek-managerskeepalive_linuxgo).
Windows keeps upstream's behaviour.

## Omarchy bar widget

`omarchy-plugin/` is a haseen/Omarchy bar widget (`t1nk33r.drivetek-connect`,
MIT) for this client and for the stock one. It reads the tunnel from OLM's
`GET /status` on `olm.sock`, and connects, disconnects or opens the window
by sending the daemon a UI action on `manager.sock`. It holds no session or
credentials. The fork adds two UI actions for it, `UIActionConnect` (3) and
`UIActionDisconnect` (4) in `managers/uiaction.go`. Both go through
`toggleConnection`, the tray switch's path. The stock client has neither
action, so the widget only offers "Open" there. See
[omarchy-plugin/README.md](omarchy-plugin/README.md).

## Drop

A Taildrop stand-in, built in (from 0.19.2.2). Pangolin connects clients to
sites, never to each other, so files wait on a small inbox server until the
receiving device collects them: dufs with one folder per device, published as
an org's **private resource named `drop`**. Nothing is hard-coded: the client
looks for that resource in the current org (the launcher API the tray's
Resources section uses) and uses its address; orgs without one have no Drop.
The protocol is pgdrop's (homelab repo, `pangolin/drop/`), in the `drop`
package, so the app, the `pgdrop` command and the phone shortcuts interoperate.

- **Send:** the tray's Drop section, "Send File To" → a device → the file
  picker (titled with the device, so you see where it goes) → a notification.
  A clash becomes `name (2).ext`. The upload goes to a hidden
  `.name.<random>.part` that is moved into place when complete, and the free
  name is picked just before that move. (dufs ignores WebDAV's
  `Overwrite: F`, so two sends of one name in the same instant could still
  collide.) The server hides dot names, so `.env` arrives as `env`.
- **Receive:** while connected and Drop is on, the app checks this device's
  inbox every 3 s. A file is collected once the server's upload list
  (`/.status/busy`) shows it complete (without a fresh list: after 30 s
  unchanged, both by the server's clock), downloaded to a hidden temporary
  file, checked against the server's SHA-256, synced to disk, saved under a
  free name in Downloads (`~/Drop` when Downloads can't be written) and only
  then deleted from the server. A download that stalls for 2 minutes is
  retried; one that was saved but couldn't be deleted is not downloaded
  again until the app restarts. One notification
  per batch; the last 20 arrivals are kept in
  `~/.local/state/drivetek-connect/drop-received.json` (Windows: the app data
  folder).
- **Settings → General → Drop:** on by default; the inbox name defaults to the
  host name (lowercase, `[a-z0-9._-]`). The app creates its inbox (`MKCOL`) if
  it is missing. Settings `dropEnabled`, `dropInbox` in `pangolin.json`.
- **Bar widget:** the app writes `$XDG_RUNTIME_DIR/drivetek-connect/drop.json`
  (mode 600), the shape of `pgdrop status` plus `enabled`, `available` and
  `sending`, and takes two more UI actions: 7 collect now and refresh the
  inbox list, 32768 + an index into `drop.json`'s `inboxes` to send to that
  inbox (opens the file picker). See `omarchy-plugin/README.md`.

### Replacing pgdrop-receive on a computer

Two receivers on one inbox are safe (whoever deletes first wins, and the hash
check guards each download) but wasteful. Once Drivetek Connect 0.19.2.2 or
later runs with Drop on and the same inbox name (Settings shows it), stop the
pgdrop service:

```sh
systemctl --user disable --now pgdrop-receive
```

Keep `~/.local/bin/pgdrop`: the bar widget's Drop section still uses it
through `bin/dtc-drop` until the widget reads `drop.json`. The app's arrival
history is its own file; pgdrop's `~/.local/state/pgdrop/received.json` stops
growing.

## Versions

`X.Y`: the Drivetek Connect version all the Drivetek apps (this one, macOS,
iOS, Android) share and release together (`1.0`, `1.1`…), shown beside the
upstream Pangolin client release this branch is rebased on: "1.0 - 0.19.2".
The upstream version is in `UPSTREAM_VERSION` (set it when taking an upstream
release; the Makefile stamps it as `version.Upstream`). The server sees only
the upstream version (user agent, olm), as from the stock client. The updater
compares dot-separated integers, so 1.1 updates 1.0. The MSI gets `X.Y.0`.
The deb, rpm and Arch packages use the version as is
(`version_schema: none`).

Until 13 Dec 2026 versions were `X.Y.Z.N` (the upstream release plus a
Drivetek build number, last `0.19.2.4`); 1.0 counts as newer, so installed
copies update to it.

## Releasing and auto-update

Push a tag; `.github/workflows/drivetek-release.yml` does the rest:

```sh
git tag dtc-1.1 && git push origin dtc-1.1
```

It vets and tests, builds the Linux packages (amd64 and arm64, in an Ubuntu
22.04 container) and the Windows MSI, makes the update manifests (BLAKE2b-256 of
each package and its release download URL), signs them, publishes the GitHub
release, and commits the manifests to the `gh-pages` branch. GitHub Pages
serves that branch at <https://t1nk333r.github.io/drivetek-connect-desktop/>:

- `windows-client/latest.sig`, `linux-client/latest.sig`: what the apps check
  (`updater/constants*.go`), daily by default or from "Check for Updates…";
- `linux-client/version.json`, `get-linux.sh`: for
  `curl -fsSL https://t1nk333r.github.io/drivetek-connect-desktop/get-linux.sh | sh`.

The channel never moves backwards. A manual run (Actions → Drivetek release →
Run workflow) with "publish to the update channel" off makes a prerelease for
testing without updating anyone.

Windows installs the MSI in the app; deb, rpm and Arch installs update in the
app for administrators; tar.gz installs show the release link.

### Keys and secrets

- **Update signing key:** signify (Ed25519), made 9 Dec 2026.
  `~/.config/drivetek-connect/update-signify.sec` on luna (mode 600, no
  passphrase) and the repository secret `UPDATE_SIGNING_KEY`. The public key is
  `releasePublicKeyBase64` in `updater/constants.go`:
  `RWRhBJ/PlCahGpDn/2Q1CDBrfhaGqq+CyO+cYzsz5YWQ2viJHvWehI7N`. **Back the secret
  key up** (Bitwarden): without it no installed copy accepts another update,
  and a replacement key needs a manual reinstall everywhere.
- **Windows code signing (optional):** `WINDOWS_SIGNING_PFX_B64` and
  `WINDOWS_SIGNING_PFX_PASSWORD`. Without them the exe and MSI are unsigned and
  SmartScreen warns on first install. Updates don't depend on it: upstream's
  Authenticode check in the updater is commented out, and the signed manifest
  carries each MSI's hash.

## Building by hand

Linux, on a machine with Go, Node.js, GTK 3 and WebKitGTK 4.1 (luna has them),
plus [nfpm](https://nfpm.goreleaser.com) for packages:

```sh
make build-linux VERSION=0.19.0.1          # build/drivetek-connect
make package-linux VERSION=0.19.0.1        # deb, rpm, pkg.tar.zst, tar.gz
```

Windows: `make build-windows VERSION=0.19.0.1` cross-compiles
`build/DrivetekConnect.exe` anywhere; the MSI needs WiX on Windows
(`scripts\build-msi.bat 0.19.0.1`), which is why CI builds it.

## Rebasing on upstream

```sh
git fetch upstream && git switch main && git merge --ff-only upstream/main && git push origin main
git switch drivetek && git rebase main
```

Conflicts are mostly string literals. New upstream user-visible "Pangolin"
strings and new `pangolin-client` paths need the same treatment; check with
`git grep -n 'pangolin-client\|"Pangolin'`. If upstream bumped olm in `go.mod`,
refresh `third_party/olm` as its `DRIVETEK-PATCH.md` says (or drop it once
upstream has the fix). Then tag the next `dtc-` version.
