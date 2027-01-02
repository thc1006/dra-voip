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

"""Tests of sequences.py on made-up runs of the handover tests."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

import sequences

SOURCES = Path(__file__).resolve().parents[3] / "media/kamailiocfg"


def events(name, *lines, end="pass"):
    top = name.split("/")[0]
    timing = "x_test.go:71: repeat this timing with DRAVOIP_SEQ_RUNS=3 DRAVOIP_SEQ_SEED=42"
    out = [{"Action": "output", "Test": top, "Output": line + "\n"} for line in (timing, *lines)]
    out += [{"Action": "pass", "Test": name}, {"Action": end}]
    return [{"Package": sequences.PACKAGE} | event for event in out]


class Sequences(unittest.TestCase):
    def one(self, name, *lines):
        out, = sequences.summary(events(name, *lines))["tests"]
        self.assertEqual((out.pop("test"), out.pop("runs"), out.pop("seed")), (name, 3, "42"))
        return out

    def test_handover(self):
        self.assertEqual(self.one(sequences.RESUMED), {"sequence": 1})
        with self.assertRaisesRegex(ValueError, "no handover sequence ran"):
            sequences.summary(events("TestControllerHandover/after"))

    def test_killed_apply(self):
        out = self.one("TestSequenceKilledApply", "run 2: the child had exited before the kill: true")
        self.assertEqual(out, {"sequence": 8, "random_kills": 1, "exited_before_kill": [2]})

    def test_plan_reload(self):
        out = self.one("TestSequencePlanReload", *(f"run {n}: {n + 5} calls while set {n + 9} was added in 2 tries" for n in range(3)),
                       "1 of 3 reloads refused an offer")
        self.assertEqual(out, {"sequence": 9, "offers": 18, "reloads_that_refused_an_offer": 1})

    def test_rpc_delay(self):
        out = self.one("TestSequenceRPCDelay", *(f"run {n}: Apply took 5s; offer sent 112.1ms after it began waited {wait}"
                                                 for n, wait in enumerate(("4.5s", "950ms", "2.25s"))))
        self.assertEqual(out, {"sequence": 10, "offer_waited_s": [0.95, 4.5]})

    def test_long_duration(self):
        with self.assertRaisesRegex(ValueError, "bad duration 1m4s"):
            sequences.seconds("1m4s")

    def test_run_without_its_line(self):
        for name in ("TestSequenceKilledApply", "TestSequencePlanReload", "TestSequenceRPCDelay"):
            with self.subTest(name), self.assertRaisesRegex(ValueError, "did not log each of its runs"):
                sequences.summary(events(name))

    def test_run_that_does_not_count(self):
        whole = events("TestSequenceStaleSpec")
        other = [event | {"Package": "another"} for event in events("TestSequenceStaleSpec", end="fail")]
        out = sequences.summary(other + whole)
        self.assertEqual((len(out["tests"]), out["missing"]), (1, [1, 2, 3, 5, 6, 7, 8, 9, 10]))
        for want, bad in {"no end": whole[:-1], "the package: fail": events("TestSequenceStaleSpec", end="fail"),
                          "more than one run": whole + whole, "0 timings": whole[1:],
                          "TestSequenceStaleSpec: skip": [whole[0] | {"Action": "skip"}, *whole]}.items():
            with self.subTest(want), self.assertRaisesRegex(ValueError, want):
                sequences.summary(bad)

    def test_command(self):
        with tempfile.NamedTemporaryFile("w", encoding="utf-8") as f:
            for lines, rc in ((events("TestSequenceStaleSpec"), 0), ([[]], 1), ([{"Package": sequences.PACKAGE}], 1)):
                with self.subTest(lines):
                    f.seek(0)
                    f.truncate()
                    f.write("".join(json.dumps(line) + "\n" for line in lines))
                    f.flush()
                    out = subprocess.run([sys.executable, "-B", sequences.__file__, f.name], capture_output=True, text=True, check=False)
                    self.assertEqual((out.returncode, "Traceback" in out.stderr), (rc, False))

    def test_lines_are_those_of_the_go_tests(self):
        for name, line in {"sequence_test.go": "repeat this timing with DRAVOIP_SEQ_RUNS=%d DRAVOIP_SEQ_SEED=%d",
                           "seqkill_test.go": "run %d: the child had exited before the kill: %t",
                           "seqplan_test.go": "run %d: %d calls while set %d was added in %d tries",
                           "seqrpcdelay_test.go": "run %d: Apply took %v; offer sent %v after it began waited %v"}.items():
            self.assertIn(line, (SOURCES / name).read_text(encoding="utf-8"))
        tests = "".join(p.read_text(encoding="utf-8") for p in SOURCES.glob("*_test.go"))
        for name in sequences.SEQUENCES:
            self.assertIn(f"func {name.split('/')[0]}(", tests)


if __name__ == "__main__":
    unittest.main()
