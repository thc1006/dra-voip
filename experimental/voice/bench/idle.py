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

"""Compute what suspending a worker after an idle time would have saved."""
import argparse
import csv
import json
from pathlib import Path

HEADER = "gap_id,gap_ms,suspend_ms,resume_ms,budget_ms,warm_rate,asleep_rate,snapshot_fee,restore_fee".split(",")


def evaluate(rows, thresholds, standby):
    if not rows or standby < 0 or not thresholds or any(t < 0 for t in thresholds):
        raise ValueError("need gaps, nonnegative campaign standby cost and thresholds")
    if len(set(thresholds)) != len(thresholds):
        raise ValueError("duplicate threshold")
    seen, values = set(), []
    for row in rows:
        if set(row) != set(HEADER) or not row["gap_id"].strip() or row["gap_id"] in seen:
            raise ValueError("invalid or repeated gap")
        seen.add(row["gap_id"])
        if any(not str(row[k]).isascii() or not str(row[k]).isdigit() for k in HEADER[1:]):
            raise ValueError("use nonnegative integer measurements")
        values.append([int(row[k]) for k in HEADER[1:]])
    result = []
    for t in thresholds:
        delta = -standby * 1000
        attempts = late = overlaps = positive = 0
        for gap, suspend, resume, budget, warm, asleep, snapshot, restore in values:
            if gap <= t:
                continue
            attempts += 1
            remaining = gap - t - suspend
            overlaps += int(remaining < 0)
            # A request that comes during the suspension waits for its end.
            delay = resume + max(-remaining, 0)
            late += int(delay >= budget)
            saved = max(remaining, 0) * (warm - asleep) - 1000 * (snapshot + restore)
            positive += int(saved > 0)
            delta += saved
        result.append(dict(threshold_ms=t, gaps=len(values), sleeps=attempts,
                           overlaps=overlaps, misses=late, positive_before_standby=positive,
                           net_saved_milli_nano=delta))
    return result


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("csv", type=Path)
    p.add_argument("--threshold-ms", type=int, nargs="+", required=True)
    p.add_argument("--standby", type=int, required=True, help="cost of the standby pool over all gaps, in nanocurrency")
    a = p.parse_args()
    with a.csv.open(encoding="utf-8", newline="") as f:
        reader = csv.DictReader(f, strict=True)
        if reader.fieldnames != HEADER:
            raise ValueError("unexpected header")
        results = evaluate(list(reader), a.threshold_ms, a.standby)
    print(json.dumps(dict(kind="hypothetical", rate_unit="nanocurrency/s",
                          cost_unit="1e-12 currency", results=results), indent=2))


if __name__ == "__main__":
    main()
