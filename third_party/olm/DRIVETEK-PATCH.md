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
  and `APISocketOwner`, `api/api_unix.go`, `api/api_peercred_unix.go`,
  `api/api_peercred_linux.go`, `api/api_peercred_darwin.go`,
  `api/api_peercred_other.go`, `api/api_windows.go`). Upstream's socket is
  0666 and its pipe allows Everyone, so any local user could `/disconnect`
  then `/connect` the root/SYSTEM tunnel to their own server, with
  `subnetRouter` turning on IP forwarding, or fake the posture with
  `/metadata`. Restricted, Linux serves only connections whose `SO_PEERCRED`
  UID is root or the owner, Windows gives the pipe a DACL of SYSTEM,
  Administrators and the owner SID, and both refuse `/connect`,
  `/metadata`, `/switch-org` and `/exit` with 403. `/switch-org` restarted
  the tunnel with the running config and only a new org ID, past the
  app's per-org settings (the app switches orgs by restarting the tunnel
  itself); `/exit` tore the tunnel down but left the status saying
  connected, and the app never used it. Tests:
  `api/restricted_linux_test.go`.
- **Owner lifecycle on a restricted API** (`api.AllowOwnerLifecycle`,
  `olm.OlmConfig.RestrictAPIOwnerLifecycle`, default off; the desktop app
  leaves it off). An embedder that sets it keeps `/exit` and `/switch-org`
  on the restricted socket, still refusing `/connect` and `/metadata`. The
  CLI fork (`drivetek-connect-cli`, which vendors this folder) needs it:
  its `down` stops its own tunnel with `/exit` (its `OnExit` ends the
  process, so the status question doesn't arise) and its org switch calls
  `/switch-org`. Only root/SYSTEM, administrators and the owner can open the
  socket, so this lets nobody else in. macOS now checks the owner too
  (`api/api_peercred_darwin.go`, `LOCAL_PEERCRED`): a restricted socket there
  was chmod 0600 and root-owned, ignoring the owner, so the CLI's user
  couldn't reach their own tunnel; it now gets the Linux treatment (0600,
  chowned to the owner UID, peer UID checked on accept). Test:
  `TestRestrictedOwnerLifecycle`.
- **Watchdog log** (`SpawnWatchdog` in `dns/override/watchdog_spawn_unix.go`;
  the desktop app doesn't start the watchdog). root opened
  `SpawnWatchdogConfig.LogFile` following links, mode 0644, and the CLI passes
  its client log, which under sudo is in the invoking user's home, so that
  user could have root append to any file. It is now opened with
  `O_NOFOLLOW` (0600 when created) and refused unless it is a regular file
  with one name (or `/dev/null`). Test: `TestSpawnWatchdogRefusesLinkedLog`.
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
  token, its `InitialFingerprint` and `InitialPostures` (serial number,
  hostname, username) in "Starting tunnel with config", and the WireGuard
  private key.
- **Websocket message size limits** (`websocket/client.go`: `maxMessageSize`,
  `SetReadLimit` in `establishConnection`, `gunzipMessage`). Upstream read
  messages with no limit and gunzipped binary frames with `io.ReadAll`, so a
  server could exhaust the root/SYSTEM process's memory with one huge frame
  or a gzip bomb. A message is now capped at 32 MiB on the wire and after
  inflating. The largest legitimate one is `olm/dns/blocklist` (up to three
  zlib+base64 domain lists, about 9 MiB for a million domains); connect
  and sync messages for a big org can also pass 4 MiB (their `data` is
  capped at 16 MiB, see "Raw message data"). A larger frame closes the connection (1009) and
  the client reconnects; an inflated message over the cap is dropped and
  logged. Tests: `TestGunzipMessage` (`websocket/limits_test.go`).
  The 32 MiB cap alone did not bound memory: the message was decoded into
  `interface{}`, about 40 bytes of heap per input byte (some 1.3 GiB for
  32 MiB). See "Raw message data" below.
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
  behavior (the peer monitor rules need replies from the tunnel, as does
  the proxy's own tunnel-IP rule; the exit node NAT rules are directed, see
  below). The proxy registers its
  handler for the host direction only, plus a drop rule for peer packets to
  the proxy IP, which the host would otherwise route straight back into the
  tunnel when IP forwarding is on (subnet router). Tests:
  `device/rule_direction_test.go`.
- **Blocklist inflate cap** (`olm/dns_blocklist.go` `decodeDNSBlocklist`):
  the zlib payload is read through a 256 MiB limit, since even a message
  under the websocket cap can inflate about 1000x. A message over the
  websocket cap is now logged at Error before the reconnect. Test:
  `olm/dns_blocklist_limit_test.go`.
- **Blocklist memory** (`dns/blocklist.go` `LoadBlocklist`,
  `finishBlocklist`; `olm/dns_blocklist.go` `runBlocklistWorker`). The
  inflate cap did not bound memory: a 4-byte line costs an 8-byte hash plus
  append's spare capacity, `slices.Clip` kept the whole backing array, and
  every message started its own decode goroutine that checked for a newer
  message only afterwards (about 1.5 GiB for one 340 KB message; a burst
  could exhaust memory). `LoadBlocklist` now stops past
  `MaxBlocklistEntries` (4M entries, 32 MiB of hashes, four times the
  largest real list) with `ErrTooManyEntries`, the hashes are copied into a
  right-sized slice, and one worker decodes only the newest pending message,
  dropping work a newer message or `clearDNSBlocklist` made stale before
  and between the three decodes. Tests: `TestLoadBlocklistCapsEntries`,
  `TestLoadBlocklistKeepsNoSpareCapacity` (`dns`),
  `TestDecodeDNSBlocklistCapsEntries`, `TestBlocklistWorkerDropsStaleJobs`
  (`olm`).
- **Server-sent WireGuard keys** (`peers/wgkey.go`; `AddPeer`, `UpdatePeer`,
  `RelayPeer`, `UnRelayPeer`, `LocalPeer` in `peers/manager.go`;
  `peers/peer.go`; `connectExitNode`). Upstream converted server keys with
  newt's `util.FixKey`, which calls `logger.Fatal` (os.Exit) on bad base64:
  one malformed key killed the root/SYSTEM process, left its routes and DNS
  behind, and crash-looped it on reconnect. `AddPeer`, `UpdatePeer` (which
  every add, update, connect and sync path goes through) and
  `connectExitNode` now refuse a key that isn't base64 of 32 bytes with a
  logged error, and a local `peers.FixKey` returns an error instead of
  exiting. The one `util.FixKey` call left (`handleConnect`) converts this
  device's own, already parsed private key. Tests: `peers/wgkey_test.go`,
  `TestConnectExitNodeRefusesBadKey`.
- **Raw message data** (`websocket/client.go`: `WSMessage.Data` is
  `json.RawMessage`, `maxDataSize`; every handler in `olm/`). Handlers decode
  the raw JSON straight into their own types instead of the
  `interface{}`-then-re-marshal round trip, and a message's `data` is capped
  per type: 32 MiB for `olm/dns/blocklist`, 16 MiB
  (`maxFullSetDataSize`) for the two messages that carry the org's whole
  site and peer set, `olm/wg/connect` and `olm/sync` (a big org can pass
  4 MiB, and a dropped connect would leave the client never connecting);
  4 MiB for everything else, which carries one site, peer or exit node. An
  oversized message is dropped and logged at Error with its type and size. A message with no `data` key gets JSON `null`
  (`normalizeData`), as upstream's decode gave, since an empty
  `json.RawMessage` fails to unmarshal and `olm/error` and `olm/terminate`
  would otherwise be ignored. Outgoing messages use `outgoingMessage`.
  Tests: `TestMessageDataLimits`, `TestFullSetMessagesKeepMessageLimit`,
  `TestReadPumpMessageWithoutData`.
- **Message shape limits** (`websocket/shape.go` `checkJSONShape`, called
  in `readPumpWithDisconnectDetection` before any handler). The byte caps
  did not bound memory: each 3-byte `{}` in `{"sites":[{},{},…]}` decodes to
  a 216-byte `SiteConfig`, so a 32 MiB connect or sync reached about
  8.3 GiB, `SyncData.ExitNodes` about 21x, and a batched
  `olm/wg/peer/add` under 4 MiB about 1 GiB. A message's `data` is now
  scanned first (no allocation) and dropped, logged at Error, when an array
  has over 20,000 elements (`maxJSONArrayLen`; one client never runs that
  many site peers, and 20,000 `SiteConfig`s are about 4 MiB), it holds
  over 500,000 values (`maxJSONValues`; a 5,000-site org with three local
  endpoints, four subnets and ten aliases a site is about 250,000 values
  and 5.5 MiB), or nests over 32 deep (`maxJSONDepth`; real messages nest
  four). The largest `{}` flood the caps allow decodes in about 20 MiB.
  With the value cap in place connect and sync need no more than 16 MiB.
  Tests: `websocket/shape_test.go` (the flood, a 5,000-site org, the read
  pump).
- **Dropped connect and sync in the status** (`OnMessageRejected`,
  `rejectMessage` in `websocket/client.go`; `rejectedMessageError` in
  `olm/olm.go`). A connect or sync dropped by the size or shape limits
  left the client never registering (or on stale sites) with only a log
  line. The read pump now reports it, and olm sets the status error
  (`SetOlmError`, and `OnOlmError`) to `CONNECT_MESSAGE_TOO_LARGE` or
  `SYNC_MESSAGE_TOO_LARGE` with the limit it broke, while the client is
  still the current tunnel's. The desktop app stops a tunnel that reports
  an error before it is running and shows the message; a sync error while
  running stays in the status until the next registration clears it.
  Other dropped messages are still only logged. Tests:
  `TestReadPumpReportsRejectedFullSet`, `TestRejectedMessageError`.
- **Local API limits** (`api/api.go` `Start`; `/jit-connect` and
  `SwitchOrg`/`StartTunnel`/`StopTunnel` in `olm/olm.go`). Request bodies are
  capped at 64 KiB (`http.MaxBytesHandler`), headers at 16 KiB, and the
  server has `ReadHeaderTimeout` 5 s, `ReadTimeout` 15 s, `IdleTimeout` 60 s
  (no `WriteTimeout`: an org switch or trust store install can take a
  while). `/jit-connect` refuses past 256 pending peer-init senders and drops
  each entry after 30 s (its sender gives up after 10 tries 2 s apart).
  `lifecycleMu` serializes `SwitchOrg`, `StopTunnel` and `StartTunnel`'s
  check-and-set of `tunnelRunning` and setup (released once it is running,
  after `Connect`, which now goes through the local `ws`),
  so parallel `/switch-org` and `/disconnect` calls can't run two tunnels.
  `SwitchOrg` starts the new tunnel in a goroutine after releasing the lock,
  so every stop bumps `stopGen` (even with nothing running) and the switch's
  start (`startTunnel` with the `stopGen` it captured) gives up if a stop
  took the lock first. Tests: `TestRequestBodyLimit`,
  `TestStopCancelsPendingSwitchOrgStart`.
- **Teardown under lifecycleMu** (`Close`, `closeLocked`, `closeFor` in
  `olm/olm.go`; `handleTerminate`, `handleRestart` in `olm/connect.go`).
  The `/exit` API, `olm/terminate` and an auth error called `Close`
  unlocked: one between `NewClient` and `Connect` set `o.websocket` to nil
  under `startTunnel` (a nil-pointer panic in the root process, routes and
  DNS left behind), and two at once raced. `Close` now takes `lifecycleMu`
  and runs once per tunnel (`closed`, cleared when a tunnel starts);
  `stopTunnelLocked` calls `closeLocked`. The terminate and auth-error
  handlers change the status and close only while their client is still
  `o.websocket` (`isCurrentClient`, `closeFor`), so one that waited out a
  stop and a new start leaves the new tunnel alone. `olm/restart` stops under the lock only if its client is
  still current, then starts with `startTunnel(cfg, gen, true)` and the
  `stopGen` of that stop, so a `/disconnect` or `/switch-org` in between is
  no longer undone. `Close` waits for the websocket's running handler
  (see "Handlers finish before teardown"), so the handlers that take the
  lock run on their own goroutine. Tests:
  `olm/close_race_test.go` (run with `-race`).
- **Restricted socket mode** (`api/api_unix.go`,
  `restrictListener` in `api/api_peercred_unix.go`). A restricted socket was
  0666 and filtered by `SO_PEERCRED` only after accept, so any local user
  could fill the listen backlog. It is now 0600 and owned by the owner UID
  (root-only without an owner; root always connects), never 0666 even
  briefly, and the peer check stays. Without root, giving the socket to
  another UID fails and `Start` returns the error. Tests:
  `TestRestrictedSocketMode`, `TestRestrictedRefusesOtherUsers`.
- **Exit node rules and changes** (`connectExitNode`, `checkExitNodeAddrs`
  in `olm/exitnode.go`). The ServerIP NAT rule ran on packets from the
  tunnel too, so a peer could send to the exit node's ServerIP and record a
  flow in `ExitNodeNAT`; it is now `RuleUpstream` and the TunnelIP rule
  `RuleDownstream`. An exit node changed under the same public key (new
  TunnelIP, ServerIP or endpoint) skipped `removeExitNodePeerLocked` and
  left the old allowed IP, address, route and NAT rules; anything but an
  alias change now removes the old exit node first. The comparison uses
  parsed values (`exitNodeIdentityOf`: endpoint as host:port with the relay
  port applied, ServerIP as an address, TunnelIP as a prefix), so a sync
  that spells the same exit node differently changes nothing. The new
  endpoint is resolved and every check (addresses, `CheckAllowedIP`,
  `CheckUAPIValue`) runs before the old exit node is removed, so a DNS
  failure or bad value keeps it. A TunnelIP or ServerIP equal to the
  tunnel's own address or the DNS proxy address is refused. If `IpcSet`
  fails the secondary address is removed again, and the DNS proxy accepts
  the address as a source (`SetExitNodeSource`) only after `IpcSet`
  succeeds. The resolved endpoint must also parse as ip:port
  (`peers.CheckEndpoint`), since `host:99999` passed the value check and
  failed `IpcSet` half way, after the old exit node was gone; if `IpcSet`
  fails anyway, the half-added peer is removed (`peers.RemovePeer`). Tests:
  `TestCheckExitNodeAddrs`, `TestExitNodeIdentity`,
  `TestConnectExitNodeKeepsOldOnBadNew`.
- **DNS proxy source check** (`fromThisHost`, `SetExitNodeSource` in
  `dns/dns_proxy.go`). The host-direction rule served any source, so with IP
  forwarding on (a Docker host, say) a LAN host routing the utility subnet
  through this machine could use the proxy and the block page. Only packets
  from the tunnel IP, or the connected exit node's secondary address (which
  the OS may pick as the source), are served; others are dropped. On Linux
  that is not enough with a generic MASQUERADE out of the tunnel, which
  gives a forwarded LAN query the tunnel IP, so while the proxy runs (as
  root) an nftables table `olm_dns_proxy` drops forwarded packets to the
  proxy IP (`dns/forward_guard_linux.go`, added in `Start`, removed in
  `Stop`; a failure is logged, not fatal). Packets that came in on a local
  container or VM bridge are accepted first (`localBridgePrefixes`:
  `iifname` `docker*`, `br-*`, `virbr*`, `cni*`, `podman*`, `veth*`,
  `lxcbr*`, `lxdbr*`, `incusbr*`): with systemd-resolved, Docker gives
  containers on the default bridge the tunnel link's DNS server, the proxy
  IP, and their queries reach it forwarded and MASQUERADEd to the tunnel
  IP, as upstream allowed. The trade-off: those containers and VMs use the
  proxy (and the tunnel's private DNS) like the host does, and the
  exemption goes by interface name only, so a physical NIC enslaved to a
  bridge with one of those names (a hand-made `virbr0` bridging the LAN,
  say) lets that LAN through too; a LAN bridge named `br0` is still
  blocked, since `br-*` needs Docker's hyphen. Tests:
  `dns/source_check_test.go`, `TestForwardGuardRulesExemptLocalBridges`
  (the rules built; applying the table needs root and has no automated
  test).
- **Subnet router** (`subnetrouter/subnetrouter_linux.go`; not reachable
  from the desktop app, which never sets `SubnetRouter`). The forward chain
  accepted everything to and from the tunnel. Now forwarding to the DNS
  proxy address is dropped (SNAT would otherwise make LAN queries look like
  the host's own), the LAN may open connections into the tunnel (the accept
  rule also requires `iifname` not the tunnel, so peer-to-peer traffic
  through this host is not forwarded and SNATed), and from
  the tunnel only `ct state established,related` is accepted, the rest
  dropped. `enableIPForward` records that it turned forwarding on, and the
  value it wrote, in `/run/olm-subnetrouter-ip_forward` first. After a
  crash the next `Enable` keeps that ownership (its cleanup, `removeTable`,
  no longer touches forwarding) and the next `Disable` turns forwarding off,
  but only while `ip_forward` still holds the value olm wrote; otherwise it
  leaves it and drops the record. `ip_forward` is a single 0/1 switch, so a
  program that relied on it being on without changing it can't be told
  apart. No automated test (needs root and nftables).
- **Block page CA folder race** (`prepareCADir`, `ensureTrustedDir`,
  `checkCADir` in `blockpage/cadir.go`; `pathTrusted` in
  `blockpage/cadir_windows.go`; `restrictDir` in `blockpage/trust_windows.go`;
  `readCA`, `writeCA`, `removeCAFiles` in `blockpage/ca.go`;
  `reloadFromDiskLocked` in `blockpage/manager.go`). After setting an
  untrusted folder aside, olm created a new one and only set its DACL, so a
  user who recreated it in between kept owning it (and could change its
  DACL back). Now a folder is checked after it is created and refused
  (`errUntrustedCADir`) unless SYSTEM/Administrators (root or this user on
  Unix) own it; olm never takes over someone else's folder, whose open
  handles would outlast the change. A folder olm itself just created that
  still isn't trusted (a non-SYSTEM run on Windows, where new folders get the
  user as owner) fails at once with an error saying so, instead of being set
  aside again and again. On Windows `restrictDir` then makes
  Administrators the owner along with the protected DACL, through a handle
  opened on the folder itself (a reparse point is refused, and nothing is
  propagated to entries inside), and `pathTrusted` checks one handle and
  also refuses hard-linked files. The folder and its parent are checked
  again right before the CA is read (also on reload), written or deleted;
  `removeCAFiles`, which the desktop app's uninstall cleanup runs as SYSTEM
  or root, refuses an untrusted folder instead of deleting from it. Tests:
  `TestCADirCheckedBeforeUse`, `TestRemoveCAFilesMissingFolder`,
  `TestEnsureTrustedDirFailsClosed`, `TestEnsureTrustedDirOwnFolderUntrusted`
  (`blockpage/cadir_unix_test.go`).
- **Block page CA template** (`checkCATemplate` in `blockpage/ca.go`,
  called by `readCA`, so on load and reload). olm adds the CA it finds in
  its folder to the machine's trusted roots, and checked only that the key
  matched. A loaded CA must now be what `generateCA` makes: a self-issued,
  self-signed P-256 ECDSA certificate with olm's subject (common name
  `Pangolin Block Page CA` with an optional ` (host)`, organization
  `Pangolin`, nothing else), basic constraints CA with path length 0, key
  usage cert and CRL sign only, extended key usage server auth only, a
  subject key ID matching the key, no extensions beyond those five, and a
  validity of `caValidity` plus the backdate (within a minute) that has
  started. Anything else is unusable and replaced with a new CA, so a CA
  planted in the folder (no EKU restriction, code signing, intermediates)
  is never trusted. The macOS app makes its own CA for olm
  (`BlockPageCA.swift` in drivetek-connect-apple) to the same template but
  encodes it differently, so the subject is compared as parsed attributes
  (exactly one common name and one organization, any order, any string
  type; `onlyCAName`), the issuer must hold the same attributes as the
  subject (`sameNames`), and the subject key ID may be either the SHA-1
  of the SubjectPublicKeyInfo (`keyID`, Go) or of the raw public key point
  (`pointKeyID`, the app). Tests: `blockpage/ca_template_test.go`
  (`TestMacAppCAPassesTemplateCheck` builds a CA the way the app does).
- **WireGuard config values** (`peers/wgkey.go` `CheckUAPIValue`,
  `CheckAllowedIP`; used in `peers/peer.go`, `peers/manager.go`,
  `olm/exitnode.go`): server-sent allowed IPs and endpoints are written into
  WireGuard's line-based config, so a newline could add lines of the server's
  choosing. Allowed IPs must parse as prefixes and endpoints may contain no
  whitespace, control characters or `=`, and must parse as ip:port
  (`CheckEndpoint`, in `ConfigurePeer` and `connectExitNode`). `AddPeer`,
  `UpdatePeer` (`cleanSiteAllowedIPs`, see "Site checks before changes"),
  `AddRemoteSubnet`, `AddAlias` and
  `addAllowedIp` check the allowed IPs before claiming or recording any, so
  a refused value no longer leaves a claim behind. Tests:
  `peers/uapi_values_test.go`.
- **Wildcard patterns** (`matchWildcard`, `CheckPattern`,
  `ValidMatchDomains` in `dns/dns_records.go`; `AddRecord`, `NewDNSProxy`,
  `SetMatchDomains`, `applyDNSConfigUpdate` in `olm/dns_config.go`,
  `addDNSRecord` in `peers/manager.go`). Upstream matched alias and match
  domain patterns with a recursive matcher that backtracked exponentially
  in the stars: `************z` against a long name took hours, holding the
  record store's read lock, so alias updates blocked inside `AddPeer`
  (holding the peer manager's lock), DNS stopped, and a stop hung in the
  peer manager's `Close` while holding `lifecycleMu`. The matcher is now an
  iterative two-pointer glob match (pattern length times name length at
  worst) with the same meaning (`*` any run of bytes including dots, `?`
  one byte, a leading `*.` needs at least one byte before the dot), and a
  pattern or record name over 253 characters (`MaxPatternLen`, not
  counting a trailing dot) or with more than 16 stars (`MaxPatternStars`)
  is refused with a log line: an alias record (`AddRecord`), or a match
  domain from the server's `dnsConfig` (connect and `olm/wg/dns/update`)
  or the local API's `/connect`. If none of the server's match domains is
  valid the current list stays, since an empty one matches every name.
  Tests: `dns/wildcard_match_test.go` (the old matcher kept as the
  reference and compared on 200,000 random patterns and names).
- **Handlers finish before teardown** (`WaitHandlers`, `RunHandler`,
  `beginHandler` in `websocket/client.go`; `closeLocked`,
  `handleAuthError` in `olm/olm.go`; `olm/terminate` registration).
  Server message handlers run on the websocket read goroutine without
  `lifecycleMu`, and a stop tore the tunnel down (setting `peerManager`,
  `dnsProxy`, `middleDev`, `dev` to nil) while one was still running, so a
  restart followed at once by a connect could panic mid-teardown in the
  root/SYSTEM process or build a device, routes and DNS settings that
  nothing removed. `closeLocked` now closes the websocket first and waits
  for the running handler (`WaitHandlers`); after that the client runs no
  handler, `OnConnect` or `OnTokenUpdate` callback. `olm/terminate` and
  the auth error callback take `lifecycleMu` (through `closeFor`), so they
  run on their own goroutine and the wait can't deadlock; they still
  change the status and close only while their client is current.
  `tunnelRunning` and `registered` are `atomic.Bool`, since handlers read
  them while a stop writes them. A handler must not call `Close`,
  `StopTunnel` or `SwitchOrg` on its own goroutine. Tests:
  `olm/handler_wait_test.go`, `websocket/handlers_wait_test.go` (run with
  `-race`).
- **Exit node ping** (`olm/exitnode_ping.go`, the `olm/ping/exitNodes`
  handler in `olm/olm.go`). The server's candidate exit nodes (up to
  20,000 under the shape limits) were each HTTP-GET three times from the
  root/SYSTEM process by newt's `exitnode.PingExitNodes`, 5 s a try,
  following redirects, one after another on the read goroutine, and each
  error's text went back to the server in `pingResults`: a scanner of the
  client's LAN and loopback with the results reported, and hours of
  blocked messages. Now `pingExitNodes` (newt is unchanged) pings at most
  16 nodes (`maxPingExitNodes`; the rest are left out), concurrently,
  under one 10 s deadline, on its own goroutine; the registration it sends
  runs through `RunHandler`, so a stop waits for it or it doesn't run. The
  dialer resolves the host and refuses it unless every address is public
  (not private, loopback, link-local, multicast or unspecified), then
  dials a checked address, so DNS can't switch it after the check;
  redirects are not followed and no proxy is used; a failure is sent as
  `ping failed` and logged locally. A single exit node is still reported
  unpinged. Private (RFC 1918, ULA) addresses are allowed when the
  tunnel's own server (`TunnelConfig.Endpoint`) resolves to private
  addresses only (`serverOnPrivateNetwork`: a LAN-only deployment, whose
  nodes share the network of a server the client already trusts).
  Otherwise a node at a private address isn't contacted and is left
  unmeasured: it is dropped from `pingResults` when another node answered,
  and when none did, the first unmeasured node (the previously connected
  one, if any) is sent alone, latency 0 and no error, as newt sends a
  single node, so the server (which skips nodes with an error) still
  registers the client. Loopback, link-local, multicast and unspecified
  addresses are always refused and reported as `ping failed`. What the
  server can still learn is one bit per registration: whether a name it
  offers resolves to a private address here. Tests:
  `olm/exitnode_ping_test.go`.
- **Registration interval race** (`registerMu` in `olm/olm.go`). The exit
  node ping's registration (its own goroutine, through `RunHandler`) set
  `stopRegister`/`updateRegister` while `handleConnect` on the read
  goroutine cleared them, unsynchronized; both, the websocket `OnConnect`
  check and the teardown now take `registerMu`, and the registration checks
  `registered` under it. Run `go test -race ./olm/`.
- **Subnet and alias counts** (`olm/site_limits.go`; connect, sync, peer
  add and update, and the `data` add, remove and update handlers;
  `siteClaims`, `siteOwned`, `subnetRefs` in `peers/manager.go`). Under
  the shape limits a connect could carry about 480,000 remote subnets,
  each a route through newt's `AddIPv4IncludedRoute`, which scans every
  route added so far for a duplicate, and `RemovePeer` and `UpdatePeer`
  scanned every peer's subnets and every claim. A message with more than
  50,000 subnets and aliases (`maxSiteEntriesPerMessage`) is now dropped
  and logged; a dropped connect or sync also sets
  `CONNECT_MESSAGE_TOO_LARGE` or `SYNC_MESSAGE_TOO_LARGE` in the status.
  The peer manager keeps per-site indexes of claims and owned allowed IPs
  (maintained by `claimAllowedIP`, `releaseAllowedIP`, `setOwnerLocked`,
  `deleteOwnerLocked`), so removing a site and listing what it owns cost
  its own entries, and counts the tracked sites per remote subnet
  (`refSubnetsLocked`, `unrefSubnetsLocked`), so a route is added only
  when no other site has it and removed with its last site: newt never
  sees a duplicate, and repeated subnets within a site are dropped
  (`cleanSiteAllowedIPs`). Per-site list edits (`AddRemoteSubnet`,
  `removeAllowedIp`) still scan that site's list. The cap is per message;
  many messages can still add up to more routes. Tests:
  `TestCheckSiteEntries` (`olm`), `TestClaimIndexes`, `TestSubnetRefs`
  (`peers/site_entries_test.go`).
- **Site checks before changes** (`cleanSiteAllowedIPs`, `precheckSite`,
  `AddPeer`, `UpdatePeer` in `peers/manager.go`; `ResolveSiteEndpoint`,
  `configurePeerResolved`, `relayEndpoint` in `peers/peer.go`; the
  unrelay handler in `olm/peer.go`). The allowed IP check refused a whole
  site for one blank or space-padded subnet, which `ConfigurePeer` trims
  and skips; entries are now trimmed, blank ones and repeated subnets
  dropped, and a site without a public key (JIT, alias-only), which never
  becomes a WireGuard peer, has its bad entries logged and dropped instead
  of being refused. The endpoint is resolved and checked
  (`CheckUAPIValue`, `CheckEndpoint`) and the server IP checked before the
  lock, any alias record or claim, or (for an update) removing the old
  WireGuard peer; the resolved endpoint goes into the peer's config unless
  the relay state changed in between. If `ConfigurePeer` still fails, a
  new site's claims and alias records are released. A relayed site was
  rebuilt (on an update or a promotion) with its relay host and the
  WireGuard port 51820; it now uses the relay port `RelayPeer` recorded,
  which an update carries over from the old peer (`carryRelay`: the port
  isn't on the wire) while it names the same relay host or none.
  An unrelay whose endpoint doesn't resolve now leaves that site relayed
  instead of calling `UnRelayPeer` with an empty endpoint. Tests:
  `TestCleanSiteAllowedIPs`, `TestPrecheckRefusesBeforeChanges`,
  `TestRelayEndpointKeepsRelayPort`, `TestCarryRelayKeepsRelayPort`
  (`peers/site_entries_test.go`),
  `TestBadAllowedIPsAreNotClaimed`.
- **Keyed blocklist hash** (`hashLower`, `hashSeed` in
  `dns/blocklist.go`). Entries were unkeyed 64-bit FNV-1a hashes, so whoever
  writes a list could craft an entry colliding with a domain of its choice:
  blocking it while the list shows something else, sending it to the block
  page with a certificate from the local CA, or unblocking it through the
  allow list. The hash is now `hash/maphash` with a random seed per
  process (lists are rebuilt from names in each process, never stored as
  hashes). Entries stay 8 bytes; the entry cap and the exact-size slice
  are unchanged, and lookups still don't allocate. Test:
  `TestHashLowerKeyed`.
- **DNS proxy concurrency** (`maxInflight`, `acquireInflight` in
  `dns/dns_proxy.go`). Each UDP query and TCP connection got its own
  goroutine without limit, each able to wait seconds on an upstream. At
  most 256 are served at once; past that a UDP query is dropped (the
  client retries) and a TCP connection closed.
- **Forward guard cleanup** (`RemoveForwardGuard` in
  `dns/forward_guard_linux.go`, a no-op in `forward_guard_other.go`).
  Removes the `olm_dns_proxy` nftables table, for the app's uninstall
  cleanup after a run that didn't stop cleanly. Needs root.

When bumping olm, re-apply these with the monitor fix above.
