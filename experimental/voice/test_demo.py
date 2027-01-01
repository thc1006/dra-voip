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

# A worker that is ready, or a gateway that never answers. Each writes its
# process ID and whether it got the variable of the test.
FAKE = f"""#!{sys.executable}
import http.server, os, signal, sys
signal.alarm(60)
with open(__file__ + ".tmp", "w") as f:
    print(os.getpid(), "VOICE_TEST" in os.environ, file=f)
os.rename(__file__ + ".tmp", __file__ + ".pid")
if sys.argv[1] != "-http":
    signal.pause()
class Ready(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.end_headers()
host, port = sys.argv[2].split(":")
http.server.HTTPServer((host, int(port)), Ready).serve_forever()
"""


class TestDemo(unittest.TestCase):
    def test_sigterm(self):
        with tempfile.TemporaryDirectory() as root:
            files = [Path(root)/name for name in ("voice-worker", "voice-gateway")]
            for path in files:
                path.write_text(FAKE)
                path.chmod(0o700)
            demo = subprocess.Popen([sys.executable, "-B", Path(__file__).with_name("demo.py"), "--bin", root],
                                    env=dict(os.environ, VOICE_TEST="1"), stderr=subprocess.DEVNULL)
            started = [Path(f"{path}.pid") for path in files]
            end = time.monotonic() + 20
            while not all(p.exists() for p in started) and time.monotonic() < end:
                time.sleep(.01)
            demo.send_signal(signal.SIGTERM)
            self.assertNotEqual(demo.wait(timeout=20), 0)
            for path in started:
                pid, variable = path.read_text().split()
                self.assertEqual(variable, "False", f"{path.stem} got the environment of the demo")
                with self.assertRaises(ProcessLookupError, msg=f"{path.stem} still runs"):
                    os.kill(int(pid), signal.SIGKILL)


if __name__ == "__main__":
    unittest.main()
