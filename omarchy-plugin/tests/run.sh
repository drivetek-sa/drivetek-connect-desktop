#!/usr/bin/env bash
# Everything this plugin can be checked for without a compositor. Offline: no
# client, no tunnel change, no shell restart; the fleet gate
# (tools/run-plugin-tests.sh) runs this file and lints the QML itself.
#
#   model.test.js   OLM status interpretation: states, sites (rtt in ns, 0 =
#                   unmeasured), routes without the tunnel's own subnet, and
#                   garbage kept as read_error.
#   ctl.test.py     bin/dtc-ctl against fake OLM and manager sockets in a temp
#                   run dir: client detection, stale sockets, the 'A' + uint32
#                   UI-action wire format and its exit codes.
set -uo pipefail

HERE="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"

failn=0
step() { printf '\n=== %s\n' "$1"; }
fail() { failn=$((failn + 1)); printf 'FAIL %s\n' "$1" >&2; }

step "model.test.js"
if command -v node >/dev/null; then
  node "$HERE/model.test.js" || fail "model.test.js"
else
  # No node (luna since the CachyOS reinstall): Qt's V4, the engine the shell
  # itself runs Model.js in. QT_FORCE_STDERR_LOGGING, or Qt logs to journald.
  echo "(node not found; running under Qt's JS engine)"
  QT_FORCE_STDERR_LOGGING=1 QT_QPA_PLATFORM=offscreen QML_XHR_ALLOW_FILE_READ=1 \
    timeout 60 /usr/lib/qt6/bin/qml "$HERE/qjs-run.qml" -- "$HERE/model.test.js" || fail "model.test.js"
fi

step "ctl.test.py"
python3 -I "$HERE/ctl.test.py" || fail "ctl.test.py"

printf '\n'
if ((failn == 0)); then
  echo "all tests passed"
else
  echo "$failn suite(s) failed"
fi
[[ $failn -eq 0 ]]
