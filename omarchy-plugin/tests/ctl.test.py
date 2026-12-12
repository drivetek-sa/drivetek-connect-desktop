"""python3 -I tests/ctl.test.py — bin/dtc-ctl against fake daemons.

Each case builds a throwaway run directory (DTC_RUN_DIR) holding Unix sockets
served by threads in this process: an OLM that answers GET /status, and a
manager that speaks the daemon's 'A' + uint32 UI-action request. Nothing
touches /run or a real client.
"""

import json
import os
import shutil
import socket
import struct
import subprocess
import sys
import tempfile
import threading

HERE = os.path.dirname(os.path.abspath(__file__))
CTL = os.path.join(HERE, "..", "bin", "dtc-ctl")

STATUS = {"connected": True, "registered": True, "version": "0.4.2", "orgId": "example",
          "peers": {"1": {"siteId": 1, "name": "hypervisor", "connected": True}}}


class Server:
    def __init__(self, path, handler):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.bind(path)
        self.sock.listen(8)
        self.handler = handler
        self.requests = []
        threading.Thread(target=self.loop, daemon=True).start()

    def loop(self):
        while True:
            try:
                conn, _ = self.sock.accept()
            except OSError:
                return
            with conn:
                try:
                    self.handler(self, conn)
                except OSError:
                    pass

    def close(self):
        self.sock.close()


def olm(status_line="200 OK", body=None):
    payload = json.dumps(STATUS if body is None else body).encode() if not isinstance(body, bytes) else body

    def handle(server, conn):
        data = b""
        while b"\r\n\r\n" not in data:
            chunk = conn.recv(4096)
            if not chunk:
                return
            data += chunk
        server.requests.append(data.split(b"\r\n", 1)[0])
        conn.sendall(b"HTTP/1.0 " + status_line.encode() + b"\r\nContent-Type: application/json\r\n\r\n" + payload)
    return handle


def manager(reply):
    def handle(server, conn):
        head = conn.recv(1)
        if head == b"":
            return  # a liveness probe: connect and close
        rest = b""
        while len(rest) < 4:
            chunk = conn.recv(4 - len(rest))
            if not chunk:
                break
            rest += chunk
        server.requests.append((head, struct.unpack("<I", rest)[0] if len(rest) == 4 else None))
        if reply is not None:
            conn.sendall(reply)
    return handle


class Tree:
    def __init__(self):
        self.root = tempfile.mkdtemp(prefix="dtc-test-")
        self.servers = []

    def serve(self, client, name, handler):
        os.makedirs(os.path.join(self.root, client), exist_ok=True)
        s = Server(os.path.join(self.root, client, name), handler)
        self.servers.append(s)
        return s

    def exit_state(self, client, raw):
        d = os.path.join(self.root, "xdg", client)
        os.makedirs(d, exist_ok=True)
        with open(os.path.join(d, "exit-nodes.json"), "wb") as f:
            f.write(raw)

    def stale(self, client, name):
        # A socket file nobody listens on, as a crashed tunnel leaves behind.
        os.makedirs(os.path.join(self.root, client), exist_ok=True)
        s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        s.bind(os.path.join(self.root, client, name))
        s.close()

    def run(self, *args):
        env = dict(os.environ, DTC_RUN_DIR=self.root, XDG_RUNTIME_DIR=os.path.join(self.root, "xdg"))
        p = subprocess.run([sys.executable, "-I", CTL, *args], env=env, capture_output=True, text=True, timeout=20)
        return p.returncode, p.stdout, p.stderr

    def status(self, *args):
        code, out, err = self.run("status", *args)
        assert code == 0, (code, err)
        return json.loads(out)

    def close(self):
        for s in self.servers:
            s.close()
        shutil.rmtree(self.root)


failures = 0


def case(name):
    def wrap(fn):
        global failures
        t = Tree()
        try:
            fn(t)
            print("ok   " + name)
        except AssertionError as e:
            failures += 1
            print("FAIL %s: %r" % (name, e.args))
        finally:
            t.close()
        return fn
    return wrap


@case("nothing installed")
def _(t):
    assert t.status() == {"client": "", "daemon": False, "tunnel": None, "error": "", "exitNodes": None}


@case("stock client connected")
def _(t):
    t.serve("pangolin-client", "manager.sock", manager(b"\x00"))
    o = t.serve("pangolin-client", "olm.sock", olm())
    s = t.status()
    assert s["client"] == "pangolin-client" and s["daemon"] is True, s
    assert s["tunnel"] == STATUS, s
    assert o.requests == [b"GET /status HTTP/1.0"], o.requests


@case("daemon up, tunnel stopped")
def _(t):
    t.serve("pangolin-client", "manager.sock", manager(b"\x00"))
    assert t.status() == {"client": "pangolin-client", "daemon": True, "tunnel": None, "error": "", "exitNodes": None}


@case("stale olm.sock is a stopped tunnel")
def _(t):
    t.serve("drivetek-connect", "manager.sock", manager(b"\x00"))
    t.stale("drivetek-connect", "olm.sock")
    assert t.status() == {"client": "drivetek-connect", "daemon": True, "tunnel": None, "error": "", "exitNodes": None}


@case("live tunnel beats an idle Drivetek daemon")
def _(t):
    t.serve("drivetek-connect", "manager.sock", manager(b"\x00"))
    t.serve("pangolin-client", "manager.sock", manager(b"\x00"))
    t.serve("pangolin-client", "olm.sock", olm())
    assert t.status()["client"] == "pangolin-client"


@case("Drivetek first when both are idle")
def _(t):
    t.serve("drivetek-connect", "manager.sock", manager(b"\x00"))
    t.serve("pangolin-client", "manager.sock", manager(b"\x00"))
    assert t.status()["client"] == "drivetek-connect"


@case("explicit client is honoured even when down")
def _(t):
    t.serve("pangolin-client", "manager.sock", manager(b"\x00"))
    t.serve("pangolin-client", "olm.sock", olm())
    assert t.status("drivetek-connect") == {"client": "drivetek-connect", "daemon": False, "tunnel": None, "error": "", "exitNodes": None}


@case("tunnel up, daemon gone")
def _(t):
    t.serve("drivetek-connect", "olm.sock", olm())
    s = t.status()
    assert s["client"] == "drivetek-connect" and s["daemon"] is False and s["tunnel"] == STATUS, s


@case("OLM error status")
def _(t):
    t.serve("pangolin-client", "manager.sock", manager(b"\x00"))
    t.serve("pangolin-client", "olm.sock", olm("500 Internal Server Error", b"boom"))
    s = t.status()
    assert s["tunnel"] is None and s["error"] == "status returned 500", s


@case("OLM non-JSON and non-object bodies")
def _(t):
    t.serve("pangolin-client", "manager.sock", manager(b"\x00"))
    t.serve("pangolin-client", "olm.sock", olm(body=b"<html>"))
    assert t.status()["error"] == "status is not JSON"


@case("OLM array body")
def _(t):
    t.serve("pangolin-client", "manager.sock", manager(b"\x00"))
    t.serve("pangolin-client", "olm.sock", olm(body=[1, 2]))
    assert t.status()["error"] == "status is not a JSON object"


@case("oversized OLM body is refused")
def _(t):
    t.serve("pangolin-client", "manager.sock", manager(b"\x00"))
    t.serve("pangolin-client", "olm.sock", olm(body=b"{" + b" " * (2 << 20) + b"}"))
    assert t.status()["error"] == "status response too large"


@case("action connect on Drivetek is delivered as 3")
def _(t):
    m = t.serve("drivetek-connect", "manager.sock", manager(b"\x00"))
    code, _, err = t.run("action", "connect", "drivetek-connect")
    assert code == 0, (code, err)
    assert m.requests == [(b"A", 3)], m.requests


@case("action disconnect is 4, show is 2")
def _(t):
    m = t.serve("drivetek-connect", "manager.sock", manager(b"\x00"))
    assert t.run("action", "disconnect", "drivetek-connect")[0] == 0
    assert t.run("action", "show", "drivetek-connect")[0] == 0
    assert m.requests == [(b"A", 4), (b"A", 2)], m.requests


@case("no UI running for this user")
def _(t):
    t.serve("drivetek-connect", "manager.sock", manager(b"\x01"))
    code, _, err = t.run("action", "connect", "drivetek-connect")
    assert code == 3 and "not running" in err, (code, err)


@case("daemon closes without replying")
def _(t):
    t.serve("drivetek-connect", "manager.sock", manager(None))
    assert t.run("action", "show", "drivetek-connect")[0] == 4


@case("no daemon")
def _(t):
    code, _, err = t.run("action", "show", "drivetek-connect")
    assert code == 4 and "unreachable" in err, (code, err)


@case("stock client refuses connect without touching the socket")
def _(t):
    m = t.serve("pangolin-client", "manager.sock", manager(b"\x00"))
    assert t.run("action", "connect", "pangolin-client")[0] == 5
    assert t.run("action", "disconnect", "pangolin-client")[0] == 5
    assert m.requests == [], m.requests
    assert t.run("action", "show", "pangolin-client")[0] == 0
    assert m.requests == [(b"A", 2)], m.requests


EXIT_STATE = {"org": "t1nk33r", "running": True, "changeable": True, "locked": False, "active": 11,
              "nodes": [{"id": 11, "name": "mullvad-exit"}]}


@case("exit-node state from the UI's runtime file")
def _(t):
    t.serve("drivetek-connect", "manager.sock", manager(b"\x00"))
    t.exit_state("drivetek-connect", json.dumps(EXIT_STATE).encode())
    assert t.status()["exitNodes"] == EXIT_STATE


@case("unreadable exit-node state is null")
def _(t):
    t.serve("drivetek-connect", "manager.sock", manager(b"\x00"))
    for raw in (b"{", b"[1]", b"\xff\xfe"):
        t.exit_state("drivetek-connect", raw)
        assert t.status()["exitNodes"] is None, raw


@case("exit-node actions: none 5, refresh 6, select 65536 + id")
def _(t):
    m = t.serve("drivetek-connect", "manager.sock", manager(b"\x00"))
    for a in ("exit-none", "exit-refresh", "exit:11"):
        code, _, err = t.run("action", a, "drivetek-connect")
        assert code == 0, (a, code, err)
    assert m.requests == [(b"A", 5), (b"A", 6), (b"A", 65536 + 11)], m.requests


@case("stock client refuses exit-node actions")
def _(t):
    m = t.serve("pangolin-client", "manager.sock", manager(b"\x00"))
    for a in ("exit-none", "exit-refresh", "exit:11"):
        assert t.run("action", a, "pangolin-client")[0] == 5, a
    assert m.requests == [], m.requests


@case("usage errors")
def _(t):
    for args in [(), ("status", "nope"), ("status", "auto", "x"), ("action", "connect"),
                 ("action", "reboot", "drivetek-connect"), ("action", "show", "../etc"), ("frob",),
                 ("action", "exit:", "drivetek-connect"), ("action", "exit:0", "drivetek-connect"),
                 ("action", "exit:-1", "drivetek-connect"), ("action", "exit:1x", "drivetek-connect"),
                 ("action", "exit:\u0661", "drivetek-connect"), ("action", "exit:99999999999", "drivetek-connect")]:
        code, _, err = t.run(*args)
        assert code == 2 and err.startswith("usage:"), (args, code, err)


print()
print("ctl.test.py: %s" % ("ok" if failures == 0 else "%d failed" % failures))
sys.exit(1 if failures else 0)
