#!/usr/bin/env bash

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

# Usage: hack/release/core-cases.sh TAG
#
# Lists as Markdown the core cases of docs/acceptance.md whose verdict is not
# PASS, and apart from them such cases with "No (safety checks)" in the column
# Core. A core case in the list fails a release vX.Y.Z but not a candidate
# vX.Y.Z-rc.N. A table that cannot be read, or is cut in two, fails both, and
# so does a row that starts with a case number outside the case table.

set -o errexit -o nounset -o pipefail

if (($# != 1)); then
  echo "usage: $0 TAG" >&2
  exit 2
fi
awk -F '|' -v tag="$1" '
  function trim(s) { gsub(/^ +| +$/, "", s); return s }
  function fail(why) { print "::error::docs/acceptance.md: " why >"/dev/stderr"; failed = 1; exit 1 }
  /<[Tt]([Aa][Bb][Ll][Ee]|[Rr]|[Dd]|[Hh])|\\\|/ { fail("line " NR " has an HTML table or an escaped |") }
  /^ *\| *\[?[A-Z]+[0-9]/ { numbers++ }
  !/^ *\|/ && /\|/ { fail("line " NR " has a | but does not start with one") }
  table && !/^ *\|/ && /[^ \t]/ { fail("line " NR " cuts a table") }
  !/^ *\|/ { table = 0; next }
  !table {
    if (cases) fail("a table or the rest of one at line " NR ", below the case table")
    table = 1
    split("", col)
    for (i = 2; i < NF; i++) {
      if (trim($i) in col) fail("line " NR " has the column " trim($i) " twice")
      col[trim($i)] = i
    }
    cases = ("Case" in col) && ("Core" in col) && ("Verdict" in col)
    if (!cases && !(NF == 4 && "Verdict" in col && "Meaning" in col))
      fail("the table at line " NR " lacks the column Case, Core or Verdict and is not the one of Verdict and Meaning")
    n = NF
    next
  }
  !cases || /^ *\|[-|: ]+$/ { next }
  NF != n { fail("line " NR " has " NF - 2 " cells, not " n - 2) }
  {
    core = trim($col["Core"])
    verdict = trim($col["Verdict"])
    id = trim($col["Case"])
    gsub(/^\[|\].*/, "", id)
    if (id in seen) fail("case " id " has two rows")
    seen[id] = 1
    read++
    if (core == "Yes") {
      total++
      if (verdict != "PASS") { open++; rows = rows "| " id " | " verdict " |\n" }
    } else if (core == "No (safety checks)") {
      if (verdict != "PASS") safety = safety "- " id ": " verdict "\n"
    } else if (core != "No") {
      fail("case " id " has \"" core "\" in the column Core")
    }
  }
  END {
    if (failed) exit 1
    if (numbers != read) fail("cases in the case table: " read + 0 ", rows that start with a case number: " numbers + 0)
    if (!total) fail("no core case in a table with the columns Case, Core and Verdict")
    printf "### Core acceptance cases at %s\n\n%d of %d are not PASS.\n", tag, open, total
    if (open) printf "\n| Case | Verdict |\n|---|---|\n%s", rows
    if (safety) printf "\nCases with safety checks that are not PASS, which do not stop a release:\n\n%s", safety
    if (open && tag !~ /-rc\.[0-9]+$/) fail(open " core cases are not PASS, so " tag " is not released")
  }
' docs/acceptance.md
