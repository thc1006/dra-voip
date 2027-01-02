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

import os
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

# A worker that is wrong in the way its second line names.
FAKE = f"""#!{sys.executable}
WRONG = "%s"
import http.server, json, os, signal, sys
signal.alarm(60)
with open(__file__ + ".tmp", "w") as f:
    f.write(str(os.getpid()))
os.rename(__file__ + ".tmp", __file__ + ".pid")
seen, pending, turns = 0, False, 0
def term(*_):
    global seen, pending
    if WRONG == "exits":
        os._exit(0)
    seen, pending = seen + 1, WRONG != "silent"
signal.signal(signal.SIGTERM, term)
class Worker(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    def answer(self, status, body):
        self.send_response(status)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body.encode())
    def do_GET(self):
        self.answer(200, json.dumps(dict(instance="a", requests=2 if WRONG == "old" else 1, evicted=pending)))
    def do_POST(self):
        global pending, turns
        if self.path == "/eviction":
            pending = WRONG == "stuck"
            return self.answer(200, json.dumps(dict(evicted=pending)))
        self.rfile.read(int(self.headers["Content-Length"]))
        turns += 1  # the second one comes after the resume
        late = pending if WRONG == "forgets" else seen and (turns == 1 or WRONG == "shut")
        self.answer(503 if late else 200, "busy" if WRONG == "busy" else "evicted during the turn\\n")
    def log_message(self, *_):
        pass
host, port = sys.argv[2].split(":")
http.server.ThreadingHTTPServer((host, int(port)), Worker).serve_forever()
"""


class TestCheckEviction(unittest.TestCase):
    def start(self, root, wrong):
        worker = Path(root)/"voice-worker"
        worker.write_text(FAKE % wrong)
        worker.chmod(0o700)
        return subprocess.Popen([sys.executable, "-B", Path(__file__).with_name("check_eviction.py"), "--bin", root],
                                stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True)

    def test_workers(self):
        for wrong, want in (("", ""), ("forgets", "a turn outlived an eviction"), ("busy", "a turn outlived an eviction"),
                            ("exits", "worker exited on SIGTERM"), ("silent", "worker reports no eviction"),
                            ("stuck", "worker did not resume"),
                            ("shut", "resumed worker refuses a new turn"), ("old", "another client has asked the worker")):
            with self.subTest(wrong), tempfile.TemporaryDirectory() as root:
                check = self.start(root, wrong)
                err = check.communicate(timeout=30)[1]
                self.assertEqual((check.returncode != 0, err.strip().split("RuntimeError: ")[-1]), (want != "", want))

    def test_sigterm(self):
        with tempfile.TemporaryDirectory() as root:
            check = self.start(root, "silent")
            pid = Path(root)/"voice-worker.pid"
            end = time.monotonic() + 20
            while not pid.exists() and time.monotonic() < end:
                time.sleep(.01)
            check.terminate()
            check.communicate(timeout=20)
            with self.assertRaises(ProcessLookupError, msg="the worker still runs"):
                os.kill(int(pid.read_text()), signal.SIGKILL)


if __name__ == "__main__":
    unittest.main()
