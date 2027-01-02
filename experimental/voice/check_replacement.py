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

"""Replace the voice-worker between two turns of one call over loopback, once
after it answered the first turn and once after an eviction made it refuse."""
import argparse
import contextlib
import filecmp
import http.client
import http.server
import json
import signal
import sys
import tempfile
import threading
import traceback
from pathlib import Path

from check_eviction import address, evict, fetch, get, worker
from demo import loop, require
from loopback import LOUD, QUIET, Lab, grade, rtp

PLAY = "queue", "intent-start", "start"
FALLBACK = "worker-unavailable", "revoke-for-fallback", "intent-fallback", "fallback"


def check_events(events, evicted):
    """Require the log of one session that assigned both turns to a worker."""
    by_grant = (["open"], ["issue"], ["assigned", *(FALLBACK if evicted else PLAY), "interrupt"],
                ["issue"], ["assigned", *PLAY, "hangup"])
    session = events[0]["Action"]["Session"]
    want = []
    for grant, kinds in enumerate(by_grant):
        action = dict(Tenant="lab", Session=session, Turn=1 if grant < 3 else 2, Slot="reply")
        owner = ("trusted", "static", "local") if grant in (2, 4) else ("", "", "")
        want += [(kind, grant, action, dict(zip(("Actor", "Activation", "Worker"), owner))) for kind in kinds]
    got = [(e["Kind"], e["Grant"], e["Action"], e["Owner"]) for e in events]
    require(got == want, f"unexpected events: {got}")
    requests = {(e["Grant"], e["Request"]) for e in events}
    require(len(requests) == len({request for _, request in requests}) == 5, "a request is missing or repeated")
    times = [e["ElapsedNS"] for e in events]
    require(times == sorted(times), "the log goes back in time")


def check_http(events, workers, turns, evicted):
    """Require that the first worker got the first turn and the second the other."""
    want = []
    for instance, e in zip(workers, [e for e in events if e["Kind"] == "assigned"]):
        turn = dict(session=e["Action"]["Session"], epoch=e["Grant"], turn=e["Action"]["Turn"], request=e["Request"], text="hello")
        answer = dict(status=503, reply="eviction pending\n") if evicted and not want else dict(status=200, reply=turn)
        want.append(dict(instance=instance, turn=turn, **answer))
    require(turns == want, f"unexpected turns over HTTP: {turns}")


@contextlib.contextmanager
def observer(addr, turns):
    """Pass requests on to the worker at addr, and add each to turns with the
    instance ID that the worker gave on the same TCP connection. An error gets a
    row of its own, which check_http refuses."""
    class Observer(http.server.BaseHTTPRequestHandler):
        timeout = 2

        def do_POST(self):
            body = self.rfile.read(int(self.headers["Content-Length"]))
            with contextlib.closing(http.client.HTTPConnection(addr, timeout=2)) as conn:
                instance = fetch(conn, "/instance")["instance"]
                conn.auto_open = False  # another connection could reach another worker
                conn.request("POST", self.path, body)
                res = conn.getresponse()
                reply = res.read()
            # Before the answer, as the gateway may be gone.
            turns.append(dict(instance=instance, turn=json.loads(body), status=res.status,
                              reply=json.loads(reply) if res.status == 200 else reply.decode()))
            self.send_response(res.status)
            self.send_header("Content-Length", str(len(reply)))
            self.end_headers()
            self.wfile.write(reply)

        def log_error(self, text, *args):  # http.server keeps a timeout from handle_error
            turns.append(dict(error=text % args))

        def log_message(self, *_):
            pass

    with http.server.HTTPServer(("127.0.0.1", 0), Observer) as server:
        server.handle_error = lambda *_: turns.append(dict(error=traceback.format_exc()))
        thread = threading.Thread(target=server.serve_forever, args=(.02,))
        thread.start()
        try:
            yield loop(server.server_port)
        finally:
            server.shutdown()
            thread.join()


def call(binary, out, evicted, observe):
    """Make the call and write what was seen of it to out, also if it fails."""
    addr, lab, workers, turns = address(), Lab(), [], []
    try:
        with lab, worker(binary, addr) as (old, before):
            workers.append(before)
            if evicted:
                evict(old, addr)
            with (observer(addr, turns) if observe else contextlib.nullcontext(addr) as target,
                  lab.gateway(binary, "-live", "-two-tones", "-budget", "1s", "-worker", "http://" + target) as gateway):
                to = lab.call()
                lab.reply(12 if evicted else 30)
                require(get(addr, "/eviction") == {"evicted": evicted}, "first worker changed its state")
                old.kill()
                require(old.wait(timeout=3) == -signal.SIGKILL, "first worker had exited")
                with worker(binary, addr) as (new, after):
                    workers.append(after)
                    for packet in rtp([LOUD] * 3 + [QUIET] * 10):
                        lab.silent(.02)
                        lab.speak(packet)
                    lab.reply()
                    lab.silent(.15)
                    events = lab.bye(to, gateway)
                    (out / "events.json").write_text(json.dumps(events))
                    require(new.poll() is None, "second worker exited")
    finally:
        (out / "workers.json").write_text(json.dumps(workers))
        (out / "packets.json").write_text(json.dumps([(ns, packet.hex()) for ns, packet in lab.packets]))
        if observe:
            (out / "http.json").write_text(json.dumps(turns))


def judge(binary, out, graded, evicted, observe):
    """Check what call wrote to out, have it graded in graded, and return the IDs
    of the session and the workers."""
    events, workers, packets = (json.loads((out / f"{name}.json").read_text()) for name in ("events", "workers", "packets"))
    check_events(events, evicted)
    require((out / "http.json").exists() == observe, "http.json belongs to --observe, and only to it")
    if observe:
        check_http(events, workers, json.loads((out / "http.json").read_text()), evicted)
    grade(binary, graded, [bytes.fromhex(packet) for _, packet in packets],
          [("fallback", 12) if evicted else ("odd", 30), ("even", 30)])
    return [events[0]["Action"]["Session"], *workers]


def recheck(binary, out, evicted, observe):
    """Judge a saved call again, and require the same plan, recording and report."""
    with tempfile.TemporaryDirectory() as tmp:
        ids = judge(binary, out, Path(tmp), evicted, observe)
        same, _, _ = filecmp.cmpfiles(out, tmp, ("plan.json", "call.wav", "report.json"), shallow=False)
    require(len(same) == 3, f"of the plan, the recording and the report only {same} are as made again")
    return ids


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(1))  # by way of worker() and process()
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--bin", type=Path, required=True)
    p.add_argument("--out", type=Path, required=True, help="directory for both calls, new unless --saved")
    p.add_argument("--saved", action="store_true", help="check the calls that are in --out and make none")
    p.add_argument("--observe", action="store_true", help="put an observer between gateway and worker, which logs who got each turn")
    args = p.parse_args()
    binary, ids = args.bin.resolve(), []
    if not args.saved:
        args.out.mkdir()
    for name, evicted in (("answered", False), ("evicted", True)):
        out = args.out.resolve() / name
        if args.saved:
            seen = recheck(binary, out, evicted, args.observe)
        else:
            out.mkdir()
            call(binary, out, evicted, args.observe)
            seen = judge(binary, out, out, evicted, args.observe)
        ids += seen
        print(json.dumps({name: dict(zip(("session", "before", "after"), seen))}), flush=True)
    require(len(set(ids)) == 6, "a session or a worker was seen twice")
