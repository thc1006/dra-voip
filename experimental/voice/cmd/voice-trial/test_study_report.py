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
import tempfile
import unittest
from pathlib import Path

import study_report


def write_run(cell, rows, delays):
    cell.mkdir(parents=True)
    plan = dict(budget_ns=40, delay_min_ns=0, delay_max_ns=9, target_delays_ns=delays)
    (cell / "plan.json").write_text(json.dumps(plan))
    (cell / "samples.jsonl").write_text("".join(json.dumps(r) + "\n" for r in rows))


def row(i, delay, late=0, checked=10, outcome="success", status="ok"):
    return dict(round=1, index=i, target_delay_ns=delay, release_to_begin_ns=late, late_ns=late + 1, checked_ns=checked,
                outcome=outcome, worker_status=status)


class TestReport(unittest.TestCase):
    def make(self, root, used=("block-000-2", "block-001-1")):
        """b has one more session on time than a in block 0, and as many in block 1."""
        full = dict(checked=1, outcome="fallback", status="capacity-full")
        short = dict(full, status="time-short")
        for block, a, b in (("block-000-1", [row(1, 5), row(2, 6, late=30)], [row(1, 5), row(2, 6)]),
                            ("block-000-2", [row(1, 5), row(2, 6, late=30)], [row(1, 5), row(2, 6)]),
                            ("block-001-1", [row(1, 5), row(2, 6, late=30, **short)], [row(1, 5), row(2, 6, **full)])):
            write_run(root / block / "m-a", a, [5, 6])
            write_run(root / block / "m-b", b, [5, 6])
        (root / "study.json").write_text(json.dumps(dict(
            conditions=["a", "b"], design=[[["m", "a"], ["m", "b"]], [["m", "b"], ["m", "a"]]],
            complete=["block-000-1", "block-000-2", "block-001-1"], used=used, failure=None, settings=dict(late_ns=10))))

    def test_report(self):
        with tempfile.TemporaryDirectory() as d:
            self.make(Path(d))
            r = study_report.report(Path(d))
        self.assertEqual(r["late_runs"], {"m a": 3, "m b": 0})
        a, b = r["conditions"]["m a"], r["conditions"]["m b"]
        self.assertEqual(r["blocks"], dict(planned=2, attempted=2, used=2, dropped=0, attempts=3))
        # 30 late and 10 to the check is not before 40.
        self.assertEqual([a["sessions"], a["on_time"], a["rejected"], a["worst_late_p99_ns"]], [4, 2, 0, 31])
        self.assertEqual([a["late"], a["most_late_in_a_run"], b["late"]], [2, 1, 0])
        self.assertEqual([b["on_time"], b["rejected"]], [3, 1])
        self.assertEqual([a["time_short"], b["time_short"]], [1, 0])
        self.assertEqual(b["on_time_points_over_first"], dict(mean=25, interval=[0, 50], blocks_above=1))

    def test_unbalanced(self):
        with tempfile.TemporaryDirectory() as d:
            self.make(Path(d), used=["block-000-2"])
            r = study_report.report(Path(d))
            asked = study_report.report(Path(d), unbalanced=True)
        self.assertEqual(r["blocks"], dict(planned=2, attempted=2, used=1, dropped=1, attempts=3))
        self.assertFalse(r["balanced"])
        over = dict(mean=50, blocks_above=1)
        self.assertEqual(r["conditions"]["m b"]["on_time_points_over_first"], over)
        self.assertEqual(asked["conditions"]["m b"]["on_time_points_over_first"],
                         dict(over, interval_of_unbalanced_blocks=[50, 50]))

    def test_refuses(self):
        for name, rows, delays in (("lost row", [row(1, 5)], [5, 6]), ("other delay", [row(1, 5), row(2, 7)], [5, 6]),
                                   ("error", [row(1, 5), row(2, 6, outcome="error")], [5, 6]),
                                   ("other plan", [row(1, 5), row(2, 7)], [5, 7])):
            with self.subTest(name), tempfile.TemporaryDirectory() as d:
                self.make(Path(d))
                for f in (Path(d) / "block-001-1/m-b").iterdir():
                    f.unlink()
                (Path(d) / "block-001-1/m-b").rmdir()
                write_run(Path(d) / "block-001-1/m-b", rows, delays)
                self.assertRaises(ValueError, study_report.report, Path(d))

    def test_interval(self):
        lo, hi = study_report.interval([0, 10] * 20)
        self.assertTrue(3 < lo < 4 and 6 < hi < 7, (lo, hi))


if __name__ == "__main__":
    unittest.main()
