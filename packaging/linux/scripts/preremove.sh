#!/bin/sh
# Runs before removal and, for deb and rpm, before an upgrade replaces the
# package. Only a real removal stops the service and cleans up:
#   deb: remove | upgrade | ...    rpm: 0 on removal, 1 on upgrade
#   Arch pre_remove: <old version> (removal only)
case "$1" in
    upgrade|failed-upgrade|1) exit 0 ;;
esac
if [ -d /run/systemd/system ]; then
    systemctl disable --now drivetek-connect-client.service >/dev/null 2>&1 || true
    # Tells postinstall.sh that a later install is a reinstall, not an upgrade.
    mkdir -p -m 0700 /var/lib/drivetek-connect-client && touch /var/lib/drivetek-connect-client/.removed
    # The stopped daemon saved who was connected; a reinstall must not reconnect them.
    rm -f /var/lib/drivetek-connect-client/restart-state.json
fi
# With the service stopped, take the DNS block page CA out of the system trust
# store and browser policies, and delete its key.
/usr/bin/drivetek-connect-client --uninstall-cleanup >/dev/null 2>&1 || true
exit 0
