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

import actor_traces as traces


def rows(name="lab", runtime="gvisor", fidelity="MEMORY", space="space"):
    suffix = "-restored" if fidelity == "MEMORY" else "-restarted"
    stages = ["create", "resume", "instance", "turn", "proxy", "suspend", "restore",
              "instance"+suffix, "turn"+suffix, "proxy"+suffix, "park", "replace",
              "instance-replacement", "turn-replacement", "proxy-replacement", "finish"]
    records = []
    generation = [0]*5 + [1]*5 + [2] + [0]*4 + [1]
    version = [1] + [2]*4 + [3] + [4]*4 + [5] + [2]*4 + [3]
    for i, stage in enumerate(stages):
        actor = name + ("-a" if i < 11 else "-b")
        inactive = stage in ("create", "suspend", "park", "finish")
        act = "1" if i < 6 else "2" if i < 11 else "3"
        assignment = dict(Name=actor, UID=actor+"-uid", Activation="" if inactive else act,
                          Runtime="" if inactive else runtime, Namespace="" if inactive else "ns",
                          Pool="" if inactive else "pool", Template="voice", Version=version[i],
                          Atespace=space, Fidelity="SNAPSHOT_FIDELITY_"+fidelity if generation[i] else "",
                          Snapshot=actor+str(generation[i]) if generation[i] else "",
                          Generation=generation[i], WorkerUID="" if inactive else "worker",
                          State="ACTOR_STATE_SUSPENDED" if inactive else "ACTOR_STATE_RUNNING")
        records.append(dict(actor=actor, assignment=assignment, mode="normal", stage=stage,
                            runtime=runtime, run=name, result="ok", duration_ns=i+1))
    return records


def encode(items):
    return b"".join((json.dumps(row)+"\n").encode() for row in items)


class TraceTest(unittest.TestCase):
    def test_two_modes(self):
        for fidelity in ("MEMORY", "VOLUMES", "ROOTFS"):
            key, _, _, times = traces.read_cycle(encode(rows(fidelity=fidelity)))
            self.assertEqual(times["post_resume_turn_minus_first_turn"], 5)
            self.assertEqual(key[1], "SNAPSHOT_FIDELITY_"+fidelity)

    def test_reject(self):
        bad = [b"{}", encode(rows())[:-1], encode(rows()[1:]), encode(rows()[:-1]),
               encode(rows()).replace(b'{"actor":', b'{"actor":"x","actor":')]
        for key, value in (("WorkerUID", ""), ("State", "ACTOR_STATE_CRASHED"),
                           ("UID", "old"), ("Activation", "1"), ("Snapshot", "other")):
            data = rows()
            data[6]["assignment"][key] = value
            bad.append(encode(data))
        for key, value in (("result", "error"), ("mode", "eviction"), ("duration_ns", True),
                           ("run", "other"), ("runtime", "microvm")):
            data = rows()
            data[1][key] = value
            bad.append(encode(data))
        for key, value in (("Version", 2), ("WorkerUID", "retained"), ("Generation", True),
                           ("Snapshot", ""), ("Fidelity", "SNAPSHOT_FIDELITY_VOLUMES")):
            data = rows()
            data[5]["assignment"][key] = value
            bad.append(encode(data))
        data = rows()
        data[-1]["assignment"]["Atespace"] = "other"
        bad.append(encode(data))
        bad.append(encode(rows(space="")))
        for value in bad:
            with self.assertRaises(ValueError):
                traces.read_cycle(value)

    def test_two_atespaces(self):
        with tempfile.TemporaryDirectory() as root:
            paths = []
            for i, scale in enumerate((30, 10, 20, 40)):
                data = rows(f"run{i}", space=f"space{i}")
                for row in data:
                    row["duration_ns"] *= scale
                paths.append(Path(root)/str(i))
                paths[-1].write_bytes(encode(data))
            result = traces.summarize(paths)
            self.assertEqual(result["excluded"], 0)
            self.assertEqual(result["metrics"]["create"], {"n": 4, "p50_ns": 20, "p95_ns": 40})

    def test_keep_failures(self):
        with tempfile.TemporaryDirectory() as root:
            a, b, c, d = [Path(root)/name for name in "abcd"]
            a.write_bytes(encode(rows("one")))
            b.write_bytes(encode(rows("two", runtime="microvm")))
            c.write_bytes(encode(rows("three", fidelity="ROOTFS")))
            result = traces.summarize([a, a, b, c, d])
            self.assertEqual(result["excluded"], 4)
            self.assertEqual(result["metrics"]["turn"]["n"], 1)
            self.assertEqual(len(result["runs"]), 5)


if __name__ == "__main__":
    unittest.main()
