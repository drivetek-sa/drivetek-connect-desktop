#!/bin/sh
# Runs after install and upgrade. Arguments differ by format:
#   deb: configure <old version, empty on a new install>
#   rpm: 1 on install, 2 or more on upgrade
#   Arch post_install: <new version> (Arch upgrades run postupgrade-arch.sh)

# Before 1.5 this package was named drivetek-connect, with a service and
# folders of that name. It replaces that package, so a first install may be
# taking over from it: retire the old service before this one starts and move
# its saved state (sign-ins, Always-On, the UIs to reopen) to the new folders.
# The daemon moves anything left on its own start too (config/migrate_linux.go).
take_over_from_drivetek_connect() {
    if [ -d /run/systemd/system ]; then
        # rpm installs this package before it removes the old one, so the old
        # daemon may still run. Stopping it first lets it save the restart
        # state this daemon reads.
        if systemctl is-active --quiet drivetek-connect.service 2>/dev/null; then
            systemctl stop drivetek-connect.service >/dev/null 2>&1 || true
        fi
        systemctl disable drivetek-connect.service >/dev/null 2>&1 || true
        rm -f /etc/systemd/system/multi-user.target.wants/drivetek-connect.service
    fi
    for base in /var/lib /var/log; do
        old=$base/drivetek-connect new=$base/drivetek-connect-client
        if [ -d "$old" ] && [ ! -L "$old" ] && [ ! -e "$new" ]; then
            mv "$old" "$new" || true
        fi
    done
    # /etc is the administrator's: only the machine config moves (renamed by
    # the daemon).
    if [ -f /etc/drivetek-connect/pangolin.json ] && [ ! -e /etc/drivetek-connect-client ]; then
        mkdir -p /etc/drivetek-connect-client &&
            mv /etc/drivetek-connect/pangolin.json /etc/drivetek-connect-client/ &&
            rmdir /etc/drivetek-connect 2>/dev/null || true
    fi
    # deb keeps a removed package's config files; this one would start the
    # old binary's name (now the CLI's) at every sign-in.
    old_autostart=/etc/xdg/autostart/drivetek-connect-autostart.desktop
    if [ -f "$old_autostart" ] && grep -q '^Exec=drivetek-connect --autostart' "$old_autostart"; then
        rm -f "$old_autostart"
    fi
}
take_over_from_drivetek_connect

[ -d /run/systemd/system ] || exit 0

# preremove.sh leaves this when the package is removed. deb keeps passing the
# old version after "apt remove" (config files stay), so without it a reinstall
# would look like an upgrade and the service would stay off.
removed=/var/lib/drivetek-connect-client/.removed

upgrade=0
case "$1" in
    configure) [ -n "$2" ] && upgrade=1 ;;
    [2-9]) upgrade=1 ;;
esac
[ -e "$removed" ] && upgrade=0
rm -f "$removed"

systemctl daemon-reload >/dev/null 2>&1 || true
if [ "$upgrade" = 1 ]; then
    # The in-app updater runs this in its own unit and expects the restart.
    systemctl try-restart drivetek-connect-client.service >/dev/null 2>&1 || true
else
    # A copy that came through the Arch bridge package runs already, from
    # the same files (packaging/linux/arch-bridge/README.md); --now leaves
    # it running.
    systemctl enable --now drivetek-connect-client.service >/dev/null 2>&1 || true
fi
exit 0
