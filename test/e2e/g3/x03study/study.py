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

"""Plan the lab runs of X03's handover sequences."""
import argparse
import hashlib
import json

# What a run of each sequence has to show.
FACTS = {
    1: ["old-leader-stopped", "change-completed", "old-leader-resumed", "queued-write-refused"],
    2: ["term-11-committed", "authority-at-12", "term-11-state-arrived", "term-11-state-refused"],
    3: ["fence-reply-lost", "fence-retried-in-term", "fence-confirmed"],
    4: ["old-revision-refused", "other-content-refused", "resend-accepted"],
    5: ["handover-started", "kamailio-restarted", "membership-restored"],
    6: ["fault", "authority-checked-again"],
    7: ["second-writer-tried", "second-writer-kept-out"],
    8: ["apply-started", "executor-killed", "state-recovered"],
    9: ["set-added", "set-in-database", "call-up", "reload-started", "reload-ended", "call-down"],
    10: ["build-has-5237-fix", "build-has-5238-fix", "relay-silent", "other-set-not-delayed",
         "nodes-reloaded", "no-early-use"],
}
# The kinds of sequences 6 and 7, which take turns.
KINDS = {6: ("executor-restarted", "record-deleted", "api-restored"), 7: ("second-executor", "controller-uid")}


def sha256(data):
    return hashlib.sha256(data).hexdigest()


def plan(seed, rounds):
    """Each round has the ten sequences once, in an order drawn from seed."""
    slots = []
    for n in range(1, rounds + 1):
        drawn = []
        for sequence in FACTS:
            slot = f"s{sequence:02}-r{n:03}"
            key = sha256(f"{seed}/{slot}".encode())
            kinds = KINDS.get(sequence, ("",))
            drawn.append((key[16:], {"slot": slot, "sequence": sequence, "kind": kinds[(n - 1) % len(kinds)],
                                     "timing_seed": str(int(key[:16], 16)), "facts": FACTS[sequence]}))
        slots += [slot for _, slot in sorted(drawn)]
    return slots


def count(text):
    n = int(text)
    if n < 100:
        raise argparse.ArgumentTypeError("each sequence has to pass at least 100 times")
    return n


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    commands = cli.add_subparsers(required=True, dest="command")
    sub = commands.add_parser("plan", help="print the runs in order")
    sub.add_argument("--seed", type=int, required=True)
    sub.add_argument("--rounds", type=count, default=100)
    args = cli.parse_args()
    print(json.dumps(plan(args.seed, args.rounds), indent=2))


if __name__ == "__main__":
    main()
