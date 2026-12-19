# Patched olm for Drivetek Connect

This folder is `github.com/fosrl/olm` **v1.11.2** (the module as `go mod download`
fetches it, license AGPL-3.0 in `LICENSE`) with two local changes. The desktop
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

## Change 2: route only the match domains to the tunnel (systemd-resolved)

Upstream's systemd-resolved configurator (`dns/platform/systemd.go`) always makes
the tunnel link the default DNS route with the root zone `~.`. The LAN link keeps
its own default route, so resolved asks both for every name. The ISP's resolver
answers NXDOMAIN for `*.internal`; when that answer came first it was cached, and
`licenses.internal` stopped resolving on luna for hours (18 December 2026). Every
`*.internal` name also leaked to the ISP.

With this change, when the tunnel's DNS match domains (`dnsMatchDomains` in the
client settings, or the org's or server's) can all be written as DNS suffixes
(`*.internal`, `*.corp.example`, `db.example`), the link gets those suffixes as
routing domains (`~internal`) and is **not** a default DNS route. Names under them
go only to the tunnel's resolver, and every other name stays on the system's DNS.
With no match domains, or any pattern that isn't a suffix (`*`, `host-0?.x`,
`a.*.x`), nothing changes: it keeps upstream's `~.` capture.

- `dns/platform/routing_domains.go`: `RoutingDomainsFromMatch` (test:
  `routing_domains_test.go`).
- `dns/platform/systemd.go`: `SetRoutingDomains`, used by `applyDNSServers`.
- `dns/override/match_domains.go`: `SetMatchDomains` hands the patterns to
  `SetupDNSOverride` without changing its signature on every platform;
  `dns_override_unix.go` passes them to the systemd-resolved configurator.
- `olm/dns_config.go`: records them before the override, and re-applies a running
  override when the server pushes new match domains.

NetworkManager, resolvconf, file, macOS and Windows configurators are unchanged.

## Bumping olm

1. Check whether the new upstream release fixes it (look at the
   `Already using a local endpoint` branch of `checkLocalEndpoints`). If it
   does, delete this folder and the `replace` line.
2. Otherwise replace this folder with the new release
   (`cp -r $(go env GOMODCACHE)/github.com/fosrl/olm@vX.Y.Z third_party/olm`,
   then `chmod -R u+w`), re-apply the change and the test, keep this file,
   update the version above, and bump the `require` line in `../../go.mod`.
3. Run `go test ./peers/monitor/` here and the desktop checks in `CLAUDE.md`.
