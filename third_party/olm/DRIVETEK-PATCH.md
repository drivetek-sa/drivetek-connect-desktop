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

## Security changes (14 December 2026)

From the fork's security sweep. Each is marked `Drivetek` in the code.

- **Restricted API** (`api/api.go` `SetRestricted`, `olm.OlmConfig.RestrictAPI`
  and `APISocketOwner`, `api/api_unix.go`, `api/api_peercred_linux.go`,
  `api/api_peercred_other.go`, `api/api_windows.go`). Upstream's socket is
  0666 and its pipe allows Everyone, so any local user could `/disconnect`
  then `/connect` the root/SYSTEM tunnel to their own server, with
  `subnetRouter` turning on IP forwarding, or fake the posture with
  `/metadata`. Restricted, Linux serves only connections whose `SO_PEERCRED`
  UID is root or the owner, Windows gives the pipe a DACL of SYSTEM,
  Administrators and the owner SID, and both refuse `/connect` and
  `/metadata` with 403. Tests: `api/restricted_linux_test.go`.
- **Block page CA folder** (`blockpage/cadir*.go`, called from
  `loadOrCreateCA`). Upstream restricts the folder only when it creates the
  CA, so a user who created `%ProgramData%\olm\blockpage` first could plant a
  CA that olm then adds to the machine's trusted roots. The folder, its
  parent and the CA files are now checked first and moved aside unless
  SYSTEM/Administrators (root or this user on Unix) own them and they aren't
  links. Tests: `blockpage/cadir_unix_test.go`.
- **IPv4-only conversions** (`peers/monitor/monitor.go`,
  `peers/monitor/exitnode.go`, `olm/exitnode.go`, `dns/dns_proxy.go`).
  `As4`/`To4` on a server-sent IPv6 address panicked and took down the
  privileged process; they now return an error or skip.
- **Browser policy folders** (`blockpage/policydir_linux.go`,
  `blockpage/browser_linux.go`, `writeFileAtomic` in `blockpage/ca.go`).
  Root wrote `policies.json` and the CA PEM into Firefox `distribution/`
  folders, including under `/opt/firefox`, which a user owns for a
  self-updating tarball install, through `os.WriteFile(path+".tmp")`. That
  user could symlink the `.tmp` name to `/etc/shadow`, or `distribution` to
  `/etc/opt/chrome/policies/managed`. Every folder from `/` down to a policy
  folder must now be root-owned, not group/other-writable and not a symlink
  (`checkPolicyDir`), or olm leaves that browser location alone and logs it
  once; a Firefox install folder failing the check is passed over (the CA
  goes to `/etc/firefox/policies`) unless it holds a `policies.json`, which
  olm would otherwise hide. Policy files are read with `O_NOFOLLOW`, and
  `writeFileAtomic` (all its callers) writes through `os.CreateTemp`
  (`O_CREATE|O_EXCL`, random name) then renames. Root-owned `/etc` and
  `/usr/lib` locations behave as before, except that a `policies.json` that
  is itself a symlink is now an error instead of being read through. Tests:
  `blockpage/policydir_linux_test.go`.
- **https-only block page URL** (`blockpage.CheckPageURL` in
  `blockpage/server.go`, `usablePageURL` in `olm/dns_blocklist.go`). The
  server's `pageUrl` could be plain http, so with the local CA trusted for
  every domain on its page list a server could swap an HTTPS site for an
  http page of its choosing. Only `https` URLs with a host and no user info
  are accepted; with any other URL olm logs it once and treats the block page
  as off for that list (`pageURL` empty, so `applyBlockPage` stops the
  server and the domains fail to resolve like other blocked ones). The
  server's redirect checks the same rule. Name constraints on the CA are not
  possible, since the domain list changes at run time. Tests:
  `TestCheckPageURL`, `TestServeHTTPFallbackPage` (`blockpage`),
  `TestUsablePageURL` (`olm`).
- **No credentials in debug logs** (`websocket/client.go`, `olm/olm.go`,
  `peers/peer.go`): the token request body, the token, sent message data and
  pings (both can carry the user token), `TunnelConfig`'s secret and user
  token, and the WireGuard private key.
- **Websocket message size limits** (`websocket/client.go`: `maxMessageSize`,
  `SetReadLimit` in `establishConnection`, `gunzipMessage`). Upstream read
  messages with no limit and gunzipped binary frames with `io.ReadAll`, so a
  server could exhaust the root/SYSTEM process's memory with one huge frame
  or a gzip bomb. A message is now capped at 32 MiB on the wire and after
  inflating. The largest legitimate one is `olm/dns/blocklist` (up to three
  zlib+base64 domain lists, about 9 MiB for a million domains); sync
  messages stay under 1 MiB. A larger frame closes the connection (1009) and
  the client reconnects; an inflated message over the cap is dropped and
  logged. Tests: `TestGunzipMessage` (`websocket/limits_test.go`).
- **Token request redirects** (`getToken` in `websocket/client.go`). The
  get-token POST followed 307/308 redirects, which resend its body (olm ID,
  secret, user token) to any host, http included. Its client now refuses
  every redirect, so a 3xx fails like any other non-200, and the error body
  and the success response are read through a 1 MiB `io.LimitReader`. It is
  the only `http.Client` in `websocket/`; the websocket dial doesn't follow
  redirects. Tests: `TestGetTokenRefusesRedirect`,
  `TestGetTokenBoundsErrorBody`.
- **DNS proxy only for the host** (`device/middle_device.go`:
  `RuleDirection`, `AddDirectedRule`; `Start` in `dns/dns_proxy.go`).
  `MiddleDevice` applied every rule to packets from WireGuard (`Write`) as
  well as from the host (`Read`), so a peer could send UDP/53 to the proxy IP
  and make the client resolve through its LAN resolvers and connect sites on
  demand. Rules now carry a direction; `AddRule` keeps upstream's both-ways
  behavior (the peer monitor and exit node rules need replies from the
  tunnel, as does the proxy's own tunnel-IP rule). The proxy registers its
  handler for the host direction only, plus a drop rule for peer packets to
  the proxy IP, which the host would otherwise route straight back into the
  tunnel when IP forwarding is on (subnet router). Tests:
  `device/rule_direction_test.go`.
- **Blocklist inflate cap** (`olm/dns_blocklist.go` `decodeDNSBlocklist`):
  the zlib payload is read through a 256 MiB limit, since even a message
  under the websocket cap can inflate about 1000x. A message over the
  websocket cap is now logged at Error before the reconnect. Test:
  `olm/dns_blocklist_limit_test.go`.

When bumping olm, re-apply these with the monitor fix above.
