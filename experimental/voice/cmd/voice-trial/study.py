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

"""Run voice-trial under several settings, in balanced blocks."""
import argparse
import itertools
import json
import os
import random
import signal
import subprocess
import time
from pathlib import Path

MODES = ("in-process", "http")
BASE = ("-rounds=1", "-pressure=0", "-capacity=8", "-gate=reject", "-delay-min=5ms", "-delay-max=35ms", "-budget=30ms")
NO_DELAY = ("-delay-min=0", "-delay-max=0")
QUEUE_8 = ("-gate=wait", "-queue=8")
STUDIES = {
    "queue": {"queue-0": (), "queue-2": ("-gate=wait", "-queue=2"), "queue-4": ("-gate=wait", "-queue=4"),
              "max-wait-5ms": ("-gate=wait", "-max-wait=5ms")},
    "slots": {"8-slots": (), "32-slots": ("-capacity=32",),
              "8-slots-no-delay": NO_DELAY, "32-slots-no-delay": ("-capacity=32", *NO_DELAY)},
    "reserve": {"queue-0": (), "queue-8": QUEUE_8, "queue-8-reserve-10ms": (*QUEUE_8, "-reserve=10ms"),
                "queue-8-reserve-20ms": (*QUEUE_8, "-reserve=20ms")},
}


def design(names, blocks, seed):
    """Every order of the names comes equally often with each mode first, the blocks in random order."""
    orders = list(itertools.permutations(names))
    if blocks < 1 or blocks % (2 * len(orders)):
        raise ValueError(f"need a multiple of {2 * len(orders)} blocks")
    plan = []
    for b in range(blocks):
        modes = MODES if b // len(orders) % 2 == 0 else MODES[::-1]
        plan.append([(mode, name) for mode in modes for name in orders[b % len(orders)]])
    random.Random(seed).shuffle(plan)
    return plan


def host():
    """The load, and the time of each CPU since boot in ticks."""
    stat = Path("/proc/stat").read_text(encoding="ascii").splitlines()
    return dict(time=time.time(), loadavg=Path("/proc/loadavg").read_text(encoding="ascii").strip(),
                cpus=[line for line in stat if line.startswith("cpu")])


class Stopped(Exception):
    """SIGTERM came. The run in hand was finished."""


def run_block(cells, flags, out, trial, url, stop):
    """Run one block and return the largest p99 of the trials' own lateness."""
    late = 0
    out.mkdir()
    for mode, name in cells:
        if stop:
            raise Stopped
        cell = out / f"{mode}-{name}"
        before = host()
        subprocess.run([*trial, *BASE, *flags[name], "-worker", url if mode == MODES[1] else "", "-out", cell],
                       env={}, check=True)
        (cell / "host.json").write_text(json.dumps([before, host()]), encoding="ascii")
        late = max(late, json.loads((cell / "summary.json").read_bytes())["late"].get("p99_ns", 0))
    return late


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("study", choices=STUDIES)
    p.add_argument("out", type=Path, help="new directory")
    p.add_argument("--bin", type=Path, required=True, help="directory of voice-trial")
    p.add_argument("--worker", required=True, help="URL of a voice-worker, best on another host")
    p.add_argument("--trial-cpus", required=True, help="CPUs of voice-trial, as for taskset")
    p.add_argument("--blocks", type=int, default=48)
    p.add_argument("--sessions", type=int, default=1000, help="of each run")
    p.add_argument("--interval", default="2ms", help="between two sessions")
    p.add_argument("--seed", type=int, default=1, help="of the order of the blocks and the delays of the first")
    p.add_argument("--late-ns", type=int, default=2000000, help="repeat a block with a run whose p99 lateness is above")
    p.add_argument("--attempts", type=int, default=3, help="at each block")
    a = p.parse_args()
    flags = STUDIES[a.study]
    plan = design(flags, a.blocks, a.seed)
    a.out.mkdir()
    settings = {k: v if isinstance(v, int) else str(v) for k, v in vars(a).items()}
    complete, used, stop, failure = [], [], [], None
    signal.signal(signal.SIGTERM, lambda *_: stop.append(True))
    try:
        for b, cells in enumerate(plan):
            trial = ["taskset", "-c", a.trial_cpus, a.bin / "voice-trial",
                     f"-burst={a.sessions}", f"-interval={a.interval}", f"-seed={a.seed + b}"]
            for n in range(1, a.attempts + 1):
                out = a.out / f"block-{b:03}-{n}"
                late = run_block(cells, flags, out, trial, a.worker, stop)
                complete.append(out.name)
                if late <= a.late_ns:
                    used.append(out.name)
                    break
    except Stopped:
        failure = "stopped early"
    except BaseException as e:
        failure = repr(e)
        raise
    finally:
        record = dict(settings=settings, uname=list(os.uname()), conditions=list(flags), design=plan,
                      complete=complete, used=used, failure=failure)
        (a.out / "study.json").write_text(json.dumps(record, indent=2) + "\n", encoding="utf-8")
    print(f"{len(used)} of {a.blocks} blocks had no late run")


if __name__ == "__main__":
    main()
