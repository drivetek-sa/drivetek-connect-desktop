# Linux packaging, service auto-start, install script, CI

## Formats

| Format | Built by | Distros | Updates |
| --- | --- | --- | --- |
| `.deb` | nfpm | Ubuntu 22.04+, Debian 12+ | in-app (apt-get) |
| `.rpm` | nfpm | Fedora, openSUSE Tumbleweed | in-app (dnf / zypper / yum / rpm) |
| `.pkg.tar.zst` | nfpm (`archlinux` packager) | Arch (`sudo pacman -U <file>`) | in-app (pacman -U) |
| AUR `drivetek-connect-client-bin` | `.github/workflows/aur.yml` from `packaging/linux/aur/PKGBUILD.in` | Arch via yay/paru | notify only (`aur` marker) |
| `.tar.gz` + `install.sh` | `make package-linux-tarball` | Gentoo, Void, Alpine (glibc compat), Slackware, … | notify only (no marker) |

Names: `drivetek-connect-client-<goarch>-<version>.<ext>` (goarch `amd64`/`arm64`).
The updater relies on this pattern. Each release also has the Arch bridge,
`drivetek-connect-<goarch>-<version>.pkg.tar.zst`, for Arch copies from before
1.5 (see below and [updates.md](updates.md#copies-from-before-15-linux)).

Until 1.4 the package, binary, service and folders were `drivetek-connect`,
which is the CLI fork's package from 1.5. `drivetek-connect-client` takes over
from it: deb `Breaks:`/`Replaces: drivetek-connect (<< 1.5)`, rpm
`Obsoletes: drivetek-connect < 1.5`, Arch `conflicts`/`replaces`
`drivetek-connect<1.5`, and it recommends the CLI (deb/rpm `Recommends:
drivetek-connect (>= 1.5)`, Arch `optdepends`).

Builds come from **Ubuntu 22.04 (glibc 2.35)** in CI so the binary runs on
22.04+, Debian 12+, Fedora, openSUSE, Arch. RHEL 9 / Rocky can't install it
(no WebKitGTK 4.1). Package installs were smoke-tested (2026-11-02) on Ubuntu
22.04, 24.04, Debian 12, Fedora, openSUSE Tumbleweed, Arch.

## nfpm (`packaging/linux/nfpm.yaml`)

`make package-linux VERSION=X.Y [LINUX_GOARCH=arm64] [NFPM=path]` runs
`check-release-version` (refuses `dev`), `build-linux`, the tarball, then nfpm
three times, then once more for the Arch bridge
(`packaging/linux/arch-bridge/nfpm.yaml`, which carries the real Arch package
as `REAL_PACKAGE`). Env: `VERSION`, `GOARCH`, `BINARY`. The binary entry needs
`expand: true` for `${BINARY}` to expand.

Dependencies:
- deb: `libgtk-3-0t64 | libgtk-3-0`, `libwebkit2gtk-4.1-0`
- rpm: `(gtk3 or libgtk-3-0)`, `(webkit2gtk4.1 or libwebkit2gtk-4_1-0)` (Fedora or openSUSE names)
- arch: `gtk3`, `webkit2gtk-4.1`
- Not declared but should be (see linux.md): `xdg-utils` for opening URLs.

Contents (same layout in every format and in the tar.gz):

| Source | Installed to |
| --- | --- |
| binary | `/usr/bin/drivetek-connect-client` |
| `drivetek-connect-client.service` | `/usr/lib/systemd/system/` |
| `drivetek-connect-client.desktop` | `/usr/share/applications/` |
| `drivetek-connect-client-autostart.desktop` | `/etc/xdg/autostart/` (config, noreplace) |
| `sa.drivetek.connect.policy` | `/usr/share/polkit-1/actions/` |
| `drivetek-connect-client.png` | `/usr/share/icons/hicolor/256x256/apps/` |
| GNOME extension `metadata.json`, `extension.js` | `/usr/share/gnome-shell/extensions/drivetek-connect@drivetek.sa/` |
| `package-format/{deb,rpm,archlinux}` | `/usr/share/drivetek-connect-client/package-format` (per packager) |

Maintainer and vendor: `Drivetek <it@drivetek.sa>`.

## systemd unit (`drivetek-connect-client.service`)

`Type=simple`, `ExecStart=/usr/bin/drivetek-connect-client --daemon`,
`Restart=on-failure`, `RestartSec=2`, `KillMode=mixed`, `TimeoutStopSec=45`,
`RuntimeDirectory` (0755), `StateDirectory` (0700), `LogsDirectory` (0755) all
`drivetek-connect-client`, after/wants `network-online.target`, `WantedBy=multi-user.target`.

## Service auto-start and maintainer scripts (`packaging/linux/scripts/`)

All scripts exit early without systemd (`/run/systemd/system` missing), apart
from the folder move at the top of `postinstall.sh`.

| Script | deb args | rpm args | Arch | Action |
| --- | --- | --- | --- | --- |
| `postinstall.sh` | `configure <old ver or empty>` | `1` install / `≥2` upgrade | `post_install <ver>` | first, on any init: take over from a pre-1.5 `drivetek-connect` (stop and disable its service, move `/var/lib` and `/var/log/drivetek-connect` and `/etc/drivetek-connect/pangolin.json`, delete its leftover deb autostart entry); then new install → `systemctl enable --now`; upgrade → `try-restart` |
| `preremove.sh` | `remove` / `upgrade` / `failed-upgrade` | `0` remove / `1` upgrade | `pre_remove` | real removal only → `disable --now` + touch `/var/lib/drivetek-connect-client/.removed` (systemd hosts), then `drivetek-connect-client --uninstall-cleanup` |
| `postremove.sh` | `purge` etc. | | | daemon-reload; deb purge removes `/var/lib`, `/var/log`, `/etc` dirs |
| `postupgrade-arch.sh` | | | `post_upgrade` | daemon-reload + try-restart |

**The `.removed` marker** (added 2026-11-05): `apt remove` keeps config files,
so dpkg passes the old version to `configure` on a later reinstall, which made
it look like an upgrade (try-restart of a stopped, disabled service = nothing).
Confirmed with the old scripts, fixed with the marker. `postinstall.sh` treats
"marker present" as a fresh install, then deletes it.

Behavior (tested in systemd containers, 2026-11-05):

| Case | deb (Ubuntu 24.04) | rpm (Fedora 44) | Arch |
| --- | --- | --- | --- |
| Fresh install | enabled + running | enabled + running | enabled + running |
| Upgrade | restarted | restarted | (unchanged script) |
| User disabled it, then upgrade | stays off | stays off | not tested |
| Remove | stopped + disabled | stopped + disabled | stopped + disabled |
| Reinstall after remove | running | running | not tested |

Arch used to only print the enable command (Arch convention). The owner chose
auto-start on every format (2026-11-05).

The take-over from `drivetek-connect` (1.5) is in `postinstall.sh` because the
package managers order the old package's removal differently: apt and pacman
remove it before configuring the new one, rpm after. Stopping the old service
first makes the old daemon save its restart state before the new daemon
starts, and the old package's `preremove.sh` then finds nothing left to touch
apart from creating `/var/lib/drivetek-connect/.removed`, which the new
daemon's migration removes. Not run on real deb/rpm systems yet; the Arch
transactions (bridge, hand-over, `--ask=4`) were checked with pacman in a
scratch root with the real 1.3 package (scriptlets not run).

## Arch bridge (`packaging/linux/arch-bridge/`)

1.4's updater installs Arch updates with `pacman -U --noconfirm`, which won't
remove the conflicting `drivetek-connect`. The bridge, a `drivetek-connect`
1.4.99 package with the new files plus the real package, upgrades it without a
conflict; its `post_upgrade` takes over from the old service as above, starts
the new one, and starts a transient unit that waits for pacman's lock and runs
`pacman -U --noconfirm --ask=4` on the real package. That removes the bridge.
Details: `packaging/linux/arch-bridge/README.md`.

The UI does **not** start on install; it starts at next login only if the user
turned on open-at-login / connect-at-start (the autostart entry runs
`drivetek-connect-client --autostart`, which exits otherwise), or from the app menu.
The in-app updater relies on `try-restart` during an upgrade (it runs the
install in its own systemd unit, see updates.md).

## AUR (`packaging/linux/aur/`)

`PKGBUILD.in` repackages the release `.pkg.tar.zst` (bsdtar extract into
`$pkgdir`), writes `aur` into `package-format`, `provides`
`drivetek-connect-client`, `conflicts` with it and `drivetek-connect<1.5`,
`backup` the autostart file. `drivetek-connect-client-bin.install`
enables/starts the service on install and prints the GNOME extension hint.
`aur.yml` is `workflow_dispatch` only (release trigger commented out), skips
prereleases, and does nothing without `AUR_SSH_PRIVATE_KEY`. **No AUR account
exists** (registrations were restricted on 2026-11-05), so it has never pushed.
The PKGBUILD was tested with makepkg + pacman in an Arch container
(2026-11-02); its install hooks were re-run by hand on 2026-11-05.

## tar.gz for other distributions (added 2026-11-09)

Layout: `drivetek-connect-client-<arch>-<ver>/{bin/, share/…, etc/xdg/autostart/,
etc/init.d/drivetek-connect-client, lib/systemd/system/, install.sh, README.md,
LICENSE}`. Built with `--sort=name --owner=0 --group=0`.

`install.sh` (`packaging/linux/tarball/install.sh`, POSIX sh):
- `PREFIX` (default `/usr/local`) for binary, desktop file, icon, GNOME
  extension, `lib/drivetek-connect-client/uninstall.sh`. Autostart, polkit policy,
  service files always go under `/etc` and `/usr/share`.
- `INIT=systemd|openrc|none`, detected otherwise. systemd unit goes to
  `/etc/systemd/system/` with the binary path rewritten; OpenRC script to
  `/etc/init.d/` likewise. `Exec=` in desktop files rewritten to the full path.
- Re-running over an existing install = upgrade (restart service only).
- Over a pre-1.5 tar.gz install (marked by `$PREFIX/lib/drivetek-connect/uninstall.sh`)
  it stops and removes the old `drivetek-connect` service and files first; the
  old binary only if it is the app's (it contains `--uninstall-cleanup`), not
  the CLI's.
- `DESTDIR` stages files for distro packagers without touching the system.
- `--uninstall` or running the installed `uninstall.sh` removes everything but
  `/var/lib/drivetek-connect-client` and `/var/log/drivetek-connect-client`.

**Uninstall cleanup** (added 2026-11-23): `drivetek-connect-client --uninstall-cleanup`
(root, hidden from usage) calls olm's `blockpage.Uninstall`: removes the DNS
block page CA from the system trust store, the Chromium `CACertificates` policy
files and Firefox `policies.json` entries olm wrote, and the CA key in
`/var/lib/olm/blockpage`. Every removal path runs it after stopping the
service: `preremove.sh`, the AUR `pre_remove`, tarball `uninstall`, and
`make uninstall-linux`. The tunnel itself already drops the browser policies
whenever it stops or has no block page list.
- Refreshes icon cache and desktop database when the tools exist.

OpenRC service (`packaging/linux/openrc/drivetek-connect-client`): `command_background`,
pidfile, `retry="TERM/45/KILL/5"` (like `TimeoutStopSec`), `need net`,
`start_pre` creates the run/state/log dirs systemd would create.

Tested only with `DESTDIR` staging; **not run on a real systemd or OpenRC
system** yet. musl distros need a glibc compatibility layer (warned by
`get-linux.sh`).

## `make install-linux` (dev installs)

`sudo make install-linux [PREFIX=/usr]` installs the build like a package but
under `$PREFIX` (default `/usr/local`) and the unit in `/etc/systemd/system/`.
It doesn't enable the service: `sudo systemctl enable --now drivetek-connect-client`.
No `package-format` file → updates are notify-only. `uninstall-linux` reverses it.

## get-linux.sh (`curl -fsSL https://drivetek-sa.github.io/drivetek-connect-desktop/get-linux.sh | sh`)

- Detects arch (`amd64`/`arm64`) and format (deb/rpm/arch from os-release and
  package managers), `--format deb|rpm|arch|tar`, `--version X.Y.Z`.
- Unknown distro → falls back to `tar` with a warning; extracts and runs
  `install.sh` as root; warns if WebKitGTK 4.1 is missing or on musl.
- Latest version + sha256 checksums come from the channel's
  `linux-client/version.json` (`latestVersion`, asset → sha256), parsed with
  sed (no jq). Checksums exist only for the latest release; pinned older
  versions skip verification with a warning.
- Downloads `drivetek-connect-client-<arch>-<ver>.<ext>` from
  `github.com/t1nk333r/drivetek-connect-desktop/releases/download/dtc-<ver>/…`.
  Arch installs pass `--ask=4` so pacman removes a pre-1.5 `drivetek-connect`.
- Uses `sudo`, or `doas` if sudo is missing.
- The release workflow publishes the repo copy to `gh-pages` with each release.

## CI

- `test.yml`: on PRs and pushes to `main`/`linux`: Linux vet + test with
  `-tags gtk3`; Windows vet (`-unsafeptr=false`, the WTS EventData cast) and build.
  (The `linux` branch no longer exists; daily work is on `dev`.)
- `linux.yml`: tag `linux-X.Y.Z[-rc.N]` or manual dispatch. Matrix amd64
  (`ubuntu-24.04`) / arm64 (`ubuntu-24.04-arm`), both in `container:
  ubuntu:22.04`. Installs nfpm v2.48.0 with `GOTOOLCHAIN=auto` (nfpm needs a
  newer Go than go.mod). Uploads deb/rpm/zst/tar.gz; release job builds and
  signs the manifest → `linux-latest.sig`, creates a draft release
  (prerelease for `-rc.`).
- `drivetek-release.yml`: tag `dtc-X.Y`; the release this fork uses (see
  `DRIVETEK.md`). Upstream's `windows.yml` was removed; `linux.yml` is
  upstream's and unused.
- `aur.yml`: above.
- Actions are pinned by commit SHA.

## Public docs to keep in sync

When packaging or install steps change, also update:
- `../docs/content/docs/manage/clients/platforms/linux.mdx` (install tabs per
  format, systemd/OpenRC tabs, "Other Distributions", update, uninstall)
- `../landing-v4/` downloads page. A session on 2026-11-09 added `.tar.gz`
  support there (release lookup, an "Other distributions (Gentoo, Void)"
  entry), but as of 2026-11-09 evening **none of it is in landing-v4**
  (clean tree, no `tar.gz` anywhere), so it was discarded or never kept.
  The docs repo's `linux.mdx` does have the tarball sections.
- `README.md` compatibility line
- `BUILD_STEPS.md`
