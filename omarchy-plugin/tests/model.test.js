// node tests/model.test.js — no framework, exits non-zero on the first failure.
//
// Model.parse(text) reads `bin/dtc-ctl status` output. The tunnel fixture is
// the shape OLM 0.4.2 serves on /run/drivetek-connect-client/olm.sock (fields as
// measured on 11 Dec 2026; names and addresses replaced with examples).
const assert = require("node:assert/strict")
const model = require("../Model.js")

// Object.assign, not object spread: Qt's V4 engine (tests/qjs-run.qml) has no spread.
const peer = (siteId, name, extra = {}) => Object.assign({
  siteId, name, connected: true, rtt: 0, lastSeen: "2026-12-11T13:49:11.181190842+03:00",
  endpoint: "p.example.com", isRelay: true, isLocal: false, holepunchConnected: false,
}, extra)
const tunnel = (extra = {}) => Object.assign({
  connected: true, registered: true, terminated: false, version: "0.4.2", agent: "Drivetek Connect Linux", orgId: "example",
  peers: {
    "1": peer(1, "nas"),
    "3": peer(3, "build", { rtt: 2333292 }),
    "4": peer(4, "hypervisor", { rtt: 45678901 }),
  },
  networkSettings: {
    mtu: 1280, dns_servers: ["10.99.32.1"], ipv4_addresses: ["10.99.16.10"], ipv4_subnet_masks: ["255.255.240.0"],
    ipv4_included_routes: [
      { destination_address: "10.99.32.0", subnet_mask: "255.255.240.0" },
      { destination_address: "10.99.16.0", subnet_mask: "255.255.240.0", gateway_address: "10.99.16.10" },
      { destination_address: "192.168.50.0", subnet_mask: "255.255.255.0" },
      { destination_address: "10.0.0.5", subnet_mask: "255.255.255.255" },
    ],
    remote_subnets: null,
  },
  error: null, exitNode: null,
}, extra)
const out = (o) => JSON.stringify(Object.assign({ client: "drivetek-connect", daemon: true, tunnel: null, error: "" }, o))
const parse = (o) => model.parse(out(o))

// --- connected, the live shape ----------------------------------------------
{
  const v = parse({ tunnel: tunnel() })
  assert.equal(v.state, "connected")
  assert.equal(v.clientName, "Drivetek Connect")
  assert.equal(v.canControl, true, "a pre-1.5 client takes the same actions")
  assert.equal(v.org, "example")
  assert.equal(v.address, "10.99.16.10")
  assert.deepEqual(v.addresses, ["10.99.16.10/20"])
  assert.deepEqual(v.dns, ["10.99.32.1"])
  assert.equal(v.mtu, 1280)
  // The tunnel's own subnet (gateway = our address) is not a remote route.
  assert.deepEqual(v.routes, ["10.99.32.0/20", "192.168.50.0/24", "10.0.0.5/32"])
  assert.equal(v.sitesUp, 3)
  assert.equal(v.sitesTotal, 3)
  assert.deepEqual(v.sites.map((s) => s.name), ["build", "hypervisor", "nas"], "sorted by name")
  const build = v.sites[0]
  assert.equal(build.rttMs, 2.3, "nanoseconds to ms, one decimal")
  assert.equal(build.path, "relay")
  assert.equal(v.sites[1].rttMs, 45.7)
  assert.equal(v.sites[2].rttMs, null, "rtt 0 means not measured")
}

// --- Drivetek Connect can be driven from the bar -----------------------------
assert.equal(parse({ client: "drivetek-connect-client", tunnel: tunnel() }).canControl, true)
assert.equal(parse({ client: "drivetek-connect-client", tunnel: tunnel() }).clientName, "Drivetek Connect")

// --- site paths and ordering --------------------------------------------------
{
  const v = parse({ tunnel: tunnel({ peers: {
    "7": peer(7, "b-down", { connected: false }),
    "8": peer(8, "a-local", { isLocal: true, isRelay: false }),
    "9": peer(9, "c-direct", { isRelay: false }),
    "10": peer(0, "", {}),
  } }) })
  assert.deepEqual(v.sites.map((s) => s.name), ["a-local", "c-direct", "site 10", "b-down"], "up first, then name")
  assert.deepEqual(v.sites.map((s) => s.path), ["local", "direct", "relay", "relay"])
  assert.equal(v.sites[2].id, 10, "siteId 0 falls back to the key")
  assert.equal(v.state, "connected", "some sites up is still connected")
}

// --- degraded: connected, nothing reachable ----------------------------------
assert.equal(parse({ tunnel: tunnel({ peers: { "1": peer(1, "x", { connected: false }) } }) }).state, "degraded")
assert.equal(parse({ tunnel: tunnel({ peers: {} }) }).state, "connected", "no sites is not degraded")

// --- connecting / restarting / terminated ------------------------------------
assert.equal(parse({ tunnel: tunnel({ registered: false }) }).state, "connecting")
assert.equal(parse({ tunnel: tunnel({ connected: false }) }).state, "connecting")
assert.equal(parse({ tunnel: tunnel({ restarting: true }) }).state, "connecting")
assert.equal(parse({ tunnel: tunnel({ terminated: true }) }).state, "disconnected")

// --- tunnel error wins and carries its text ----------------------------------
{
  const v = parse({ tunnel: tunnel({ error: { code: "SESSION_EXPIRED", message: "Session expired" } }) })
  assert.equal(v.state, "error")
  assert.equal(v.error, "Session expired")
  assert.equal(v.errorCode, "SESSION_EXPIRED")
  assert.equal(parse({ tunnel: tunnel({ error: { code: "X", message: "" } }) }).error, "Error code X")
  assert.equal(parse({ tunnel: tunnel({ error: { code: "", message: "" } }) }).state, "connected", "an empty error object is no error")
}

// --- no tunnel ----------------------------------------------------------------
assert.equal(parse({}).state, "disconnected")
assert.equal(parse({ daemon: false }).state, "daemon_down")
{
  const v = parse({ error: "status returned 500" })
  assert.equal(v.state, "daemon_down")
  assert.equal(v.error, "status returned 500")
}
assert.equal(parse({ daemon: false, tunnel: tunnel() }).state, "daemon_down", "tunnel up but daemon gone")
assert.equal(parse({ daemon: false, tunnel: tunnel() }).sitesTotal, 3, "and its sites still show")
assert.equal(parse({ client: "" }).state, "no_client")

// --- garbage in ---------------------------------------------------------------
for (const bad of ["", "not json", "[]", "null", "42"]) assert.equal(model.parse(bad).state, "read_error", JSON.stringify(bad))
assert.equal(model.parse(undefined).state, "read_error")
assert.equal(parse({ tunnel: [] }).state, "disconnected", "a non-object tunnel is no tunnel")
{
  const v = parse({ tunnel: { connected: true, registered: true, peers: { "1": null, "2": "x" }, networkSettings: { ipv4_included_routes: [null, 5] } } })
  assert.equal(v.state, "connected")
  assert.equal(v.sitesTotal, 0)
  assert.deepEqual(v.routes, [])
}

// --- helpers ------------------------------------------------------------------
assert.equal(model.maskToPrefix("255.255.240.0"), 20)
assert.equal(model.maskToPrefix("255.255.255.255"), 32)
assert.equal(model.maskToPrefix("0.0.0.0"), 0)
assert.equal(model.maskToPrefix("255.0.255.0"), -1, "non-contiguous")
assert.equal(model.maskToPrefix("255.255.256.0"), -1)
assert.equal(model.maskToPrefix("1.2.3"), -1)
assert.equal(model.formatRtt(null), "")
assert.equal(model.formatRtt(2.3), "2.3 ms")
assert.equal(model.formatRtt(45.7), "46 ms")
const now = Date.parse("2026-12-11T13:50:00+03:00")
assert.equal(model.ago("2026-12-11T13:49:11+03:00", now), "just now")
assert.equal(model.ago("2026-12-11T13:40:00+03:00", now), "10 min ago")
assert.equal(model.ago("2026-12-11T06:32:14+03:00", now), "7 h ago")
assert.equal(model.ago("2026-12-08T13:50:00+03:00", now), "3 d ago")
assert.equal(model.ago("", now), "")
assert.equal(model.ago("0001-01-01T00:00:00Z", now), "", "Go's zero time")

// --- exit nodes (Drivetek Connect's exit-nodes.json, via dtc-ctl) ------------
{
  const x = { org: "t1nk33r", running: true, changeable: true, locked: false, active: 11,
    nodes: [{ id: 11, name: "mullvad-exit" }, { id: 0, name: "bad" }, { id: 2.5, name: "bad" }, null, { id: 12 }] }
  const v = model.parse(out({ client: "drivetek-connect-client", tunnel: tunnel(), exitNodes: x }))
  assert.equal(v.exit.known, true)
  assert.equal(v.exit.active, 11)
  assert.equal(v.exit.changeable, true)
  assert.deepEqual(v.exit.nodes, [{ id: 11, name: "mullvad-exit" }, { id: 12, name: "exit node 12" }])
  const stale = model.parse(out({ client: "drivetek-connect-client", exitNodes: Object.assign({}, x, { active: 99 }) }))
  assert.equal(stale.exit.active, 0, "an active ID that isn't listed reads as none")
  assert.equal(model.parse(out({ client: "drivetek-connect-client" })).exit.known, false, "older build: no file")
  assert.equal(model.parse(out({ client: "drivetek-connect", exitNodes: x })).exit.known, true, "a pre-1.5 client selects too")
  assert.equal(model.parse(out({ client: "unknown", exitNodes: x })).exit.known, false, "unknown client can't select")
  assert.equal(model.parse(out({ client: "drivetek-connect-client", exitNodes: [1] })).exit.known, false)
  assert.equal(model.parse("garbage").exit.known, false)
}

// --- Drop (pgdrop status, via dtc-drop) ---------------------------------------
{
  const d = model.parseDrop(JSON.stringify({
    device: "laptop", url: "https://drop.example", dir: "/home/u/Downloads", error: "",
    inboxes: [{ name: "io", waiting: 2, me: false }, { name: "laptop", waiting: 1, me: true },
              { name: "../x", waiting: 1 }, { name: ".setup", waiting: 0 }, { name: "s24", waiting: -3 }],
    received: [{ name: "a.jpg", path: "/home/u/Downloads/a.jpg", time: 1797089753 },
               { name: "b", path: "relative/b", time: 1 }, { name: "", path: "/x" },
               { name: "c", path: "/c" }, { name: "d", path: "/d" }, { name: "e", path: "/e" },
               { name: "f", path: "/f" }, { name: "g", path: "/g" }],
  }))
  assert.equal(d.installed, true)
  assert.equal(d.device, "laptop")
  assert.deepEqual(d.inboxes.map((b) => b.name), ["io", "laptop", "s24"])
  assert.equal(d.inboxes[2].waiting, 0)
  assert.equal(d.waitingHere, 1)
  assert.deepEqual(d.received.map((r) => r.name), ["a.jpg", "c", "d", "e", "f"], "absolute paths, at most 5")
  assert.equal(model.parseDrop('{"installed": false}').installed, false)
  const bad = model.parseDrop("nope")
  assert.equal(bad.installed, false)
  assert.notEqual(bad.error, "")
  assert.equal(model.parseDrop(JSON.stringify({ device: "io", error: "unreachable" })).error, "unreachable")
  assert.equal(model.agoMs(Date.parse("2026-12-11T13:45:00+03:00"), Date.parse("2026-12-11T13:50:00+03:00")), "5 min ago")
}

console.log("model.test.js: ok")
