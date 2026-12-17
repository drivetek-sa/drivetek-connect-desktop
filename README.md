# Drivetek Connect for Windows and Linux

The Drivetek Connect desktop client: a tray app with a settings window that
connects this computer to your Drivetek networks, on Drivetek's server
(`p.aloqaili.xyz`) or your own self-hosted one. A background service manages
the tunnel and installs updates.

Based on Pangolin by Fossorial, Inc., AGPL-3.0
([fosrl/windows-linux](https://github.com/fosrl/windows-linux)). What this
fork changes, how it is named, released and updated: [DRIVETEK.md](DRIVETEK.md).

## Download & Install

- [Releases](https://github.com/drivetek-sa/drivetek-connect-desktop/releases):
  `drivetek-connect-amd64-<version>.msi` for Windows;
  `drivetek-connect-client-<arch>-<version>` `.deb`, `.rpm`, `.pkg.tar.zst`
  and `.tar.gz` for Linux.
- Linux, any distribution:
  `curl -fsSL https://drivetek-sa.github.io/drivetek-connect-desktop/get-linux.sh | sh`

Installed copies update themselves from signed manifests.

## Compatibility

- Windows: Compatible with Windows 10+
- Linux: Packages for Ubuntu 22.04+, Debian 12+, Fedora, openSUSE, and Arch Linux. Other distributions (Gentoo, Void, ...) can use the `.tar.gz` with its `install.sh`, which supports systemd and OpenRC and needs glibc 2.35+, GTK 3, and WebKitGTK 4.1.

## Documentation

[DRIVETEK.md](DRIVETEK.md) for users and releases, [docs/dev/](docs/dev/README.md)
for development.
