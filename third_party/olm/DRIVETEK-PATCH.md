# Patched olm for Drivetek Connect

This folder is `github.com/fosrl/olm` **v1.11.2** (the module as `go mod download`
fetches it, license AGPL-3.0 in `LICENSE`) with one local change. The desktop
module uses it through `replace github.com/fosrl/olm => ./third_party/olm` in
`../../go.mod`.

## The change

`peers/monitor/monitor.go`, `checkLocalEndpoints`: when a site's active local
endpoint passes its re-test, the monitor now reports the site to the status API
(`UpdatePeerStatus`: connected state, the test's RTT, the local endpoint,
`isLocal`).

Upstream, `checkHolepunchEndpoints` refreshes every site's `lastSeen` and RTT on
each tick but skips sites on a local endpoint, and nothing else refreshes them,
so a site on its LAN endpoint showed `lastSeen` frozen at the moment it went
local (and its first RTT). Test:
`TestCheckLocalEndpointsRefreshesActiveLocalPeerStatus` in
`peers/monitor/monitor_test.go`.

Upstream `main` still had the bug on 13 December 2026 (at `4bd0c91`).

## Bumping olm

1. Check whether the new upstream release fixes it (look at the
   `Already using a local endpoint` branch of `checkLocalEndpoints`). If it
   does, delete this folder and the `replace` line.
2. Otherwise replace this folder with the new release
   (`cp -r $(go env GOMODCACHE)/github.com/fosrl/olm@vX.Y.Z third_party/olm`,
   then `chmod -R u+w`), re-apply the change and the test, keep this file,
   update the version above, and bump the `require` line in `../../go.mod`.
3. Run `go test ./peers/monitor/` here and the desktop checks in `CLAUDE.md`.
