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

"""Summarize the blocks of study.py from their samples, with the block as the unit."""
import argparse
import json
import random
import statistics
from collections import Counter
from pathlib import Path


def read(cell):
    """The plan and the samples of one run, checked against each other."""
    plan = json.loads((cell / "plan.json").read_bytes())
    with (cell / "samples.jsonl").open(encoding="ascii") as f:
        rows = [json.loads(line) for line in f]
    want = [(1, i + 1, d) for i, d in enumerate(plan["target_delays_ns"])]
    if [(r["round"], r["index"], r["target_delay_ns"]) for r in rows] != want:
        raise ValueError(f"{cell}: the samples do not fit the plan")
    if any(r["outcome"] not in ("success", "fallback") for r in rows):
        raise ValueError(f"{cell}: a session failed")
    return plan, rows


def count(plan, rows, limit):
    """Count from the time at which a session was due, not from its begin."""
    late = sorted(r["late_ns"] for r in rows)
    return dict(
        sessions=len(rows),
        on_time=sum(r["outcome"] == "success" and r["release_to_begin_ns"] + r["checked_ns"] < plan["budget_ns"]
                    for r in rows),
        rejected=sum(r["worker_status"] == "capacity-full" for r in rows),
        time_short=sum(r["worker_status"] == "time-short" for r in rows),
        late=sum(x > limit for x in late),
        late_p99_ns=late[(99 * len(late) - 1) // 100])


def interval(values, rounds=10000):
    """A 95% percentile bootstrap interval of the mean over blocks."""
    rng = random.Random(1)
    means = sorted(statistics.fmean(rng.choices(values, k=len(values))) for _ in range(rounds))
    return [means[rounds // 40], means[-rounds // 40 - 1]]


def balanced(plan, used):
    """Whether the used blocks have each order with each mode first equally often."""
    left = Counter(json.dumps(plan[b]) for b in used)
    return len({left[json.dumps(cells)] for cells in plan}) == 1


def report(root, unbalanced=False):
    """The counts of each setting, and with balanced blocks or on request how it compares with those before it."""
    study = json.loads((root / "study.json").read_bytes())
    names, limit = study["conditions"], study["settings"]["late_ns"]
    used = [int(name.split("-")[1]) for name in study["used"]]
    attempted = {name.split("-")[1] for name in study["complete"]}
    even = bool(used) and balanced(study["design"], used)
    table, late = {}, {}
    for out in (root / name for name in study["complete"]):
        delays = {}
        for mode, name in study["design"][int(out.name.split("-")[1])]:
            plan, rows = read(out / f"{mode}-{name}")
            c = count(plan, rows, limit)
            key = f"{mode} {name}"
            late[key] = late.get(key, 0) + (c["late_p99_ns"] > limit)
            span = plan["delay_min_ns"], plan["delay_max_ns"]
            if delays.setdefault(span, plan["target_delays_ns"]) != plan["target_delays_ns"]:
                raise ValueError(f"{out}: the runs of one block have other delays")
            if out.name in study["used"]:
                table.setdefault(key, []).append(c)
    blocks = dict(planned=len(study["design"]), attempted=len(attempted), used=len(used),
                  dropped=len(attempted) - len(used), attempts=len(study["complete"]))
    result = dict(blocks=blocks, balanced=even, failure=study["failure"], late_runs=late, conditions={})
    for key, cells in table.items():
        mode, setting = key.split()
        entry = {k: sum(c[k] for c in cells) for k in ("sessions", "on_time", "rejected", "time_short", "late")}
        entry["most_late_in_a_run"] = max(c["late"] for c in cells)
        entry["worst_late_p99_ns"] = max(c["late_p99_ns"] for c in cells)
        if setting != names[0] and (even or unbalanced):
            over = entry["on_time_points_over" if even else "on_time_points_over_in_unbalanced_blocks"] = {}
            for other in names[:names.index(setting)]:
                pairs = zip(cells, table[f"{mode} {other}"], strict=True)
                diff = [100 * (c["on_time"] - o["on_time"]) / c["sessions"] for c, o in pairs]
                over[other] = dict(mean=statistics.fmean(diff), interval=interval(diff),
                                   blocks_above=sum(d > 0 for d in diff))
        result["conditions"][key] = entry
    return result


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("out", type=Path, help="directory of study.py")
    p.add_argument("--unbalanced", action="store_true", help="compare the settings also if the orders are not balanced")
    a = p.parse_args()
    print(json.dumps(report(a.out, a.unbalanced), indent=2))


if __name__ == "__main__":
    main()
