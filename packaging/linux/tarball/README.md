# Drivetek Connect for Linux

This archive is for distributions without a Drivetek Connect package (Gentoo,
Void, Alpine, Slackware, ...). On Debian, Ubuntu, Fedora, openSUSE or Arch,
install the deb, rpm or Arch package instead: those update themselves from the
app.

## Requirements

- x86_64 or ARM64, glibc 2.35 or newer (musl systems need a glibc
  compatibility layer)
- GTK 3 and WebKitGTK 4.1 (Gentoo: `net-libs/webkit-gtk:4.1`; Void:
  `libwebkit2gtk41`)
- systemd or OpenRC to run the background service, or start
  `drivetek-connect-client --daemon` as root yourself

## Install

    tar xzf drivetek-connect-client-<arch>-<version>.tar.gz
    cd drivetek-connect-client-<arch>-<version>
    sudo ./install.sh

This installs to `/usr/local` (set `PREFIX` to change it) and starts the
background service. Open Drivetek Connect from your applications menu. On
GNOME, log out and back in, then run
`gnome-extensions enable drivetek-connect@drivetek.sa` to show Drivetek
Connect in the top bar.

Run `./install.sh --help` for the options, including `DESTDIR` for building a
distribution package from this archive.

Versions before 1.5 were named `drivetek-connect`. Installing this one over
such a copy removes the old files and service and keeps your sign-ins.

## Update

The app tells you when a new version is out but can't install it from this
archive. Download the new archive and run its `install.sh` again: it replaces
the files and restarts the service, keeping your sign-ins.

## Uninstall

    sudo /usr/local/lib/drivetek-connect-client/uninstall.sh

Your sign-ins and logs stay in `/var/lib/drivetek-connect-client` and
`/var/log/drivetek-connect-client`; delete those too to remove them.

## What's inside

| File | Installed to |
| --- | --- |
| `bin/drivetek-connect-client` | `$PREFIX/bin/` |
| `share/applications/drivetek-connect-client.desktop` | `$PREFIX/share/applications/` |
| `share/icons/hicolor/256x256/apps/drivetek-connect-client.png` | `$PREFIX/share/icons/hicolor/256x256/apps/` |
| `share/gnome-shell/extensions/drivetek-connect@drivetek.sa/` | `$PREFIX/share/gnome-shell/extensions/` |
| `share/polkit-1/actions/sa.drivetek.connect.policy` | `/usr/share/polkit-1/actions/` |
| `etc/xdg/autostart/drivetek-connect-client-autostart.desktop` | `/etc/xdg/autostart/` |
| `lib/systemd/system/drivetek-connect-client.service` | `/etc/systemd/system/` (systemd) |
| `etc/init.d/drivetek-connect-client` | `/etc/init.d/` (OpenRC) |
