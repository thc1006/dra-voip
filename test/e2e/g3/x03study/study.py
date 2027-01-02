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

"""Plan X03's handover sequences for the lab, and check the review of their logs."""
import argparse
import hashlib
import json
from pathlib import Path
import re
import sys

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
# The sequences whose facts happen in the order above.
ORDERED = (1, 2, 3, 5, 6, 7, 8)
# The kinds of sequences 6 and 7, which take turns.
KINDS = {6: ("executor-restarted", "record-deleted", "api-restored"), 7: ("second-executor", "controller-uid")}
# What a line of each log may be for the review to pass.
LABELS = {"executor.log": {"current", "refused", "other"}, "kamailio.log": {"current", "refused", "other"},
          "observer.log": {"fact", "other"}}
CALL = ("call-up", "reload-started", "reload-ended", "call-down")
# What the lab driver writes into a run's slot.json, from the plan that it ran.
DRIVEN = ("slot", "kind", "timing_seed")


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


def no_other_runs(root, slots):
    """Refuse a directory in root that the plan does not have."""
    others = {path.name for path in root.iterdir() if path.is_dir()} - {slot["slot"] for slot in slots}
    if others:
        raise ValueError(f"not in the plan, with its seed and rounds: {', '.join(sorted(others))}")


def read_log(path):
    """The SHA-256 and the number of lines of a log that is whole."""
    data = path.read_bytes()
    if not data.endswith(b"\n"):
        raise ValueError(f"{path.name} is empty or cut")
    return sha256(data), data.count(b"\n")


def template(root, slot):
    """An empty review of a run."""
    logs = {}
    for name in LABELS:
        digest, lines = read_log(root / slot["slot"] / name)
        logs[name] = {"sha256": digest, "lines": ["unread"] * lines}
    review = slot | {"lab": "", "commit": "", "reviewer": "", "result": "", "observed": dict.fromkeys(slot["facts"]), "logs": logs}
    if slot["sequence"] == 9:
        review["call_ns"] = dict.fromkeys(CALL)
    if slot["sequence"] == 10:
        review["kamailio_sha256"] = ""
    return review


def check(root, slot, review, want):
    """Raise a ValueError that says why the review of a run does not pass."""
    for key, value in (slot | want).items():
        if review[key] != value:
            raise ValueError(f"{key} is {review[key]!r}, want {value!r}")
    driven = json.loads((root / slot["slot"] / "slot.json").read_text(encoding="utf-8"))
    if driven != {key: slot[key] for key in DRIVEN}:
        raise ValueError(f"slot.json has {driven!r}, which is not the plan's")
    if not (review["reviewer"] or "").strip():
        raise ValueError("no reviewer")
    for name, labels in LABELS.items():
        digest, lines = read_log(root / slot["slot"] / name)
        log = review["logs"][name]
        if log["sha256"] != digest:
            raise ValueError(f"{name} changed after the review")
        if len(log["lines"]) != lines:
            raise ValueError(f"{name} has {lines} lines, {len(log['lines'])} reviewed")
        for n, label in enumerate(log["lines"], 1):
            if label not in labels:
                raise ValueError(f"{name} line {n} is {label!r}")
        if name != "observer.log" and not {"current", "refused"} & set(log["lines"]):
            raise ValueError(f"{name} has no command")
    observer = review["logs"]["observer.log"]["lines"]
    at = [review["observed"][fact] for fact in slot["facts"]]
    for fact, line in zip(slot["facts"], at):
        if type(line) is not int or not 1 <= line <= len(observer) or observer[line - 1] != "fact":
            raise ValueError(f"{fact} has no line of observer.log")
    if len(set(at)) < len(at):
        raise ValueError("two facts have the same line")
    ordered = [line for fact, line in zip(slot["facts"], at) if slot["sequence"] in ORDERED or fact in CALL]
    if ordered != sorted(ordered):
        raise ValueError("the facts are out of order")
    if slot["sequence"] == 9:
        times = [review["call_ns"][key] for key in CALL]
        if any(type(time) is not int for time in times):
            raise ValueError(f"call_ns has {times}, want integers")
        up, started, ended, down = times
        if not up < started < ended < down:
            raise ValueError("no call was up during the whole reload")


def holders(root, slots):
    """For the SHA-256 of each log in root, the slots that have it, once for each of their logs."""
    found = {}
    for slot in slots:
        for path in (root / slot["slot"] / name for name in LABELS):
            try:
                digest = sha256(path.read_bytes())
            except OSError:
                continue  # check reports it
            found.setdefault(digest, []).append(slot["slot"])
    return found


def audit(root, slots, reviews, want, kamailio):
    """The runs that pass, by sequence, and why the others do not."""
    passed, problems, held = dict.fromkeys(FACTS, 0), {}, holders(root, slots)
    for slot in slots:
        name = slot["slot"]
        try:
            if name not in reviews:
                raise ValueError("no review")
            review = reviews[name]
            fixed = {"kamailio_sha256": kamailio} if slot["sequence"] == 10 else {}
            if fixed and not kamailio:
                raise ValueError("no Kamailio with both fixes named")
            check(root, slot, review, want | fixed)
            for log in review["logs"].values():
                others = held[log["sha256"]].copy()
                others.remove(name)
                if others:
                    raise ValueError(f"has a log of {', '.join(others)}")
            passed[slot["sequence"]] += 1
        except (AttributeError, KeyError, OSError, TypeError, ValueError) as e:
            problems[name] = f"{type(e).__name__}: {e}"
    return {"passed": passed, "problems": problems}


def read_reviews(path, slots):
    reviews = {}
    for line in path.read_text(encoding="utf-8").splitlines():
        review = json.loads(line)
        name = review["slot"]
        if name in reviews or name not in {slot["slot"] for slot in slots}:
            raise ValueError(f"{name} is reviewed twice or not in the plan")
        reviews[name] = review
    return reviews


def count(text):
    n = int(text)
    if n < 100:
        raise argparse.ArgumentTypeError("each sequence has to pass at least 100 times")
    return n


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    commands = cli.add_subparsers(required=True, dest="command")
    for command, what in (("plan", "print the runs in order"), ("template", "print an empty review of each run in ROOT"),
                          ("audit", "check ROOT/reviews.jsonl")):
        sub = commands.add_parser(command, help=what)
        sub.add_argument("--seed", type=int, required=True)
        sub.add_argument("--rounds", type=count, default=100)
        if command != "plan":
            sub.add_argument("root", type=Path)
    sub.add_argument("--lab", required=True, help="the lab build")
    sub.add_argument("--commit", required=True, help="the full commit ID that ran")
    sub.add_argument("--kamailio-sha256", help="the kamailio binary that has both fixes")
    args = cli.parse_args()
    slots = plan(args.seed, args.rounds)
    if args.command == "plan":
        print(json.dumps(slots, indent=2))
        return 0
    no_other_runs(args.root, slots)
    if args.command == "template":
        for slot in slots:
            if (args.root / slot["slot"]).is_dir():
                print(json.dumps(template(args.root, slot)))
        return 0
    if not re.fullmatch("[0-9a-f]{64}", args.commit):
        raise ValueError("--commit is not a full commit ID")
    out = audit(args.root, slots, read_reviews(args.root / "reviews.jsonl", slots),
                {"lab": args.lab, "commit": args.commit, "result": "passed"}, args.kamailio_sha256)
    print(json.dumps(out, indent=2))
    return 1 if out["problems"] else 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (KeyError, OSError, TypeError, ValueError) as e:
        sys.exit(f"study.py: {e}")
