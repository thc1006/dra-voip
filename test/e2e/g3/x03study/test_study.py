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

"""Tests of study.py on made-up logs and reviews."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

import study

WANT = {"lab": "lab-1", "commit": "a" * 64, "result": "passed"}
FIXED = "b" * 64


def run(*args):
    return subprocess.run([sys.executable, "-B", study.__file__, *args], capture_output=True, text=True, check=False)


class Plan(unittest.TestCase):
    def test_command(self):
        self.assertEqual(json.loads(run("plan", "--seed", "42").stdout), study.plan(42, 100))
        self.assertIn("at least 100 times", run("plan", "--seed", "42", "--rounds", "99").stderr)

    def test_plan(self):
        slots = study.plan(42, 100)
        self.assertEqual(slots, study.plan(42, 100))
        self.assertNotEqual(slots, study.plan(43, 100))
        self.assertEqual(len({slot["timing_seed"] for slot in slots}), 1000)
        for n in range(0, 1000, 10):
            self.assertEqual(sorted(slot["sequence"] for slot in slots[n:n + 10]), list(range(1, 11)))
        kinds = [slot["kind"] for slot in slots if slot["sequence"] == 6]
        self.assertEqual([kinds.count(kind) for kind in study.KINDS[6]], [34, 33, 33])


class Audit(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.slots = sorted(study.plan(42, 100)[:10], key=lambda slot: slot["sequence"])
        self.reviews = {}
        for slot in self.slots:
            facts = slot["facts"]
            (self.root / slot["slot"]).mkdir()
            for name, lines in (("executor.log", 2), ("kamailio.log", 1), ("observer.log", len(facts))):
                self.log(slot, name, "".join(f"{slot['slot']} {name} {n}\n" for n in range(lines)))
            self.driven(slot)
            review = study.template(self.root, slot) | WANT | {"reviewer": "r"}
            review["logs"]["executor.log"]["lines"] = ["refused", "current"]
            review["logs"]["kamailio.log"]["lines"] = ["current"]
            review["logs"]["observer.log"]["lines"] = ["fact"] * len(facts)
            review["observed"] = {fact: n for n, fact in enumerate(facts, 1)}
            self.reviews[slot["slot"]] = review
        self.reviews["s09-r001"]["call_ns"] = dict(zip(study.CALL, (1, 2, 3, 4)))
        self.reviews["s10-r001"]["kamailio_sha256"] = FIXED

    def log(self, slot, name, text):
        (self.root / slot["slot"] / name).write_text(text, encoding="utf-8")

    def driven(self, slot, **other):
        self.log(slot, "slot.json", json.dumps({key: slot[key] for key in ("slot", "kind", "timing_seed")} | other))

    def problems(self, kamailio=FIXED):
        return study.audit(self.root, self.slots, self.reviews, WANT, kamailio)["problems"]

    def test_all_pass(self):
        out = study.audit(self.root, self.slots, self.reviews, WANT, FIXED)
        self.assertEqual(out, {"passed": dict.fromkeys(study.FACTS, 1), "problems": {}})

    def test_template_does_not_pass(self):
        self.reviews = {slot["slot"]: study.template(self.root, slot) for slot in self.slots}
        self.assertEqual(len(self.problems()), 10)
        self.assertEqual(self.reviews["s09-r001"]["call_ns"], dict.fromkeys(study.CALL))
        self.assertEqual(self.reviews["s10-r001"]["kamailio_sha256"], "")

    def test_review_that_does_not_pass(self):
        for name, sequence, edit, want in (
                ("another build", 1, lambda r: r.update(lab="lab-2"), "lab is 'lab-2'"),
                ("another seed", 1, lambda r: r.update(timing_seed="1"), "timing_seed"),
                ("no reviewer", 1, lambda r: r.update(reviewer=" "), "no reviewer"),
                ("null as reviewer", 1, lambda r: r.update(reviewer=None), "no reviewer"),
                ("a list as reviewer", 1, lambda r: r.update(reviewer=["r"]), "AttributeError"),
                ("old command accepted", 1, lambda r: r["logs"]["executor.log"].update(lines=["accepted", "current"]), "line 1 is 'accepted'"),
                ("line not read", 1, lambda r: r["logs"]["kamailio.log"].update(lines=["unread"]), "line 1 is 'unread'"),
                ("line left out", 1, lambda r: r["logs"]["executor.log"].update(lines=["current"]), "2 lines, 1 reviewed"),
                ("no command", 1, lambda r: r["logs"]["kamailio.log"].update(lines=["other"]), "no command"),
                ("fact left out", 4, lambda r: r["observed"].pop("resend-accepted"), "KeyError: 'resend-accepted'"),
                ("fact without a line", 4, lambda r: r["observed"].update({"resend-accepted": 4}), "no line"),
                ("two facts on a line", 4, lambda r: r["observed"].update({"resend-accepted": 1}), "the same line"),
                ("call up after the reload by the log", 9, lambda r: r["observed"].update({"call-up": 4, "reload-started": 3}), "out of order"),
                ("call up after the reload began", 9, lambda r: r["call_ns"].update({"call-up": 2}), "no call was up"),
                ("reload that took no time", 9, lambda r: r["call_ns"].update({"reload-ended": 2}), "no call was up"),
                ("call ended in the reload", 9, lambda r: r["call_ns"].update({"call-down": 3}), "no call was up"),
                ("call_ns in seconds", 9, lambda r: r["call_ns"].update({"call-down": 4.5}), "want integers"),
                ("call_ns left empty", 9, lambda r: r["call_ns"].update({"call-up": None}), "want integers"),
                ("another Kamailio", 10, lambda r: r.update(kamailio_sha256="c" * 64), "kamailio_sha256")):
            with self.subTest(name):
                slot = f"s{sequence:02}-r001"
                whole = json.dumps(self.reviews[slot])
                edit(self.reviews[slot])
                problems = self.problems()
                self.assertEqual(list(problems), [slot])
                self.assertIn(want, problems[slot])
                self.reviews[slot] = json.loads(whole)

    def test_order_of_the_facts(self):
        for sequence, facts in study.FACTS.items():
            lines = {fact: n for n, fact in enumerate(facts, 1)}
            self.reviews[f"s{sequence:02}-r001"]["observed"] = lines | {facts[0]: 2, facts[1]: 1}
        self.assertEqual(self.problems(), {f"s{n:02}-r001": "ValueError: the facts are out of order" for n in (1, 2, 3, 5, 6, 7, 8)})

    def test_run_of_another_plan(self):
        self.driven(self.slots[0], timing_seed=study.plan(43, 100)[0]["timing_seed"])
        self.driven(self.slots[5], kind="record-deleted")
        (self.root / "s03-r001" / "slot.json").unlink()
        problems = self.problems()
        self.assertEqual(list(problems), ["s01-r001", "s03-r001", "s06-r001"])
        self.assertIn("which is not the plan's", problems["s01-r001"])
        self.assertIn("FileNotFoundError", problems["s03-r001"])

    def test_no_fixed_kamailio(self):
        self.assertEqual(self.problems(kamailio=None), {"s10-r001": "ValueError: no Kamailio with both fixes named"})

    def test_missing_review(self):
        del self.reviews["s03-r001"]
        self.assertEqual(self.problems(), {"s03-r001": "ValueError: no review"})

    def test_changed_and_cut_logs(self):
        self.log(self.slots[0], "executor.log", "another\n" * 2)
        self.log(self.slots[1], "executor.log", "s02-r001 executor.log 0\ns02")
        self.assertEqual(self.problems(), {"s01-r001": "ValueError: executor.log changed after the review",
                                           "s02-r001": "ValueError: executor.log is empty or cut"})

    def test_log_that_cannot_be_read(self):
        bad, read = self.root / "s02-r001" / "kamailio.log", Path.read_bytes

        def read_bytes(path):
            if path == bad:
                raise PermissionError("denied")
            return read(path)

        with mock.patch.object(Path, "read_bytes", read_bytes):
            self.assertEqual(self.problems(), {"s02-r001": "PermissionError: denied"})

    def test_logs_that_runs_share(self):
        for n, name, text in ((3, "kamailio.log", "s03-r001 kamailio.log 0\n"), (6, "kamailio.log", "s06-r001 kamailio.log 0\n"),
                              (7, "executor.log", "one\n"), (7, "kamailio.log", "one\n")):
            self.log(self.slots[n], name, text)
            review = self.reviews[self.slots[n]["slot"]]["logs"][name]
            review.update(sha256=study.sha256(text.encode()), lines=["current"])
        del self.reviews["s06-r001"]
        self.assertEqual(self.problems(), {"s03-r001": "ValueError: has a log of s04-r001",
                                           "s04-r001": "ValueError: has a log of s03-r001",
                                           "s06-r001": "ValueError: no review",
                                           "s07-r001": "ValueError: has a log of s06-r001",
                                           "s08-r001": "ValueError: has a log of s08-r001"})

    def test_read_reviews(self):
        path, line = self.root / "reviews.jsonl", json.dumps(self.reviews["s01-r001"]) + "\n"
        path.write_text(line, encoding="utf-8")
        self.assertEqual(list(study.read_reviews(path, self.slots)), ["s01-r001"])
        for bad in (line * 2, '{"slot": "s01-r101"}\n'):
            path.write_text(bad, encoding="utf-8")
            with self.assertRaisesRegex(ValueError, "reviewed twice or not in the plan"):
                study.read_reviews(path, self.slots)

    def test_commands(self):
        templates = run("template", "--seed", "42", self.root).stdout.splitlines()
        self.assertEqual([json.loads(line) for line in templates],
                         [study.template(self.root, slot) for slot in study.plan(42, 100)[:10]])
        reviews = "".join(json.dumps(review) + "\n" for review in self.reviews.values())
        (self.root / "reviews.jsonl").write_text(reviews, encoding="utf-8")
        args = ("audit", "--seed", "42", "--lab", "lab-1", "--kamailio-sha256", FIXED, self.root, "--commit")
        out = run(*args, "a" * 64)
        self.assertEqual((out.returncode, len(json.loads(out.stdout)["problems"])), (1, 990))
        self.assertIn("not a full commit ID", run(*args, "a" * 40).stderr)
        (self.root / "reviews.jsonl").write_text("[]\n", encoding="utf-8")
        self.assertNotIn("Traceback", run(*args, "a" * 64).stderr)

    def test_run_that_the_plan_does_not_have(self):
        (self.root / "reviews.jsonl").write_text("", encoding="utf-8")
        (self.root / "s01-r101").mkdir()
        for command in ("template",), ("audit", "--lab", "lab-1", "--commit", "a" * 64):
            with self.subTest(command[0]):
                out = run(*command, "--seed", "42", self.root)
                self.assertEqual((out.returncode, out.stdout), (1, ""))
                self.assertIn("not in the plan, with its seed and rounds: s01-r101", out.stderr)
                self.assertNotIn("not in the plan", run(*command, "--seed", "42", "--rounds", "101", self.root).stderr)


if __name__ == "__main__":
    unittest.main()
