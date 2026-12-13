#!/bin/sh
# deb "purge" also removes saved secrets, state and logs.
[ -d /run/systemd/system ] && systemctl daemon-reload >/dev/null 2>&1
if [ "$1" = purge ]; then
    rm -rf /var/lib/drivetek-connect-client /var/log/drivetek-connect-client /etc/drivetek-connect-client
fi
exit 0
