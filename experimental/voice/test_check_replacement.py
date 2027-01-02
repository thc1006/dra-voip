# Copyright The DRA VoIP Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

import contextlib
import copy
import http.client
import http.server
import json
import socket
import struct
import tempfile
import threading
import unittest
from pathlib import Path

from check_replacement import call, check_events, check_http, judge, observer, recheck
from demo import loop
from loopback import LOUD, RTP, rtp
from test_check_eviction import FAKE

NOBODY = dict(Actor="", Activation="", Worker="")
TRUSTED = dict(Actor="trusted", Activation="static", Worker="local")
ANSWERED = "queue intent-start start"
EVICTED = "worker-unavailable revoke-for-fallback intent-fallback fallback"


def log(first):
    """Return the events of a call whose first turn went as first says."""
    rows = [("open", 1, 0, "", NOBODY), ("issue", 1, 1, "r1", NOBODY)]
    rows += [(kind, 1, 2, "r2", TRUSTED) for kind in f"assigned {first} interrupt".split()]
    rows += [("issue", 2, 3, "r3", NOBODY)]
    rows += [(kind, 2, 4, "r4", TRUSTED) for kind in "assigned queue intent-start start hangup".split()]
    return [dict(ElapsedNS=i, Kind=kind, Action=dict(Tenant="lab", Session="s", Turn=turn, Slot="reply"),
                 Grant=grant, Request=request, Owner=dict(owner))
            for i, (kind, turn, grant, request, owner) in enumerate(rows)]


class TestCheckReplacement(unittest.TestCase):
    def test_check_events(self):
        for first, evicted in ((ANSWERED, False), (EVICTED, True)):
            check_events(log(first), evicted)
            with self.assertRaises(RuntimeError, msg=f"{first} with evicted {not evicted}"):
                check_events(log(first), not evicted)

    def test_bad_events(self):
        for name, change in (
                ("no hangup", lambda e: e.pop()),
                ("repeated event", lambda e: e.insert(5, e[5])),
                ("other session", lambda e: e[-2]["Action"].update(Session="t")),
                ("late turn", lambda e: e[-2]["Action"].update(Turn=1)),
                ("old grant", lambda e: e[-2].update(Grant=2)),
                ("other owner", lambda e: e[-2]["Owner"].update(Worker="other")),
                ("request of the first turn", lambda e: [x.update(Request="r2") for x in e[-5:]]),
                ("other slot", lambda e: [x["Action"].update(Slot="x") for x in e]),
                ("request of another grant", lambda e: e[-2].update(Request="r3")),
                ("no request", lambda e: [x.update(Request="") for x in e[-5:]]),
                ("time goes back", lambda e: e[-1].update(ElapsedNS=0))):
            with self.subTest(name), self.assertRaises(RuntimeError):
                events = log(ANSWERED)
                change(events)
                check_events(events, False)

    def test_failed_call(self):
        with tempfile.TemporaryDirectory() as root:
            root = Path(root)
            for name, program in (("voice-worker", FAKE % ""), ("voice-gateway", "#!/bin/sh\nexit 1\n")):
                (root/name).write_text(program)
                (root/name).chmod(0o700)
            with self.assertRaisesRegex(RuntimeError, "no response"):
                call(root, root, False, True)
            self.assertEqual([json.loads((root/f"{name}.json").read_text()) for name in ("workers", "packets", "http")],
                             [["a"], [], []])

    def test_check_http(self):
        turns = [dict(session="s", epoch=2 * n, turn=n, request=f"r{2 * n}", text="hello") for n in (1, 2)]
        answered = [dict(instance=i, turn=t, status=200, reply=t) for i, t in zip("ab", turns)]
        refused = [dict(answered[0], status=503, reply="eviction pending\n"), answered[1]]
        check_http(log(ANSWERED), ["a", "b"], answered, False)
        check_http(log(EVICTED), ["a", "b"], refused, True)
        for name, first, rows, evicted, change in (
                ("turn lost", ANSWERED, answered, False, lambda r: r.pop()),
                ("turn sent twice", ANSWERED, answered, False, lambda r: r.append(r[1])),
                ("observer error", ANSWERED, answered, False, lambda r: r.append(dict(error="x"))),
                ("first worker again", ANSWERED, answered, False, lambda r: r[1].update(instance="a")),
                ("turn of an old grant", ANSWERED, answered, False, lambda r: r[1]["turn"].update(epoch=2)),
                ("other request", ANSWERED, answered, False, lambda r: r[1]["turn"].update(request="r2")),
                ("other reply", ANSWERED, answered, False, lambda r: r[1].update(reply="x")),
                ("no refusal", EVICTED, refused, True, lambda r: r[0].update(answered[0])),
                ("other refusal", EVICTED, refused, True, lambda r: r[0].update(reply="busy\n")),
                ("second refused too", EVICTED, refused, True, lambda r: r[1].update(r[0], instance="b"))):
            with self.subTest(name), self.assertRaises(RuntimeError):
                rows = copy.deepcopy(rows)
                change(rows)
                check_http(log(first), ["a", "b"], rows, evicted)

    def test_recheck(self):
        packets = rtp([LOUD] * 60)
        packets[30] = RTP.pack(128, 128, 30, 4800, 12345) + LOUD
        with tempfile.TemporaryDirectory() as root:
            root = Path(root)
            receiver = root/"voice-receiver"
            receiver.write_text("#!/bin/sh\necho '{}'\n")
            receiver.chmod(0o700)
            for name, value in (("events", log(ANSWERED)), ("workers", ["a", "b"]),
                                ("packets", [(0, p.hex()) for p in packets])):
                (root/f"{name}.json").write_text(json.dumps(value))
            judge(root, root, root, False, False)
            self.assertEqual(recheck(root, root, False, False), ["s", "a", "b"])
            with self.assertRaisesRegex(RuntimeError, "http.json"):
                recheck(root, root, False, True)
            for name in ("plan.json", "call.wav", "report.json"):
                was = (root/name).read_bytes()
                (root/name).write_bytes(was[:-1] + b"!")
                with self.subTest(name), self.assertRaisesRegex(RuntimeError, "as made again"):
                    recheck(root, root, False, False)
                (root/name).write_bytes(was)
            (root/"http.json").write_text("[]")
            with self.assertRaisesRegex(RuntimeError, "http.json"):
                recheck(root, root, False, False)
            with self.assertRaisesRegex(RuntimeError, "unexpected turns"):
                recheck(root, root, False, True)


class TestObserver(unittest.TestCase):
    row = dict(instance="a", turn=dict(turn=1), status=503, reply="busy")

    def setUp(self):
        test = self
        self.ports, self.closes = [], False
        self.got, self.go = threading.Event(), threading.Event()
        self.go.set()

        class Worker(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def do_GET(self):
                self.answer(200, b'{"instance": "a"}')

            def do_POST(self):
                self.rfile.read(int(self.headers["Content-Length"]))
                test.got.set()
                test.go.wait(10)
                self.answer(503, b"busy")

            def answer(self, status, body):
                test.ports.append(self.client_address[1])
                self.send_response(status)
                self.send_header("Content-Length", str(len(body)))
                if test.closes:
                    self.send_header("Connection", "close")
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *_):
                pass

        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Worker)
        server.handle_error = lambda *_: None  # the observer may be gone
        self.addCleanup(server.server_close)
        threading.Thread(target=server.serve_forever, args=(.02,)).start()
        self.addCleanup(server.shutdown)
        self.addCleanup(self.go.set)
        self.worker = loop(server.server_port)

    def post(self, addr):
        conn = http.client.HTTPConnection(addr, timeout=5)
        self.addCleanup(conn.close)
        conn.request("POST", "/turn", json.dumps(dict(turn=1)))
        return conn

    def test_turn(self):
        turns = []
        with observer(self.worker, turns) as addr:
            res = self.post(addr).getresponse()
            self.assertEqual((res.status, res.read()), (503, b"busy"))
        self.assertEqual(turns, [self.row])
        self.assertEqual(self.ports, self.ports[:1] * 2, "the turn took another connection than the instance ID")

    def test_reconnect(self):
        self.closes, turns = True, []
        with observer(self.worker, turns) as addr, self.assertRaises(http.client.RemoteDisconnected):
            self.post(addr).getresponse()
        self.assertEqual(len(self.ports), 1, "the turn was sent over another connection")
        self.assertIn("NotConnected", turns[0]["error"])

    def test_gateway_gone(self):
        self.go.clear()
        turns = []
        with observer(self.worker, turns) as addr:
            conn = self.post(addr)
            self.assertTrue(self.got.wait(5))
            # Reset the connection, so that the observer cannot send the answer.
            conn.sock.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack("ii", 1, 0))
            conn.close()
            self.go.set()
        self.assertEqual(turns[0], self.row)
        self.assertEqual([list(t) for t in turns[1:]], [["error"]])

    def test_slow_worker(self):
        self.go.clear()
        turns = []
        with observer(self.worker, turns) as addr, self.assertRaises(http.client.RemoteDisconnected):
            self.post(addr).getresponse()
        self.assertEqual([list(t) for t in turns], [["error"]])


if __name__ == "__main__":
    unittest.main()
