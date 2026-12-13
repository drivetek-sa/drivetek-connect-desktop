// Pure interpretation for the Drivetek Connect widget. No QML, no I/O:
// Panel.qml feeds it the stdout of `bin/dtc-ctl status`.
//
// parse(text) -> view
//   state  "read_error"    the helper's output is not the JSON it promises
//          "no_client"     neither /run/drivetek-connect-client nor (before
//                          1.5) /run/drivetek-connect has a daemon or a tunnel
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
//   exit: the exit-node state Drivetek Connect's UI writes for this widget
//   (dtc-ctl's "exitNodes"): known is false without it (a build older than
//   0.19.0.4); nodes are the org's usable exit nodes, active the one in
//   use or 0 for none, changeable false while the tray's own menu is disabled.
//
// parseDrop(text) -> the Drop section, from `bin/dtc-drop status` (pgdrop):
//   installed, device (this machine's inbox), inboxes [{name, waiting, me}],
//   waitingHere, received (newest first, at most 5) [{name, path, time (s)}],
//   dir (where arrivals go), error.

var CLIENT_NAMES = {
  "drivetek-connect-client": "Drivetek Connect",
  "drivetek-connect": "Drivetek Connect"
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

function exitView(x) {
  var out = { known: false, running: false, changeable: false, locked: false, active: 0, nodes: [] }
  if (!x || typeof x !== "object" || Array.isArray(x)) return out
  out.known = true
  out.running = x.running === true
  out.changeable = x.changeable === true
  out.locked = x.locked === true
  var nodes = Array.isArray(x.nodes) ? x.nodes : []
  for (var i = 0; i < nodes.length; i++) {
    var n = nodes[i]
    if (!n || typeof n !== "object") continue
    var id = num(n.id)
    if (id <= 0 || id !== Math.floor(id)) continue
    out.nodes.push({ id: id, name: str(n.name) !== "" ? str(n.name) : "exit node " + id })
  }
  var active = num(x.active)
  for (var j = 0; j < out.nodes.length; j++) if (out.nodes[j].id === active) out.active = active
  return out
}

function empty(state) {
  return {
    state: state, client: "", clientName: "", daemon: false, canControl: false,
    version: "", org: "", address: "", addresses: [], dns: [], mtu: 0, routes: [],
    sites: [], sitesUp: 0, sitesTotal: 0, error: "", errorCode: "", exit: exitView(null)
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
  v.canControl = Object.prototype.hasOwnProperty.call(CLIENT_NAMES, client)
  if (v.canControl) v.exit = exitView(data.exitNodes)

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

var INBOX_NAME = /^[A-Za-z0-9_-][A-Za-z0-9._-]*$/
var DROP_RECEIVED_SHOWN = 5

function parseDrop(text) {
  var out = { installed: false, device: "", inboxes: [], waitingHere: 0, received: [], dir: "", error: "" }
  var data
  try {
    data = JSON.parse(String(text === undefined || text === null ? "" : text))
  } catch (e) {
    out.error = "pgdrop status could not be read"
    return out
  }
  if (!data || typeof data !== "object" || Array.isArray(data)) {
    out.error = "pgdrop status could not be read"
    return out
  }
  if (data.installed === false) return out
  out.installed = true
  out.device = str(data.device)
  out.dir = str(data.dir)
  out.error = str(data.error)
  var inboxes = Array.isArray(data.inboxes) ? data.inboxes : []
  for (var i = 0; i < inboxes.length; i++) {
    var b = inboxes[i]
    if (!b || typeof b !== "object" || !INBOX_NAME.test(str(b.name))) continue
    var w = Math.max(0, Math.floor(num(b.waiting)))
    var me = b.me === true || str(b.name) === out.device
    out.inboxes.push({ name: str(b.name), waiting: w, me: me })
    if (me) out.waitingHere = w
  }
  var received = Array.isArray(data.received) ? data.received : []
  for (var r = 0; r < received.length && out.received.length < DROP_RECEIVED_SHOWN; r++) {
    var e = received[r]
    if (!e || typeof e !== "object" || str(e.name) === "" || str(e.path).charAt(0) !== "/") continue
    out.received.push({ name: str(e.name), path: str(e.path), time: num(e.time) })
  }
  return out
}

// Whole units only: "just now", "5 min ago", "3 h ago", "2 d ago".
function ago(iso, nowMs) {
  return agoMs(Date.parse(str(iso)), nowMs)
}

function agoMs(t, nowMs) {
  if (!isFinite(t) || t <= 0) return ""
  var s = Math.max(0, Math.floor((nowMs - t) / 1000))
  if (s < 60) return "just now"
  if (s < 3600) return Math.floor(s / 60) + " min ago"
  if (s < 86400) return Math.floor(s / 3600) + " h ago"
  return Math.floor(s / 86400) + " d ago"
}

if (typeof module !== "undefined") {
  module.exports = { parse: parse, parseDrop: parseDrop, maskToPrefix: maskToPrefix, formatRtt: formatRtt, ago: ago, agoMs: agoMs }
}
