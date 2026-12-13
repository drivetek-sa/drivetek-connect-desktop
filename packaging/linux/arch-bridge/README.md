# Arch bridge package

Before 1.5 the Linux package was `drivetek-connect`; from 1.5 it is
`drivetek-connect-client`, and `drivetek-connect` is the CLI's package. The
new package conflicts with and replaces `drivetek-connect<1.5`.

deb and rpm installs from before 1.5 take the new package as it is: their
in-app updater runs `apt-get install -y` or `dnf install -y`, which remove
the package it breaks or obsoletes. On Arch it runs
`pacman -U --noconfirm`, and `--noconfirm` answers **no** when pacman asks
whether to remove a conflicting package, so the install fails. pacman's
`replaces` only counts in `pacman -Syu` from a repository.

So the Arch entry those versions find in the update manifest
(`drivetek-connect-<arch>-<version>.pkg.tar.zst`) is this bridge instead:

- named `drivetek-connect`, version `1.4.99`: an upgrade of the old package to
  pacman, so nothing conflicts;
- the same files as the real package, so the app runs from it;
- its post_upgrade (`postinstall.sh`) stops and unhooks the old
  `drivetek-connect.service`, moves `/var/lib`, `/var/log` and `/etc`
  `drivetek-connect` to `drivetek-connect-client`, starts
  `drivetek-connect-client.service`, then starts a transient unit that waits
  for pacman's lock and runs `pacman -U --noconfirm --ask=4` on the real
  package, which the bridge carries. That removes the bridge
  (`conflicts=drivetek-connect<1.5`) and installs `drivetek-connect-client`.

If the hand-over fails, the app keeps working from the bridge, and the next
update replaces it: 1.5 and later pass `--ask=4` themselves.

`make package-linux` builds it as `build/drivetek-connect-<arch>-<version>.pkg.tar.zst`
after the real package, and `scripts/generate-linux-manifest.sh` lists it
under that name. Keep its file list in `nfpm.yaml` in step with
`packaging/linux/nfpm.yaml`.
