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

import json
import signal
import subprocess
import sys
import tempfile
import unittest
from collections import Counter
from pathlib import Path
from unittest import mock

import study

# A voice-trial that is late in its first run only.
TRIAL = """
import json, pathlib, sys
out = pathlib.Path(sys.argv[sys.argv.index("-out") + 1])
late = 0 if any(out.parents[1].glob("*/*/summary.json")) else 9
if out.parents[1].name == "broken" and out.parent.name == "block-001-1":
    sys.exit(1)
out.mkdir()
(out / "summary.json").write_text(json.dumps({"late": {"p99_ns": late}}))
(out / "args.json").write_text(json.dumps(sys.argv))
"""


class TestStudy(unittest.TestCase):
    def test_design(self):
        names = ["a", "b", "c"]
        plan = study.design(names, 12, 7)
        for i in range(3):
            self.assertEqual(set(Counter(cells[i] for cells in plan).values()), {2})
        self.assertEqual(len({tuple(cells) for cells in plan}), 12)
        for cells in plan:
            self.assertEqual(len(set(cells)), 6)
        self.assertEqual(plan, study.design(names, 12, 7))
        self.assertNotEqual(plan, study.design(names, 12, 8))
        for blocks in (0, 6, 13):
            self.assertRaises(ValueError, study.design, names, blocks, 7)

    def study(self, d, name, stop_at):
        """Run main() with TRIAL and SIGTERM before the given block attempt."""
        (d / "trial.py").write_text(TRIAL)
        args = ["study.py", "queue", str(d / name), "--bin", "x", "--trial-cpus", "0", "--worker", "http://w",
                "--blocks", "48", "--late-ns", "5", "--seed", "40"]
        trial = [sys.executable, "-I", str(d / "trial.py")]
        run = study.run_block
        seen = []

        def fake(cells, flags, out, command, url, stop):
            seen.append(out)
            if len(seen) == stop_at:
                signal.raise_signal(signal.SIGTERM)
            return run(cells, flags, out, [*trial, *command[4:]], url, stop)

        self.addCleanup(signal.signal, signal.SIGTERM, signal.getsignal(signal.SIGTERM))
        with mock.patch.object(study, "run_block", fake), \
                mock.patch.object(sys, "argv", args), mock.patch("builtins.print"):
            study.main()

    def test_late_block_and_stop(self):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            self.study(d, "out", 4)
            record = json.loads((d / "out/study.json").read_text())
            got = json.loads((d / "out/block-001-1/http-queue-4/args.json").read_text())
        self.assertEqual(record["complete"], ["block-000-1", "block-000-2", "block-001-1"])
        self.assertEqual(record["used"], ["block-000-2", "block-001-1"])
        self.assertEqual(record["failure"], "stopped early")
        for flag in ("-seed=41", "-capacity=8", "-queue=4", "http://w"):
            self.assertIn(flag, got)

    def test_failed_run_keeps_the_record(self):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            with self.assertRaises(subprocess.CalledProcessError):
                self.study(d, "broken", 0)
            record = json.loads((d / "broken/study.json").read_text())
        self.assertEqual(record["used"], ["block-000-2"])
        self.assertIn("CalledProcessError", record["failure"])


if __name__ == "__main__":
    unittest.main()
