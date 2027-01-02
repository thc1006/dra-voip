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

"""Sum up a go test -json run of the handover sequences in test/media/kamailiocfg."""
import json
import re
import sys

PACKAGE = "github.com/thc1006/dra-voip/test/media/kamailiocfg"
RESUMED = "TestControllerHandover/resumed"
SEQUENCES = {
    RESUMED: 1,
    "TestSequenceOldTermFirst": 2,
    "TestSequenceFenceReplyLost": 3,
    "TestSequenceStaleSpec": 4,
    "TestSequenceKamailioRestart": 5,
    "TestSequenceExecutorRestart": 6,
    "TestSequenceSecondWriter": 7,
    "TestSequenceKilledApply": 8,
    "TestSequencePlanReload": 9,
    "TestSequenceRPCDelay": 10,
}
TIMING = r"repeat this timing with DRAVOIP_SEQ_RUNS=(\d+) DRAVOIP_SEQ_SEED=(\d+)"
KILL = r"run (\d+): the child had exited before the kill: (true|false)"
PLAN = r"run (\d+): (\d+) calls while set (\d+) was added in (\d+) tries"
REFUSED = r"(\d+) of (\d+) reloads refused an offer"
RPC = r"run (\d+): Apply took (\S+); offer sent (\S+) after it began waited (\S+)"
PER_SECOND = {"ns": 10**9, "µs": 10**6, "ms": 1000, "s": 1}


def seconds(duration):
    """Seconds of a Go duration under a minute."""
    m = re.fullmatch(r"(\d+(?:\.\d+)?)(ns|µs|ms|s)", duration)
    if not m:
        raise ValueError(f"bad duration {duration}")
    return float(m[1]) / PER_SECOND[m[2]]


def whole(found, runs, name):
    """Check that the test logged one line for each of its runs."""
    if [int(row[0]) for row in found] != list(runs):
        raise ValueError(f"{name} did not log each of its runs")


def summarize(name, output):
    timing = re.findall(TIMING, output)
    if len(timing) != 1:
        raise ValueError(f"{name} logged {len(timing)} timings, want 1")
    runs = int(timing[0][0])
    out = {"sequence": SEQUENCES[name], "test": name, "runs": runs, "seed": timing[0][1]}
    if name == "TestSequenceKilledApply":
        # Only every third run kills the executor at a random time.
        kills = re.findall(KILL, output)
        whole(kills, range(2, runs, 3), name)
        out["random_kills"] = len(kills)
        out["exited_before_kill"] = [int(run) for run, exited in kills if exited == "true"]
    elif name == "TestSequencePlanReload":
        plans = re.findall(PLAN, output)
        whole(plans, range(runs), name)
        (refused, reloads), = re.findall(REFUSED, output)
        out["offers"] = sum(int(calls) for _, calls, _, _ in plans)
        out["reloads_that_refused_an_offer"] = int(refused)
    elif name == "TestSequenceRPCDelay":
        delays = re.findall(RPC, output)
        whole(delays, range(runs), name)
        waits = [seconds(wait) for _, _, _, wait in delays]
        out["offer_waited_s"] = [min(waits), max(waits)]
    return out


def summary(events):
    """Sum up each sequence of one run of the package, which has to pass, and name those it did not run."""
    output, passed, finished = {}, set(), False
    for event in events:
        if event.get("Package") != PACKAGE:
            continue
        if finished:
            raise ValueError("more than one run of the package")
        test, action = event.get("Test"), event["Action"]
        if action in ("fail", "skip") and (not test or test.split("/")[0] in {n.split("/")[0] for n in SEQUENCES}):
            raise ValueError(f"{test or 'the package'}: {action}")
        if not test:
            finished = action == "pass"
        elif action == "output":
            output[test] = output.get(test, "") + event["Output"]
        elif action == "pass":
            passed.add(test)
    if not finished:
        raise ValueError("the run has no end")
    # TestControllerHandover logs the timing of all its orders.
    output[RESUMED] = output.get(RESUMED.split("/")[0], "")
    tests = [summarize(name, output.get(name, "")) for name in SEQUENCES if name in passed]
    if not tests:
        raise ValueError("no handover sequence ran")
    return {"tests": tests, "missing": [n for name, n in SEQUENCES.items() if name not in passed]}


def main():
    try:
        with open(sys.argv[1], encoding="utf-8") as f:
            print(json.dumps(summary(map(json.loads, f)), indent=2))
    except (AttributeError, IndexError, KeyError, OSError, TypeError, ValueError) as e:
        sys.exit(f"sequences.py FILE: {e}")


if __name__ == "__main__":
    main()
