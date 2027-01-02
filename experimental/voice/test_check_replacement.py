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

from check_replacement import call, check_events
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
                call(root, root, False)
            self.assertEqual([json.loads((root/f"{name}.json").read_text()) for name in ("workers", "packets")], [["a"], []])


if __name__ == "__main__":
    unittest.main()
