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

"""Tests of study.py."""
import json
import subprocess
import sys
import unittest

import study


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


if __name__ == "__main__":
    unittest.main()
