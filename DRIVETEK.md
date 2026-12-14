# Drivetek Connect (Windows and Linux)

A fork of the upstream desktop client for Windows and Linux,
[fosrl/windows-linux](https://github.com/fosrl/windows-linux) (AGPL-3.0,
© Fossorial, Inc.), for Drivetek's self-hosted server at `p.aloqaili.xyz`. The
`drivetek` branch carries the changes on top of upstream; `main` follows
upstream. The Android, Apple and CLI builds are the sibling forks
`drivetek-connect-android`, `drivetek-connect-apple` and
`drivetek-connect-cli`; `NAMING.md` in the umbrella repository is the contract
for every name the forks share.

## What differs from upstream

- Name "Drivetek Connect" in the tray, menus, windows, notifications, installer,
  app menu entries and GNOME Shell extension. The Drivetek "D" is the tray icon
  (teal when connected, gray otherwise) and the app icon (white D with the teal
  fold on navy). The "DRIVETEK." wordmark replaces upstream's. Teal `#00B8A9`
  is the accent, with navy `#0A1F44` text on it and a deeper teal for links on
  light backgrounds. About links to this source and has the attribution
  line `NAMING.md` requires, linking to upstream.
- No upstream name is left (owner's decision, 13 Dec 2026), apart from what
  `NAMING.md` allows: the license and copyright, that About line, what the
  stock server defines (API paths, JSON fields, cookies), and the upstream
  libraries (`fosrl/olm`, `fosrl/newt`, `third_party/olm`). Every name differs
  from upstream's, so it installs beside the stock client:

  | | Drivetek Connect | Before 1.5 |
  |---|---|---|
  | Go module | `github.com/t1nk333r/drivetek-connect-desktop` | upstream's |
  | Windows exe, MSI | `DrivetekConnect.exe`, `drivetek-connect-amd64-*.msi` | same |
  | MSI product | "Drivetek Connect", Drivetek, its own UpgradeCode and component GUIDs | same |
  | Windows services | `DrivetekConnectManager`, `DrivetekConnectTunnel$…` | same |
  | Windows data | `%ProgramData%\DrivetekConnect`, `%LOCALAPPDATA%\DrivetekConnect` | same |
  | Named pipes | `\\.\pipe\ProtectedPrefix\Administrators\DrivetekConnect\manager-ui-launch`, `…\manager-ui-action`, `…\manager-cli-secrets`, `…\olm` | same |
  | Linux binary, package, service | `drivetek-connect-client` | `drivetek-connect` |
  | Linux data | `/var/lib`, `/var/log`, `/etc`, `/run`, `~/.config`, `~/.local/state` `…/drivetek-connect-client` | `…/drivetek-connect` |
  | Config file, log | `drivetek-connect.json`, `drivetek-connect.log` | upstream's |
  | Windows DPAPI description | `drivetek-connect-client:<SID>:<user id>` | upstream's |
  | polkit, D-Bus, GNOME extension | `sa.drivetek.connect`, `sa.drivetek.Connect`, `drivetek-connect@drivetek.sa` | same |
  | X11 WM_CLASS | `drivetek-connect` (kept: a running GNOME Shell finds the popup by it until sign-out) | same |
  | Tunnel interface | `Drivetek` | same |
  | Server agent, device-login name, user agent | "Drivetek Connect Linux" / "… Windows", "Drivetek Connect Linux Client" / "… Windows Client", `drivetek-connect-<os>-<version>` | upstream's |

  `config.AppName` is the display name; `config.AppID` (`DrivetekConnect`)
  names the Windows services and directories. 1.5 moves what earlier versions
  saved under the old names, once, at startup (see "The 1.5 rename" below).
- Its own update channel and signing key (below).
- On Hyprland the tray menu opens at the pointer. Quickshell-based bars
  (haseen, Omarchy) send a tray click without a position, and upstream then
  uses the X pointer, which under XWayland is wherever the pointer last
  crossed an X window. `ui/hyprland_linux.go` asks Hyprland for the pointer and
  maps it onto the X screen by output name, held off the bar's reserved edge.
- On Hyprland the tray menu shows without a blurred box around it. The popup
  is a transparent window much larger than the menu (room for two submenus),
  and Hyprland blurs behind every window and gives it a border, shadow and
  rounded corners, so the empty part showed as a blurred panel. The app turns
  those off on its own popup through Hyprland's IPC as it opens (`no_blur`,
  `no_shadow`, `no_dim`, `border_size 0`, `rounding 0`, `no_anim`), so no
  window rule is needed in the user's config (`undecorateTrayOnHyprland`).
- The tunnel library olm is a patched copy, `third_party/olm` (v1.11.2 plus
  the fixes in its `DRIVETEK-PATCH.md`), used through a `replace` in `go.mod`.
  Upstream never refreshes a site's `lastSeen` and RTT while the client reaches
  it on a local (LAN) endpoint, so the status showed it frozen at the moment it
  went local. The other fixes are the security ones below.
- Other local users can't take over or read the tunnel (security sweep,
  14 Dec 2026). Upstream lets any account on the computer do both.
  - The tunnel's OLM socket (`olm.sock`,
    `\\.\pipe\ProtectedPrefix\Administrators\DrivetekConnect\olm`)
    serves only the user who started the tunnel, root or SYSTEM, and on
    Windows administrators, and refuses `/connect` and `/metadata` from everyone. The
    app never used those two, so a socket client can no longer point the
    root/SYSTEM tunnel at another server, turn on the subnet router (IP
    forwarding) or fake the device posture. The manager sets the owner
    (`tunnel.Config.Owner`) from the IPC caller.
  - The manager won't let anyone but the owner replace or stop a running
    tunnel: others get "another user on this computer is connected".
    Administrators get no override either, so one administrator's app can't
    take down another's tunnel. The owner is the user, so the same user in
    another Windows session counts as the owner. A tunnel whose owner has
    signed out is free for anyone, so it can't lock the next user out. On
    Linux that means no logind session of class `user` that is active or
    online and either graphical (X11 or Wayland, local or remote such as
    xrdp) or local and on a seat (an SSH session, also to localhost,
    doesn't count): `/run/user/<uid>` and the user's own state don't count, since
    they stay while the user lingers (`loginctl enable-linger`, which any
    user may turn on) or a closed session's processes live on
    (`KillUserProcesses=no`); if logind can't be asked, the owner counts as
    signed in. On Windows it means no session of their SID. On Windows the
    manager stops a user's tunnel when they sign out of their last session,
    also one started before the manager restarted (judged by the owner in
    the tunnel's config file, not a guessed session). Right before it starts
    a tunnel, under the ownership lock, the manager checks the caller is
    still signed in to that session, so a connect on its way while its user
    signs out can't leave a tunnel up with their credentials. The device
    posture comes only from the manager, never the client, and is gathered
    again for each connect (up to 1.5 s, else the last one), so a firewall
    turned off since the last 3-hourly refresh shows; a running tunnel keeps
    the posture it started with. On Linux only an input chain that drops
    traffic counts as a firewall, never the tunnel's own `olm_*` or
    NetworkManager's `nm-shared-*` tables. `StopAllTunnels` (the app calls it on quit)
    stops only the caller's own tunnel, and the IPC `Quit` method, which
    stopped and on Windows uninstalled the manager, is refused for everyone.
  - The tunnel name (always `olm`) and interface name (always `Drivetek`)
    from the client are ignored, so it can't pick paths or names the tunnel
    uses as root/SYSTEM.
  - While the machine config sets `userSettingsDisabled`, the manager
    ignores the tunnel settings a client sends (DNS override, tunnel DNS,
    upstream DNS, match domains, MTU, prefer local routes, exit node takes
    precedence) and uses the machine config's, with what the server manages
    on top, which the manager asks the server for itself, and the exit node
    the server locks instead of the client's. Before, a program could send
    its own settings over IPC past the lock. If the server's settings can't
    be fetched (no session token, an error, 15 s without an answer), or the
    account's server address isn't a plain `https://host[:port]`, the tunnel
    isn't started, so a client can't make the fetch fail on purpose. The
    app switches organizations by stopping and starting the tunnel, so the
    new organization's settings apply; olm's in-place switch is refused. The
    MTU is always kept within 576–9000.
  - Updates: a standard user can only install an update that is already
    staged, taken in one locked step (no download), and only while no other
    user has the app open or a tunnel connected, since the update
    disconnects everyone. If the updater refuses (an update already running,
    a build that can't update itself) the staged update is kept for later.
    "Automatic downloads turned on" from a standard user counts only if
    their own config (with the machine config) has downloads on, and only one
    check it starts runs at a time. An
    administrator's update gets its own copy of the elevated token, so it
    survives the UI exiting mid-update.
  - Linux daemon socket: the caller's UID is checked at accept, before it
    takes a slot. A UID without a passwd entry (a user namespace's
    subordinate UIDs, 100000 and up) is refused, so it can't multiply the
    per-UID allowance; the request byte must arrive within 1 s. A UID that
    needs a passwd lookup gets one of the 4 lookup slots at accept or is
    turned away, so slow NSS lookups can't hold the global slots; a known
    user whose cached answer expired waits for a slot instead, so only UIDs
    never seen compete. A full UID cache drops its oldest "no such user"
    answer, never known users while there are any. A UID in a subordinate
    (`/etc/subuid`), systemd dynamic or container range needs a logind user
    as well, since nss-systemd gives those passwd entries. Saved Always-On
    values of such UIDs are removed when the daemon starts.
  - The device serial number cache (`fingerprint_cache.json`) is written
    0600. On Linux a tunnel's config file is removed before the next tunnel
    of the same name can start, so the old one's cleanup can't delete it.
  - Left as is: an administrator's unelevated app still has the administrator
    IPC rights for `Update` and `InstallCLI`, so a program running as that
    user can trigger them; both install only signed artifacts. `Quit` and the
    tunnel override are gone.
  - Windows: the manager service locks `%ProgramData%\DrivetekConnect` at
    startup (`config.SecureSystemDirs`): Users may read it, `Tunnels` (which
    holds the connected user's credentials) is SYSTEM and Administrators only,
    and in `logs` Users may only create and append. Anything SYSTEM or
    Administrators don't own is renamed to `<name>.untrusted-<time>` first
    (once: set-aside entries are left alone after that).
    The block page CA folder gets the same check before olm reads its CA.
  - Windows: the ui-action and ui-launch pipes take the caller's session from
    the pipe, so one user can't connect, disconnect or switch the exit node of
    another user's session.
  - Credentials, the WireGuard private key and the device fingerprint (with
    the serial number) are no longer written to debug logs, and a server-sent
    IPv6 address no longer crashes the tunnel.
  - Windows: an administrator's UI runs unelevated; the service holds the
    elevated token and still allows their admin actions. The service reads
    users' config files only if they are regular files under 1 MiB.
  - Device credentials remember the server that issued them and are used only
    with it, and a sign-in whose user ID belongs to an account on another
    server is refused ("sign out of that account first"). A server chooses the
    user ID it reports, so before this a self-hosted server could claim your
    Drivetek user ID and receive this device's Drivetek credentials.
    Once, on the first start of 1.7 (an `olm-host-migrated` marker in the
    user's config folder records it), credentials saved before 1.7 are tied
    to the server of the saved account they belong to; ones whose account was
    signed out count only for the built-in server, and are deleted when
    another server signs in with that user ID.
  - "Copy SSH Command" is offered only when the resource's name is plain
    (letters, digits, `.`, `_`, `-`, not starting with `-`), since the command
    is pasted into a shell and the server chooses the name. "Copy Address"
    likewise only for a host or URL of ASCII letters, digits and
    `. - _ : / [ ] @ % ? = # ~ +`, not starting with `-`, even when the row
    shows the same text.
  - Accounts: `accounts.json` is written atomically, so a crash can't lose
    every account, and one that can't be read is kept as
    `accounts.json.broken-<time>` rather than overwritten. An answer about
    one account (its organizations, its user) that arrives after a switch to
    another is dropped, and a failed organization list keeps the stored
    organization.
  - Release signing secrets belong to the `release` environment (below), and
    upstream's `linux.yml`, which could sign with the update key on any
    `linux-*` tag, is gone.
  - Smaller hardening (low findings):
    - The API client keeps a server and its token together and caps responses
      at 4 MiB. New self-hosted servers must be https (http only on
      loopback). A saved http account keeps working, with a logged warning,
      until its session expires; signing in again needs its https address,
      and its device credentials carry over. When such a server redirects to
      https, the error says to add the account again with its https address.
    - The tunnel caps server messages (32 MiB, also after gunzip), never
      resends its credentials on a redirect, and peers can't reach the local
      DNS proxy.
    - Updater: a dropped Windows download fails instead of spinning, HTTP
      status and manifest size are checked, the highest newer version wins,
      and a standard user can't start a download-and-install on Windows (a
      staged update still installs). The manager service installs only from
      Program Files.
    - Manager: secrets are capped at 16 KiB each and 64 accounts per OS user;
      the Linux daemon socket takes at most 128 requests at once (16 per UID);
      UI actions reach only their own session; the raw serial number isn't
      handed to the UI; the Windows CLI-secrets pipe refuses a reused process
      ID; the root tunnel never inherits `SKIP_TLS_VERIFY`.
    - Linux notification bodies are escaped; `get-linux.sh` refuses to
      install what it can't verify unless given `--insecure-skip-verify`;
      `build-msi.bat` checks the WebView2 bootstrapper's signature; the
      release container is pinned by digest.
    - Left as is: the Linux daemon log stays readable by all users, because
      the Logs tab reads it as the user (secrets are no longer logged).
- On Linux a package upgrade outside the app (`pacman -U`, apt, dnf) or a
  service restart reconnects. Upstream's daemon forgets Always-On when it
  stops, so the tunnel stayed down until someone opened the app. The daemon now
  saves the open UIs and Always-On users at stop and restores them in the same
  boot (`managers/restartstate_linux.go`, `docs/dev/linux.md`).
- "Copy SSH Command" copies `drivetek-connect ssh <resource>`, the Drivetek
  Connect CLI's command, on Linux and Windows. 1.1 to 1.4 had the app's own
  `drivetek-connect ssh` on Linux; it went in 1.5, when the CLI fork took the
  `drivetek-connect` name. "Install Drivetek Connect CLI…" installs that CLI
  from the latest `t1nk333r/drivetek-connect-cli` release, checked against
  its `SHA256SUMS`, and the Linux packages recommend its package
  (`drivetek-connect`).
- The built-in server is Drivetek's, `https://p.aloqaili.xyz`
  (`config.DefaultHostname`). Add Account offers "Drivetek" (the default) or
  "Self-hosted" with a URL. Accounts saved under the server's earlier name,
  `pangolin.aloqaili.xyz`, count as Drivetek (`config.IsDefaultServer`): its
  API still answers on that name.
- Signing in stops as soon as the server says the code is gone. When the code
  disappears after the app saw it waiting, the app says another device used it,
  and that changing the password signs out every other
  session (`AuthErrorDeviceCodeClaimed`). Upstream reads the code's state from
  the wrong field, so it never notices and keeps showing "Waiting for
  approval…" until its own 5 minutes run out (`api.PollDeviceAuth`,
  `auth.pollOutcome`).
- Links to upstream's documentation, terms and privacy policy are gone;
  Documentation opens this file.

What the server sees: the agent "Drivetek Connect Linux" / "Drivetek Connect
Windows" (the dashboard's Agent column; its Agent filter knows only
upstream's names), the device-login application "Drivetek Connect Linux
Client" / "Drivetek Connect Windows Client", and the user agent
`drivetek-connect-<os>-<version>` with the Drivetek version. The tunnel still
reports the upstream release as its version, which the server may compare.

**The CLI:** the Drivetek Connect CLI's companion mode (signing in with this
app's session) uses `/run/drivetek-connect-client/manager.sock` (`S`
request) and `olm.sock`, and `accounts.json` in
`~/.config/drivetek-connect-client`; on Windows the pipes
`\\.\pipe\ProtectedPrefix\Administrators\DrivetekConnect\manager-cli-secrets`
and `\\.\pipe\ProtectedPrefix\Administrators\DrivetekConnect\olm`, and
`%LOCALAPPDATA%\DrivetekConnect`. Only the
user who started the tunnel (and root, or SYSTEM and administrators on Windows) can reach the OLM
socket, so the CLI sees the tunnel only from that account. The AUR
files (`packaging/linux/aur/`, `aur.yml`) are unused: there is no AUR package.

## The 1.5 rename

1.5 dropped the last upstream names, so the CLI fork could take
`drivetek-connect`. What an installed 1.4 does:

- **Updating.** Windows: nothing changed that the updater looks at (MSI name,
  UpgradeCode, manifest). Linux: 1.4 looks for
  `drivetek-connect-<arch>-<version>.*` in the manifest, so the manifest lists
  each package under that name too. deb and rpm entries point at the new
  `drivetek-connect-client` package, which breaks/obsoletes the old one, so
  `apt-get`/`dnf` replace it. On Arch, 1.4 runs `pacman -U --noconfirm`, which
  refuses to remove a conflicting package, so its entry is a bridge package
  (`packaging/linux/arch-bridge/README.md`) that hands over to the real one.
  Keep publishing both for as long as 1.4 copies may be out there
  (`scripts/generate-linux-manifest.sh`, `make package-linux`).
- **Moving what it saved** (logged as "Migration to the new names"): the new
  package's postinstall stops the old `drivetek-connect` service and moves
  `/var/lib` and `/var/log/drivetek-connect` and the machine config; the
  daemon finishes the system part on its start, the UI moves the user's
  accounts and settings out of `~/.config/drivetek-connect` and its logs and
  Drop history out of `~/.local/state/drivetek-connect`, and the config file
  and logs get their new names. Only the app's own files move:
  `~/.config/drivetek-connect` also holds the owner's release signing keys
  (below), which stay there. Windows renames `pangolin.json` and the logs and
  rewrites each DPAPI secrets file under the new description when first read.
  Details: `docs/dev/architecture.md`.
- The tar.gz `install.sh` removes a pre-1.5 tar.gz install before installing.
- The Omarchy widget reads either name.

## Always-On keepalive

The tunnel comes back by itself, as `tailscale-keepalive` did for Tailscale,
unless you paused it (Linux):

- Always-On is on by default and saved per user by the daemon
  (`/var/lib/drivetek-connect-client/keepalive/<uid>.json`), so a daemon restart, an
  update or a reboot doesn't lose it.
- While it is on and you are signed in to the desktop, the daemon starts the
  app if it isn't running and asks it to connect if your tunnel has been down
  for 20 s, retrying from 1 s up to every 2 minutes, without giving up.
- Disconnect or Quit in the app (or the bar widget's disconnect), or signing
  out of the account, pauses it until you connect again. From a shell:

  ```sh
  drivetek-connect-client --keepalive          # status
  drivetek-connect-client --keepalive pause    # nothing reconnects until you connect or resume
  drivetek-connect-client --keepalive resume   # start the app and connect if needed
  ```

  Pause leaves a running tunnel up; disconnect in the app to take it down.
- The log (`/var/log/drivetek-connect-client/drivetek-connect.log`) has an `Always-On:` line
  for every try and every wait.

Details: [docs/dev/linux.md](docs/dev/linux.md#always-on-keepalive-drivetek-managerskeepalive_linuxgo).
Windows keeps upstream's behaviour.

## Omarchy bar widget

`omarchy-plugin/` is a haseen/Omarchy bar widget (`t1nk33r.drivetek-connect`,
MIT) for this client (`/run/drivetek-connect-client`, or `/run/drivetek-connect`
before 1.5). It reads the tunnel from OLM's
`GET /status` on `olm.sock`, and connects, disconnects or opens the window
by sending the daemon a UI action on `manager.sock`. It holds no session or
credentials. The fork adds two UI actions for it, `UIActionConnect` (3) and
`UIActionDisconnect` (4) in `managers/uiaction.go`. Both go through
`toggleConnection`, the tray switch's path. See
[omarchy-plugin/README.md](omarchy-plugin/README.md).

## Drop

A Taildrop stand-in, built in (from 0.19.2.2). The server connects clients to
sites, never to each other, so files wait on a small inbox server until the
receiving device collects them: dufs with one folder per device, published as
an org's **private resource named `drop`**. Nothing is hard-coded: the client
looks for that resource in the current org (the launcher API the tray's
Resources section uses) and uses its address; orgs without one have no Drop.
The protocol is pgdrop's (the homelab repo's Drop server), in the `drop`
package, so the app, the `pgdrop` command and the phone shortcuts interoperate.

- **Send:** the tray's Drop section, "Send File To" → a device → the file
  picker (titled with the device, so you see where it goes) → a notification.
  A clash becomes `name (2).ext`. The upload goes to a hidden
  `.name.<random>.part` that is moved into place when complete, and the free
  name is picked just before that move. (dufs ignores WebDAV's
  `Overwrite: F`, so two sends of one name in the same instant could still
  collide.) The server hides dot names, so `.env` arrives as `env`.
- **Receive:** while connected and Drop is on, the app checks this device's
  inbox every 3 s (or holds a `/.wait/` request where the server has one;
  a server that answers it at once twice in a row is asked no more often
  than every 3 s). Rounds start at least 3 s apart unless the last one
  received files or a `/.wait/` reported new ones, so "collect now" requests
  and tunnel state changes can't drive a tight loop. A file is collected once the server's upload list
  (`/.status/busy`) shows it complete (without a fresh list: after 30 s
  unchanged, both by the server's clock), downloaded to a hidden temporary
  file, checked against the server's SHA-256, synced to disk, saved under a
  free name in Downloads (`~/Drop` when Downloads can't be written) and only
  then deleted from the server. A download that stalls for 2 minutes is
  retried; one that was saved but couldn't be deleted is not downloaded
  again while the server lists it (at most 1024 such files, the oldest
  forgotten first) or until the app restarts. One notification
  per batch; the last 20 arrivals are kept in
  `~/.local/state/drivetek-connect-client/drop-received.json` (Windows: the app data
  folder).
- **Receive limits:** a file over 4 GiB (`drop.DefaultMaxSize`), or one that
  would leave less than 64 MiB free on the receiving disk, is not
  downloaded; a download is cut off at the size the server listed. A file
  that fails 3 times in a row (by name, size and mtime; in memory) is put on
  hold for 30 minutes, then tried once more; a file over the limit goes on
  hold at once. Network failures (unreachable server, a stall, a deadline)
  don't count; a redirect refused for leaving the server does. Only files
  in the current listing are remembered, at most 1024
  (`drop.MaxTrackedFailures`; past it the one that first failed longest
  ago is forgotten), so a server that keeps renaming or touching files
  can't grow the app's memory. Going on hold logs the first
  3 files of a round and shows at most one "Could Not Receive"
  notification per round ("Could Not Receive N Files" for several), and
  none for the next 10 minutes; files put on hold meanwhile are counted
  into the next one. Other collect errors are logged once, new ones at
  most once a minute; one held back meanwhile is logged when the minute
  is over if it still happens, and dropped after a clean round. Names in errors and logs are the saved name (below,
  at most 200 bytes), and an error's cause is cut at 300 bytes. Such files
  stay on the server. Where the folder can't take hard links, the save
  renames without replacing (`renameat2(RENAME_NOREPLACE)` on Linux,
  falling back to claiming the name with `O_EXCL` first; `MoveFileEx`
  without `MOVEFILE_REPLACE_EXISTING` on Windows). Names lose control
  characters (C0, DEL, C1), every invisible format character (Unicode Cf:
  bidi overrides, zero-width, BOM, soft hyphen, tag characters) except
  ZWJ, ZWNJ, LRM, RLM and ALM and the tags of the England, Scotland and
  Wales flags, the invisible combining marks (U+034F, U+17B4/5,
  U+180B–180F), and the blank Hangul fillers; the Braille blank U+2800
  counts as a space; runs of whitespace become one space; leading dots and
  spaces go; and Windows device names (`CON`, `COM1`, `COM¹`,
  `CONIN$`...) get a `_` prefix; a name cut to 200 bytes loses a trailing
  dot or space and is checked for device names again. Inbox names from the
  server are used only if `drop.InboxName` leaves them unchanged (at most
  256 inboxes). On Windows a received file gets the Mark
  of the Web (a `Zone.Identifier` stream, Internet zone), so SmartScreen
  and Office's Protected View treat it like a download; a volume without
  alternate data streams only logs. Redirects that leave the Drop server's
  scheme and host are refused.
- **Settings → General → Drop:** on by default; the inbox name defaults to the
  host name (lowercase, `[a-z0-9._-]`). The app creates its inbox (`MKCOL`) if
  it is missing. Settings `dropEnabled`, `dropInbox` in `drivetek-connect.json`.
- **Bar widget:** the app writes `$XDG_RUNTIME_DIR/drivetek-connect-client/drop.json`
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
upstream client release this branch is rebased on: "1.0 - 0.19.2".
The upstream version is in `UPSTREAM_VERSION` (set it when taking an upstream
release; the Makefile stamps it as `version.Upstream`). The tunnel (olm)
reports the upstream version to the server; the user agent has the Drivetek
version. The updater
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
22.04 container; with the Arch bridge for 1.4 copies) and the Windows MSI,
makes the update manifests (BLAKE2b-256 of each package and its release
download URL; the Linux one also under the pre-1.5 package name), signs them, publishes the GitHub
release, and deploys the update channel to GitHub Pages with
actions/deploy-pages (no branch: the site is rebuilt from the run each time),
at <https://t1nk333r.github.io/drivetek-connect-desktop/>:

- `windows-client/latest.sig`, `linux-client/latest.sig`: what the apps check
  (`updater/constants*.go`), daily by default or from "Check for Updates…";
- `linux-client/version.json`, `get-linux.sh`: for
  `curl -fsSL https://t1nk333r.github.io/drivetek-connect-desktop/get-linux.sh | sh`.

The channel never moves backwards: the tag is compared with the live
`version.json` (fetched past the Pages CDN cache) and with the newest
published, non-prerelease `dtc-*` release, so a stale CDN copy can't let an
older tag through. A missing `version.json` passes only when no newer
release exists. The `preflight` job makes this check before anything is
built, `release` again just before it publishes, and `publish-channel` once
more before it deploys (`scripts/release-preflight.sh`). A tag older than the
newest release is published without becoming "Latest" and leaves the
channel alone. A manual run (Actions → Drivetek release →
Run workflow) with "publish to the update channel" off makes a prerelease for
testing without updating anyone.

A run never touches a release that is already published: `preflight` (and
`release`, just before publishing) fails when the tag's release exists and is
neither a draft nor a prerelease, for test runs too, since rebuilding would
replace the assets installed copies download by the hashes in the live
manifests. To redeploy the channel, re-run only the failed `publish-channel`
job of the run that published it. To rebuild a published tag, delete its
GitHub release first.

Windows installs the MSI in the app; deb, rpm and Arch installs update in the
app for administrators; tar.gz installs show the release link.

### Keys and secrets

- **Update signing key:** signify (Ed25519), made 9 Dec 2026. The secret key
  is kept offline by the owner and is the secret `UPDATE_SIGNING_KEY` of the
  `release` environment (see below). The public key is
  `releasePublicKeyBase64` in `updater/constants.go`:
  `RWRhBJ/PlCahGpDn/2Q1CDBrfhaGqq+CyO+cYzsz5YWQ2viJHvWehI7N`. **Back the secret
  key up**: without it no installed copy accepts another update, and a
  replacement key needs a manual reinstall everywhere.
- **Windows code signing (optional):** `WINDOWS_SIGNING_PFX_B64` and
  `WINDOWS_SIGNING_PFX_PASSWORD`. Without them the exe and MSI are unsigned and
  SmartScreen warns on first install. Updates don't depend on it: upstream's
  Authenticode check in the updater is commented out, and the signed manifest
  carries each MSI's hash.
- **Where the secrets live:** the GitHub environment `release`, which the
  signing jobs (`windows-sign-exe`, `windows-sign-msi`, `release` in
  `drivetek-release.yml`) run in. Set
  it to allow only tags matching `dtc-*` (Settings → Environments → release →
  Deployment branches and tags), add the three secrets there, and delete the
  repository-level copies. A repository secret is readable by a workflow on
  any branch, and with this key anyone who can push a branch could ship an
  update every installed copy accepts. A manual run must then be started from
  the tag ("Use workflow from" → the `dtc-X.Y` tag, or
  `gh workflow run drivetek-release.yml --ref dtc-X.Y -f tag=dtc-X.Y`), or the
  signing jobs are refused.
- **Settings the owner must check by hand** (the workflow can't enforce them):
  1. Settings → Environments → `release` → Required reviewers: add yourself,
     so every signing run waits for your approval. Each release then asks
     three times, once for each job in the environment: `windows-sign-exe`,
     `windows-sign-msi` and `release` (each waits for the one before, so
     approve them as they come up).
  2. Settings → Rules → Rulesets → New tag ruleset targeting `dtc-*`:
     restrict creations, updates and deletions to yourself (bypass list), so
     no one else with push access can make a release tag.
  3. Settings → Secrets and variables → Actions → Repository secrets: confirm
     `UPDATE_SIGNING_KEY` and the two `WINDOWS_SIGNING_PFX_*` are gone (only
     the environment copies remain). Create the `release` environment and
     add the secrets to it **before** deleting the repository copies, above
     all `UPDATE_SIGNING_KEY`: GitHub never shows a secret again, so its
     only other copy is your offline backup.
  4. Settings → Pages → Build and deployment → Source: **GitHub Actions**
     (not "Deploy from a branch"). Until then the publish-channel job fails
     and the channel stays where it is; once Pages is set up, re-run the
     failed `publish-channel` job of that release (the run's "Re-run failed
     jobs"), which deploys it without rebuilding. Then Settings → Environments →
     `github-pages` → Deployment branches and tags: "Selected branches and
     tags", remove the default-branch rule and add the tag pattern `dtc-*`,
     so only a release tag's run can change the site; add yourself as a
     required reviewer there too if you want to approve each publish.
  5. Delete the old `gh-pages` branch once a release has deployed from
     Actions (it no longer serves anything). If you keep it, add a branch
     ruleset for `gh-pages` (restrict updates and deletions to yourself,
     block force pushes).

  Why Pages from Actions and not a protected `gh-pages` branch: anyone with
  push access could rewrite that branch, and with it `get-linux.sh` and the
  checksums it installs by. A branch ruleset would also stop the workflow's
  own push (`GITHUB_TOKEN` can't be added to a personal repository's bypass
  list without a deploy key secret), while a Pages deployment needs the
  `github-pages` environment, which only `dtc-*` tags reach.
- **What the workflow checks:** it builds only `refs/tags/dtc-X.Y`, never a
  branch of the same name (actions/checkout would prefer the branch). The
  first job takes the tag's commit from `git ls-remote --tags` and every job
  checks it built that commit; a push run must be the tag push itself. The
  Windows exe is built (no secrets), signed (`release` environment), packed
  into the MSI by WiX (no secrets) and the MSI signed (`release`), each in
  its own job on a fresh runner, so WiX, its extension and what it
  downloads never share a machine with the certificate or its password.
  setup-go runs without the Actions cache, so a cache saved by a
  default-branch run can't reach a release build.

  Any job can upload or replace an artifact of its run, so none is trusted
  by name. Each job that uploads one records the SHA-256 of every file in it
  as a job output (`scripts/artifact-sums.sh`); the next job downloads it by
  exact name and checks names and hashes against that output before using it
  (`scripts/verify-artifact.sh`), at every handoff: exe → `windows-sign-exe`
  → `windows-msi` → `windows-sign-msi` → `release` ← `linux-package`, and
  `release` → `publish-channel`. So a job that runs third-party code (the
  builds, WiX and what it downloads, nfpm) can spoil only what that job
  itself makes, and the build fails rather than ships a file no job made.

  Before signing, `windows-sign-msi` reads the MSI read-only through the
  Windows Installer API (`scripts/verify-msi.ps1`, which never installs it)
  and fails unless: its tables are only those `drivetek-connect.wxs` builds;
  its custom actions, files, components, directories, service, service
  controls, shortcuts, folder removals and registry values match the `.wxs`
  at the tag exactly; its one embedded cabinet holds the exe
  `windows-sign-exe` signed (by SHA-256), `wintun.dll` and WiX's custom
  action DLL with the hashes pinned in the workflow, and the icons byte for
  byte as in the repository; and the WebView2 bootstrapper is
  `MicrosoftEdgeUpdateSetup.exe` signed by Microsoft. A compromised WiX job
  can still make the build fail, but can't get anything else signed.
  Changing the `.wxs` needs no change to the script unless it uses something
  the script doesn't know yet, which it then names. When you bump
  `WIX_VERSION` or `WINTUN_VERSION`, update `WIX_UTIL_CA_X64_SHA256` and
  `WINTUN_DLL_SHA256` in `windows-sign-msi` (its failure prints the new
  hash; check it against the release you meant to take).

## Building by hand

Linux, on a machine with Go, Node.js, GTK 3 and WebKitGTK 4.1,
plus [nfpm](https://nfpm.goreleaser.com) for packages:

```sh
make build-linux VERSION=1.5          # build/drivetek-connect-client
make package-linux VERSION=1.5        # deb, rpm, pkg.tar.zst, tar.gz, Arch bridge
```

Windows: `make build-windows VERSION=1.5` cross-compiles
`build/DrivetekConnect.exe` anywhere; the MSI needs WiX on Windows
(`scripts\build-msi.bat 1.5`), which is why CI builds it.

## Rebasing on upstream

```sh
git fetch upstream && git switch main && git merge --ff-only upstream/main && git push origin main
git switch drivetek && git rebase main
```

Conflicts are mostly string literals, identifiers and file names. Anything
upstream adds with its own name needs the same treatment: run a
case-insensitive `git grep` for upstream's name and check each hit against
`NAMING.md`'s "What stays". New persisted names need a migration
(`config/migrate*.go`). If upstream bumped olm in `go.mod`,
refresh `third_party/olm` as its `DRIVETEK-PATCH.md` says (or drop it once
upstream has the fix). Then tag the next `dtc-` version.
