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

"""Tests of timeline.py on made-up runs."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

import timeline

S = timeline.NS
MARKS = "api-down\t1005\nkill\t1010\nsigkill\t1010\napi-up\t1040\n"
RULE = "-A KUBE-SEP-1 -j DNAT --to-destination 10.78.0.10:6443"
SLICE = '7 [{"addresses":["10.78.0.10"],"conditions":{"ready":true}}]'
BEFORE = "1000\t1000.1\t0\t200\n"


class Timeline(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.put("marks.tsv", MARKS + "ready\t1047\nlisted\t1048\n")
        self.put("readyz.tsv", BEFORE + "1040.2\t1041\t7\t000\n1043\t1043.1\t0\t503\n1045\t1045.000000001\t0\t200\n")
        self.put("api-stop.json", '{"moveStart": "1970-01-01T00:16:41Z", "moveEnd": "1970-01-01T00:16:42Z", "seen": "1970-01-01T00:16:43Z"}')
        self.put("api-start.json", '{"moveStart": "1970-01-01T00:17:20.1Z", "moveEnd": "1970-01-01T00:17:20.2Z", "seen": "1970-01-01T08:17:23+08:00"}')
        for name in ("kamailio-before.json", "kamailio-after.json"):
            self.pod(name, "cp")
        self.reads = [(1001, "rules", 0, RULE), (1001.5, "slice", 0, SLICE), (1006, "rules", 0, "-j REJECT"),
                      (1006.5, "slice", 1, "refused"), (1041, "slice", 0, "8 "), (1042, "slice", 0, SLICE),
                      (1051, "rules", 0, "-j REJECT"), (1052, "requests", 0, RULE), (1052, "rules", 0, RULE)]
        self.node()
        self.put("uac-new.err", "1029.5: received 'SIP/2.0 503 Not Ready\nVia: x\n" * 2)
        self.sipp((1049, 5, 0), (1050, 6, 1), (1051, 7, 3))

    def put(self, name, text):
        (self.root / name).write_text(text, encoding="utf-8")

    def pod(self, name, node):
        self.put(name, json.dumps({"items": [{"metadata": {"uid": "u"}, "spec": {"nodeName": node}}]}))

    def node(self, end="# end\n"):
        self.put("service-cp.tsv", "".join(f"{t}\t{t}\t{kind}\t{rc}\t{text}\n" for t, kind, rc, text in self.reads) + end)

    def sipp(self, *rows, first=1050, ended=False):
        self.put("new.csv", "CurrentTime;TotalCallCreated;SuccessfulCall(C)\n" + "".join(f"d\tt\t{t};{n};{done}\n" for t, n, done in rows))
        self.put("new-call.json", json.dumps({"placed": rows[-1][1], "firstCompleted": first, "ended": ended}))

    def analyze(self):
        return timeline.analyze(self.root)

    def test_whole_run(self):
        out = self.analyze()
        self.assertEqual((out["gaps"], out["errors"]), ([], []))
        self.assertEqual(out["marks_ns"]["ready"], 7 * S)
        self.assertEqual(out["api_start"], {"move_ns": [S // 10, S // 5], "seen_ns": 3 * S})
        self.assertEqual(out["service"]["first_200_ns"], [5 * S, 5 * S + 1])

    def test_calls(self):
        out = self.analyze()
        self.assertEqual(out["calls"], {"placed": 7, "first_completed_ns": [9 * S, 10 * S]})
        self.assertEqual(out["refused_before_start"], 2)

    def test_calls_without_a_row_before(self):
        self.sipp((1050, 6, 2))
        self.assertEqual(self.analyze()["calls"]["first_completed_ns"], [None, 10 * S])

    def test_no_call_completed(self):
        self.sipp((1050, 6, 0), first=None, ended=True)
        out = self.analyze()
        self.assertIsNone(out["calls"]["first_completed_ns"])
        self.assertEqual(out["gaps"], ["SIPp or its UAS ended early", "SIPp completed no call"])

    def test_calls_that_differ(self):
        for name, rows, first in (("another time", [(1049, 5, 0), (1050, 6, 2)], 1049), ("none in the rows", [(1050, 6, 0)], 1050),
                                  ("none in new-call.json", [(1050, 6, 2)], None)):
            with self.subTest(name):
                self.sipp(*rows, first=first)
                self.assertEqual(self.analyze()["errors"], ["new-call.json: new-call.json and new.csv differ"])

    def test_number_of_calls_that_differs(self):
        self.put("new-call.json", '{"placed": 8, "firstCompleted": 1050}')
        self.assertEqual(self.analyze()["errors"], ["new-call.json: new-call.json and new.csv have different numbers of calls"])

    def test_bad_call_files(self):
        for name, bad in ("new-call.json", "[]"), ("new.csv", "CurrentTime;SuccessfulCall(C)\n1050;2\n"):
            with self.subTest(name):
                self.sipp((1049, 5, 0), (1050, 6, 2))
                self.put(name, bad)
                out = self.analyze()
                self.assertEqual(([e.split(":")[0] for e in out["errors"]], out["calls"], out["refused_before_start"]), ([name], None, 2))

    def test_bad_row_after_the_first_call(self):
        self.sipp((1049, 5, 0), (1050, 6, 2), ("x", 7, 3))
        self.assertEqual(self.analyze()["errors"], ["new.csv: bad Unix time 'x'"])

    def test_rows_at_the_same_time(self):
        self.sipp((1049, 5, 0), (1050, 6, 1), (1050, 7, 3))
        self.assertEqual(self.analyze()["errors"], [])

    def test_rows_that_are_missing_or_out_of_order(self):
        for want, rows in ("no rows", []), ("the rows are out of order", ["d\tt\t1050;6;2", "d\tt\t1049;7;3"]):
            with self.subTest(want):
                self.put("new.csv", "\n".join(["CurrentTime;TotalCallCreated;SuccessfulCall(C)", *rows, ""]))
                self.assertEqual(self.analyze()["errors"], [f"new.csv: {want}"])

    def test_empty_error_log(self):
        self.put("uac-new.err", "")
        out = self.analyze()
        self.assertEqual((out["refused_before_start"], out["gaps"]), (0, ["uac-new.err is empty"]))

    def test_node(self):
        self.assertEqual(self.analyze()["nodes"], {"cp": {
            "rules": {"gone_ns": [-34 * S] * 2, "read_before": {"read_ns": [11 * S] * 2, "state": "gone"}, "back_ns": [12 * S] * 2},
            "slice": {"gone_ns": None, "read_before": {"read_ns": [S] * 2, "state": "gone"}, "back_ns": [2 * S] * 2}}})

    def test_node_reads_that_failed(self):
        self.reads[-3:] = [(1051, "rules", 1, ""), (1052, "rules", 1, "Another app is currently holding the lock"), (1053, "rules", 0, RULE)]
        self.node()
        self.assertEqual(self.analyze()["nodes"]["cp"]["rules"]["read_before"], {"read_ns": [12 * S] * 2, "state": "unread"})

    def test_node_without_slice_reads(self):
        self.reads = [r for r in self.reads if r[1] != "slice"]
        self.node()
        out = self.analyze()
        self.assertEqual((list(out["nodes"]["cp"]), out["gaps"]), (["rules"], []))

    def test_node_without_the_endpoint_at_the_end(self):
        self.reads.pop()
        self.node(end=f"1053\t1053\trules\t0\t{RULE}")
        out = self.analyze()
        self.assertIsNone(out["nodes"]["cp"]["rules"]["back_ns"])
        self.assertEqual(out["gaps"], ["the reads in service-cp.tsv ended early",
                                       "no rules in service-cp.tsv with the endpoint after the start"])

    def test_node_that_was_not_seen_without_the_endpoint(self):
        for name, reads in ("there all along", [(1001, "rules", 0, RULE), (1041, "rules", 0, RULE)]), ("no read before", [(1041, "rules", 0, RULE), (1042, "rules", 0, "-j REJECT")]):
            with self.subTest(name):
                self.reads = reads
                self.node()
                self.assertEqual(self.analyze()["gaps"], ["no rules in service-cp.tsv without the endpoint before it was back"])

    def test_200_of_a_failed_curl(self):
        self.put("readyz.tsv", BEFORE + "1041\t1041.1\t28\t200\n")
        out = self.analyze()
        self.assertIsNone(out["service"]["first_200_ns"])
        self.assertEqual(out["gaps"], ["no 200 at the Service address after the start"])

    def test_no_read_before_the_stop(self):
        self.put("readyz.tsv", "1041\t1041.1\t0\t200\n")
        self.assertEqual(self.analyze()["gaps"], ["no 200 at the Service address before the stop"])

    def test_bad_reads_leave_the_other_files(self):
        for name, bad in {"cut": "1040\t1040.1\t0\t200", "backward": "1042\t1041\t7\t000\n",
                          "before the start": "1039\t1042\t0\t200\n",
                          "overlap": "1041\t1042\t7\t000\n1041.9\t1043\t0\t200\n"}.items():
            with self.subTest(name):
                self.put("readyz.tsv", BEFORE + bad)
                out = self.analyze()
                self.assertEqual(len(out["errors"]), 1, out["errors"])
                self.assertIsNone(out["service"])
                self.assertEqual(out["api_start"]["seen_ns"], 3 * S)

    def test_bad_time(self):
        self.put("api-stop.json", '{"moveStart": "1970-01-01 00:16:41"}')
        self.assertEqual(self.analyze()["errors"], ["api-stop.json: bad time '1970-01-01 00:16:41'"])

    def test_manifest_out_of_order(self):
        for name, end, seen in ("moved back", 21, 23), ("seen during the move", 23, 22):
            with self.subTest(name):
                self.put("api-start.json", json.dumps({"moveStart": "1970-01-01T00:17:22Z", "moveEnd": f"1970-01-01T00:17:{end}Z",
                                                       "seen": f"1970-01-01T00:17:{seen}Z"}))
                self.assertEqual(self.analyze()["errors"], ["api-start.json: the manifest's move is out of order"])

    def test_pod_on_another_node(self):
        self.pod("kamailio-after.json", "worker-a")
        self.assertEqual(self.analyze()["gaps"], ["the Pod or its node is another after the kill"])

    def test_missing_file_and_mark(self):
        self.put("marks.tsv", MARKS)
        (self.root / "api-start.json").unlink()
        self.assertEqual(self.analyze()["gaps"], ["the Pod was not seen Ready", "no api-start.json"])

    def test_bad_marks(self):
        for name, bad in {"cut": MARKS.rstrip(), "short": "api-down\t1005\n", "sigterm": MARKS.replace("sigkill", "sigterm"),
                          "out of order": MARKS.replace("1040", "1001"), "no number": MARKS.replace("1040", "1e3")}.items():
            with self.subTest(name), self.assertRaises(ValueError):
                self.put("marks.tsv", bad)
                self.analyze()

    def test_exit_status(self):
        command = [sys.executable, "-B", timeline.__file__, self.root]
        good = subprocess.run(command, capture_output=True, check=False)
        self.assertEqual((good.returncode, json.loads(good.stdout)), (0, self.analyze()))
        self.put("readyz.tsv", "cut")
        self.assertEqual(subprocess.run(command, capture_output=True, check=False).returncode, 1)


if __name__ == "__main__":
    unittest.main()
