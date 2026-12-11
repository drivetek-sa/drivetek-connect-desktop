// Pure interpretation for the Drivetek Connect widget. No QML, no I/O:
// Panel.qml feeds it the stdout of `bin/dtc-ctl status`.
//
// parse(text) -> view
//   state  "read_error"    the helper's output is not the JSON it promises
//          "no_client"     neither /run/drivetek-connect nor /run/pangolin-client
//                          has a daemon or a tunnel
//          "daemon_down"   a tunnel socket answers but the daemon does not, or
//                          the reverse with an error reading the tunnel
//          "disconnected"  daemon up, no tunnel
//          "connecting"    tunnel up, not yet registered and connected
//          "error"         the tunnel reports an error (OLM's error.code/message)
//          "degraded"      connected, but none of its sites is reachable
//          "connected"     connected, and every site with a status is reachable
//                          or there are no sites
//   Sites are OLM's peers: rtt arrives in nanoseconds and 0 means "not
//   measured" (relayed peers report 0), so rttMs is null then. `path` is how
//   the site is reached: "local" (LAN endpoint), "relay", or "direct".
//   Strings from the server (site and org names, error text) are returned as
//   is; Panel.qml renders them as plain text.

var CLIENT_NAMES = {
  "drivetek-connect": "Drivetek Connect",
  "pangolin-client": "Pangolin"
}

function str(v) { return typeof v === "string" ? v : "" }
function num(v) { return typeof v === "number" && isFinite(v) ? v : 0 }

function maskToPrefix(mask) {
  var parts = str(mask).split(".")
  if (parts.length !== 4) return -1
  var bits = 0
  var seenZero = false
  for (var i = 0; i < 4; i++) {
    var n = Number(parts[i])
    if (!/^\d{1,3}$/.test(parts[i]) || n > 255) return -1
    for (var b = 7; b >= 0; b--) {
      if (n & (1 << b)) {
        if (seenZero) return -1
        bits++
      } else {
        seenZero = true
      }
    }
  }
  return bits
}

function cidr(addr, mask) {
  var a = str(addr)
  if (a === "") return ""
  var p = maskToPrefix(mask)
  return p < 0 ? a : a + "/" + p
}

function site(key, peer) {
  var rtt = num(peer.rtt)
  var path = peer.isLocal === true ? "local" : (peer.isRelay === true ? "relay" : "direct")
  var id = num(peer.siteId)
  return {
    id: id !== 0 ? id : Number(key) || 0,
    name: str(peer.name) !== "" ? str(peer.name) : "site " + key,
    connected: peer.connected === true,
    rttMs: rtt > 0 ? Math.round(rtt / 1e5) / 10 : null,
    path: path,
    endpoint: str(peer.endpoint),
    lastSeen: str(peer.lastSeen)
  }
}

function sortSites(a, b) {
  if (a.connected !== b.connected) return a.connected ? -1 : 1
  var an = a.name.toLowerCase()
  var bn = b.name.toLowerCase()
  return an < bn ? -1 : (an > bn ? 1 : a.id - b.id)
}

function empty(state) {
  return {
    state: state, client: "", clientName: "", daemon: false, canControl: false,
    version: "", org: "", address: "", addresses: [], dns: [], mtu: 0, routes: [],
    sites: [], sitesUp: 0, sitesTotal: 0, error: "", errorCode: ""
  }
}

function parse(text) {
  var data
  try {
    data = JSON.parse(String(text === undefined || text === null ? "" : text))
  } catch (e) {
    return empty("read_error")
  }
  if (!data || typeof data !== "object" || Array.isArray(data)) return empty("read_error")

  var client = str(data.client)
  var tunnel = data.tunnel && typeof data.tunnel === "object" && !Array.isArray(data.tunnel) ? data.tunnel : null
  var v = empty("disconnected")
  v.client = client
  v.clientName = CLIENT_NAMES[client] || client
  v.daemon = data.daemon === true
  v.canControl = client === "drivetek-connect"

  if (client === "") { v.state = "no_client"; return v }
  if (!tunnel) {
    v.error = str(data.error)
    v.state = v.daemon && v.error === "" ? "disconnected" : "daemon_down"
    return v
  }

  v.version = str(tunnel.version)
  v.org = str(tunnel.orgId)

  var ns = tunnel.networkSettings && typeof tunnel.networkSettings === "object" ? tunnel.networkSettings : {}
  var addrs = Array.isArray(ns.ipv4_addresses) ? ns.ipv4_addresses : []
  var masks = Array.isArray(ns.ipv4_subnet_masks) ? ns.ipv4_subnet_masks : []
  for (var i = 0; i < addrs.length; i++) {
    var c = cidr(addrs[i], masks[i])
    if (c !== "") v.addresses.push(c)
  }
  v.address = addrs.length > 0 ? str(addrs[0]) : ""
  if (Array.isArray(ns.dns_servers)) {
    for (var d = 0; d < ns.dns_servers.length; d++) if (str(ns.dns_servers[d]) !== "") v.dns.push(ns.dns_servers[d])
  }
  v.mtu = num(ns.mtu)
  var routes = Array.isArray(ns.ipv4_included_routes) ? ns.ipv4_included_routes : []
  for (var r = 0; r < routes.length; r++) {
    var route = routes[r]
    if (!route || typeof route !== "object") continue
    // The tunnel's own subnet is listed with itself as gateway; not a route
    // to anything remote.
    if (str(route.gateway_address) !== "" && v.address !== "" && route.gateway_address === v.address) continue
    var rc = cidr(route.destination_address, route.subnet_mask)
    if (rc !== "") v.routes.push(rc)
  }

  var peers = tunnel.peers && typeof tunnel.peers === "object" ? tunnel.peers : {}
  for (var key in peers) {
    if (!Object.prototype.hasOwnProperty.call(peers, key)) continue
    var peer = peers[key]
    if (!peer || typeof peer !== "object") continue
    var s = site(key, peer)
    v.sites.push(s)
    if (s.connected) v.sitesUp++
  }
  v.sites.sort(sortSites)
  v.sitesTotal = v.sites.length

  var err = tunnel.error && typeof tunnel.error === "object" ? tunnel.error : null
  if (err && (str(err.code) !== "" || str(err.message) !== "")) {
    v.errorCode = str(err.code)
    v.error = str(err.message) !== "" ? str(err.message) : "Error code " + str(err.code)
    v.state = "error"
  } else if (tunnel.terminated === true) {
    v.state = "disconnected"
  } else if (tunnel.connected !== true || tunnel.registered !== true || tunnel.restarting === true) {
    v.state = "connecting"
  } else if (v.sitesTotal > 0 && v.sitesUp === 0) {
    v.state = "degraded"
  } else {
    v.state = "connected"
  }
  if (!v.daemon && v.state !== "error") v.state = "daemon_down"
  return v
}

// "12 ms", "0.8 ms", "" for unmeasured.
function formatRtt(ms) {
  if (ms === null || ms === undefined) return ""
  return (ms >= 10 ? Math.round(ms) : ms) + " ms"
}

// Whole units only: "just now", "5 min ago", "3 h ago", "2 d ago".
function ago(iso, nowMs) {
  var t = Date.parse(str(iso))
  if (!isFinite(t) || t <= 0) return ""
  var s = Math.max(0, Math.floor((nowMs - t) / 1000))
  if (s < 60) return "just now"
  if (s < 3600) return Math.floor(s / 60) + " min ago"
  if (s < 86400) return Math.floor(s / 3600) + " h ago"
  return Math.floor(s / 86400) + " d ago"
}

if (typeof module !== "undefined") {
  module.exports = { parse: parse, maskToPrefix: maskToPrefix, formatRtt: formatRtt, ago: ago }
}
