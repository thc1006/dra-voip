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

"""Print when the API server, the nodes, the Pod and SIPp came back in an M07 api-sigkill run."""
import argparse
import datetime as dt
import json
from pathlib import Path
import re
import sys

NS = 1_000_000_000
EPOCH = dt.datetime(1970, 1, 1, tzinfo=dt.timezone.utc)
MARKS = ("api-down", "kill", "sigkill", "api-up", "ready", "listed")


def require(ok, reason):
    if not ok:
        raise ValueError(reason)


def epoch(value):
    """Nanoseconds of a Unix time in decimal seconds, without a float's rounding."""
    m = re.fullmatch(r"([0-9]{1,11})(?:\.([0-9]{1,9}))?", str(value))
    require(m, f"bad Unix time {value!r}")
    return int(m[1]) * NS + int((m[2] or "").ljust(9, "0"))


def instant(value):
    """Nanoseconds of a time as Go writes it in JSON."""
    m = re.fullmatch(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?(Z|[+-]\d\d:\d\d)", value)
    require(m, f"bad time {value!r}")
    whole = dt.datetime.fromisoformat(m[1] + m[3].replace("Z", "+00:00")) - EPOCH
    return (whole.days * 86400 + whole.seconds) * NS + int((m[2] or "").ljust(9, "0"))


def marks(raw):
    require(raw.endswith("\n"), "marks.tsv is cut")
    rows = [line.split("\t") for line in raw.splitlines()]
    require(len(rows) >= 4 and [r[0] for r in rows] == list(MARKS[:len(rows)]),
            "marks.tsv is not of an api-sigkill run")
    at = {name: epoch(value) for name, value in rows}
    require(list(at.values()) == sorted(at.values()), "marks.tsv is out of order")
    return at


def change(raw, up):
    """When g0run apiserver moved the manifest, and when it saw the effect."""
    start, end, seen = (instant(json.loads(raw)[k]) - up for k in ("moveStart", "moveEnd", "seen"))
    require(start <= end <= seen, "the manifest's move is out of order")
    return {"move_ns": [start, end], "seen_ns": seen}


def service(raw, at, gaps):
    """The reads of /readyz at the Service address, from Kamailio's node."""
    require(raw.endswith("\n"), "readyz.tsv is cut")
    up, reads, before = at["api-up"], [], None
    for line in raw.splitlines():
        start, end, rc, code = line.split("\t")
        start, end = epoch(start), epoch(end)
        require(start <= end and (not reads or reads[-1]["read_ns"][1] <= start - up),
                "the reads of readyz.tsv overlap")
        read = {"read_ns": [start - up, end - up], "rc": int(rc), "http": code}
        if end <= at["api-down"]:
            before = read
        else:
            require(start >= up, "a read of readyz.tsv began while the API server was down")
            reads.append(read)
    if not before or before["rc"] or before["http"] != "200":
        gaps.append("no 200 at the Service address before the stop")
    ok = next((r["read_ns"] for r in reads if r["rc"] == 0 and r["http"] == "200"), None)
    if not ok:
        gaps.append("no 200 at the Service address after the start")
    return {"first_200_ns": ok, "reads": reads}


def pod(raw):
    item, = json.loads(raw)["items"]
    return {"uid": item["metadata"]["uid"], "node": item["spec"]["nodeName"]}


def analyze(root):
    gaps, errors = [], []

    def read(name, parse):
        """Parse a file of the run. One that is bad or not there leaves the others."""
        try:
            return parse((root / name).read_text(encoding="utf-8"))
        except FileNotFoundError:
            gaps.append(f"no {name}")
        except (ValueError, KeyError, TypeError) as e:
            errors.append(f"{name}: {e}")
        return None

    at = marks((root / "marks.tsv").read_text(encoding="utf-8"))
    up = at["api-up"]
    if "ready" not in at:
        gaps.append("the Pod was not seen Ready")
    out = {
        "api_up": up,
        "marks_ns": {name: t - up for name, t in at.items()},
        "api_stop": read("api-stop.json", lambda raw: change(raw, up)),
        "api_start": read("api-start.json", lambda raw: change(raw, up)),
        "service": read("readyz.tsv", lambda raw: service(raw, at, gaps)),
        "pod_before": read("kamailio-before.json", pod),
        "pod_after": read("kamailio-after.json", pod),
    }
    if out["pod_before"] != out["pod_after"]:
        gaps.append("the Pod or its node is another after the kill")
    return out | {"gaps": gaps, "errors": errors}


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("directory", type=Path, help="the run's api-sigkill directory")
    try:
        out = analyze(cli.parse_args().directory)
    except (ValueError, OSError) as e:
        sys.exit(f"timeline.py: {e}")
    print(json.dumps(out, indent=2))
    return 1 if out["errors"] else 0


if __name__ == "__main__":
    sys.exit(main())
