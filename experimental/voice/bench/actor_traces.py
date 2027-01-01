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

"""Summarize the traces of normal actor-lab runs and name the ones left out."""
import argparse
import hashlib
import json
from collections import defaultdict
from pathlib import Path


def distinct(pairs):
    obj = dict(pairs)
    if len(obj) != len(pairs):
        raise ValueError("duplicate JSON key")
    return obj


def read_cycle(data):
    """Return the population, run, Actor UIDs and stage times of one complete trace."""
    rows = [json.loads(line, object_pairs_hook=distinct) for line in data.splitlines()]
    if not rows or not data.endswith(b"\n"):
        raise ValueError("empty or cut JSONL")
    runtime, name = rows[0]["runtime"], rows[0]["run"]
    if runtime not in ("gvisor", "microvm") or not name:
        raise ValueError("unknown runtime or missing run")
    for r in rows:
        if (r["runtime"], r["run"], r["mode"]) != (runtime, name, "normal"):
            raise ValueError("mixed runs or non-normal cycle")
        if r["result"] != "ok" or type(r["duration_ns"]) is not int or r["duration_ns"] <= 0:
            raise ValueError(f"bad result or duration at {r['stage']}")
    by_stage = {r["stage"]: r for r in rows}
    fidelity = by_stage["suspend"]["assignment"]["Fidelity"]
    if fidelity not in ("SNAPSHOT_FIDELITY_MEMORY", "SNAPSHOT_FIDELITY_VOLUMES", "SNAPSHOT_FIDELITY_ROOTFS"):
        raise ValueError("unknown fidelity")
    suffix = "-restored" if fidelity == "SNAPSHOT_FIDELITY_MEMORY" else "-restarted"
    stages = ["create", "resume", "instance", "turn", "proxy", "suspend", "restore",
              "instance"+suffix, "turn"+suffix, "proxy"+suffix, "park", "replace",
              "instance-replacement", "turn-replacement", "proxy-replacement", "finish"]
    if [r["stage"] for r in rows] != stages:
        raise ValueError("incomplete cycle or unexpected ordering")
    first, second, third = [by_stage[k]["assignment"] for k in ("resume", "restore", "replace")]
    pool = (runtime, fidelity, first["Namespace"], first["Pool"], first["Template"])
    if not all(pool) or not first["Atespace"] or not first["UID"] or not third["UID"] or first["UID"] != second["UID"] or first["UID"] == third["UID"]:
        raise ValueError("missing identity or wrong replacement")
    if len({a["Activation"] for a in (first, second, third) if a["Activation"]}) != 3:
        raise ValueError("missing or repeated activation")
    snapshot = by_stage["suspend"]["assignment"]
    if (snapshot["Snapshot"] != second["Snapshot"] or snapshot["Generation"] != second["Generation"]
            or second["Fidelity"] != fidelity):
        raise ValueError("restored a different snapshot")
    prev = {}
    for i, r in enumerate(rows):
        a = r["assignment"]
        active = first if i < 6 else second if i < 11 else third
        expected = name + ("-a" if i < 11 else "-b")
        if (a["Atespace"], a["Template"]) != (first["Atespace"], first["Template"]):
            raise ValueError("template or atespace changed")
        if r["actor"] != expected or a["Name"] != expected or a["UID"] != active["UID"]:
            raise ValueError("wrong Actor")
        if (type(a["Generation"]) is not int or a["Generation"] < 0
                or type(a["Version"]) is not int or a["Version"] < 1):
            raise ValueError("invalid Actor generation or version")
        if r["stage"] in ("create", "resume", "suspend", "restore", "park", "replace", "finish"):
            if a["Version"] <= prev.get(expected, 0):
                raise ValueError("Actor version did not advance")
            prev[expected] = a["Version"]
        if r["stage"] in ("create", "suspend", "park", "finish"):
            if a["State"] != "ACTOR_STATE_SUSPENDED" or any(
                    a[k] for k in ("Activation", "WorkerUID", "Runtime", "Namespace", "Pool")):
                raise ValueError("unexpected assignment while suspended")
            if r["stage"] != "create" and (
                    a["Fidelity"] != fidelity or not a["Snapshot"] or a["Snapshot"] == active["Snapshot"]
                    or a["Generation"] <= active["Generation"]):
                raise ValueError("snapshot mismatch")
        elif a["State"] != "ACTOR_STATE_RUNNING" or not a["WorkerUID"] or a != active:
            raise ValueError("running assignment mismatch")
        elif (a["Runtime"], a["Namespace"], a["Pool"], a["Template"], a["Activation"]) != (
                runtime, first["Namespace"], first["Pool"], first["Template"], active["Activation"]):
            raise ValueError("worker assignment changed")
    times = {k: v["duration_ns"] for k, v in by_stage.items()}
    times["post_resume_turn_minus_first_turn"] = times["turn"+suffix] - times["turn"]
    return pool, name, (first["UID"], third["UID"]), times


def summarize(paths):
    events, values, seen = [], defaultdict(list), set()
    population = None
    for path in paths:
        rec = {"file": str(path)}
        events.append(rec)
        try:
            data = path.read_bytes()
            rec["sha256"] = hashlib.sha256(data).hexdigest()
            key, run, ids, times = read_cycle(data)
            if population is not None and population != key:
                raise ValueError("different runtime, fidelity, namespace, pool or template")
            if set((run, *ids)) & seen:
                raise ValueError("repeated run or Actor UID")
        except (KeyError, TypeError, ValueError, OSError) as exc:
            rec["error"] = str(exc)
            continue
        seen.update((run, *ids))
        population = key
        rec.update(run=run, durations_ns=times)
        for stage, duration in times.items():
            values[stage].append(duration)
    metrics = {}
    for stage, samples in values.items():
        samples.sort()
        n = len(samples)
        metrics[stage] = {"n": n, "p50_ns": samples[(n-1)//2], "p95_ns": samples[(n*95-1)//100]}
    fields = ["runtime", "fidelity", "namespace", "pool", "template"]
    return {"population": dict(zip(fields, population or ())), "metrics": metrics, "runs": events,
            "excluded": sum("error" in e for e in events)}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("traces", type=Path, nargs="+")
    result = summarize(parser.parse_args().traces)
    print(json.dumps(result, indent=2))
    raise SystemExit(int(bool(result["excluded"])))
