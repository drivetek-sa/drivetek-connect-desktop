#!/bin/sh
# The Arch bridge package's post_upgrade (and post_install): takes over from
# the pre-1.5 drivetek-connect this package upgraded, starts the new service,
# then hands over to the real drivetek-connect-client package once pacman is
# done. See README.md here.

real=/usr/share/drivetek-connect-client/bridge/drivetek-connect-client.pkg.tar.zst

if [ -d /run/systemd/system ]; then
    # The old unit file went with the old package, but systemd still has
    # the unit loaded until the reload. Stopping the old daemon lets it save
    # who to reconnect, which the new daemon reads.
    systemctl stop drivetek-connect.service >/dev/null 2>&1 || true
    rm -f /etc/systemd/system/multi-user.target.wants/drivetek-connect.service
    systemctl daemon-reload >/dev/null 2>&1 || true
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
if [ -d /run/systemd/system ]; then
    systemctl enable --now drivetek-connect-client.service >/dev/null 2>&1 || true
fi

# pacman holds its lock until this transaction ends, so the real package is
# installed afterward, from a copy: installing it removes this package and
# the file with it. --ask=4 answers yes to removing this package, which its
# conflicts=drivetek-connect<1.5 asks. If this fails, the app still works
# from this package, and its next update replaces it the same way.
[ -f "$real" ] || exit 0
mkdir -p /var/lib/drivetek-connect-client
copy=/var/lib/drivetek-connect-client/bridge-handover.pkg.tar.zst
cp "$real" "$copy" || exit 0
handover="i=0
while [ -e /var/lib/pacman/db.lck ] && [ \$i -lt 600 ]; do sleep 1; i=\$((i + 1)); done
pacman -U --noconfirm --ask=4 '$copy'
rc=\$?
rm -f '$copy'
exit \$rc"
if [ -d /run/systemd/system ] && command -v systemd-run >/dev/null 2>&1; then
    systemd-run --unit="drivetek-connect-client-handover-$(date +%s)" --collect --quiet \
        --description="Drivetek Connect: install drivetek-connect-client" \
        /bin/sh -c "$handover" >/dev/null 2>&1 && exit 0
fi
nohup setsid /bin/sh -c "$handover" >/dev/null 2>&1 &
exit 0
