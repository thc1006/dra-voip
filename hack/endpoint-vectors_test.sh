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

# Usage: hack/endpoint-vectors_test.sh
#
# Runs hack/endpoint-vectors.sh on copies of pkg/endpoint/testdata. Set
# VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script=$hack/endpoint-vectors.sh
testdata=$hack/../pkg/endpoint/testdata
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0

run() { # ARGS...
  rc=0
  "$script" "$@" >"$tmp/out" 2>"$tmp/err" || rc=$?
}
check() { # NAME COMMAND...
  local name=$1
  shift
  if "$@"; then
    passes=$((passes + 1))
    if [[ ${VERBOSE:-} == 1 ]]; then echo "PASS $name"; fi
  else
    fails=$((fails + 1))
    echo "FAIL $name (rc=$rc)"
    sed 's/^/    /' "$tmp/err"
  fi
}
copy() { # DIR: a fresh copy of the testdata in DIR
  rm -rf "$1"
  mkdir -p "$1"
  cp "$testdata/vectors.tsv" "$testdata/vectors.golden" "$1/"
}
sums() { sha256sum "$1"/*; }
unchanged() { [[ $(sums "$1") == "$2" ]]; }
has_err() { grep -qF "$1" "$tmp/err"; }

d=$tmp/ok
copy "$d"
before=$(sums "$d")
run -check "$d"
check "check passes on the committed files" [ "$rc" -eq 0 ]
check "check writes nothing" unchanged "$d" "$before"

# Block 1 of worker-a: printf '%s\n' of its nine lines piped to sha256sum.
d=$tmp/lab-a-1
mkdir -p "$d"
printf '%s\t' lab-a-1 lab 10.77.0.11 10.77.0.11 20000 20255 10.77.0.11 25001 26001 1 >"$d/vectors.tsv"
printf 'dra\n' >>"$d/vectors.tsv"
run "$d"
check "generate: exit 0" [ "$rc" -eq 0 ]
row=$(grep -v '^#' "$d/vectors.golden" || true)
one_row() { [[ -n $row && $(wc -l <<<"$row") -eq 1 ]]; }
check "generate: one row" one_row
check "generate: sha256 and name of lab-a-1" [ "$(cut -f1,3,4 <<<"$row")" == "$(printf 'lab-a-1\t0cb72c033ccec166614dd33608ee2e41454ef9ebcf0869413838d75823e368c0\tep-0cb72c033ccec166614dd336')" ]
bytes=$(cut -f2 <<<"$row")
check "generate: bytes of lab-a-1" [ "$bytes" == "$(printf '%s\n' dra-voip-block-v2 realm=lab localIP=10.77.0.11 advertisedIP=10.77.0.11 media=udp:20000-20255 gateIngress=udp:10.77.0.11:25001 relayBackend=tcp:127.0.0.1:26001 kamailioSetID=1 authority=dra | od -An -v -tx1 | tr -d ' \n')" ]

# A changed realm, media range end or authority fails the check.
for field in 2 6 11; do
  d=$tmp/field-$field
  copy "$d"
  awk -F'\t' -v OFS='\t' -v f="$field" '!/^#/ && !done { $f = $f "1"; done = 1 } { print }' \
    "$testdata/vectors.tsv" >"$d/vectors.tsv"
  before=$(sums "$d")
  run -check "$d"
  check "field $field changed: check fails" [ "$rc" -eq 1 ]
  check "field $field changed: names the golden file" has_err "vectors.golden is out of date"
  check "field $field changed: check writes nothing" unchanged "$d" "$before"
  run "$d"
  run -check "$d"
  check "field $field changed: check passes after regenerating" [ "$rc" -eq 0 ]
done

d=$tmp/golden-edited
copy "$d"
sed -i '$ s/$/0/' "$d/vectors.golden"
run -check "$d"
check "golden edited: check fails" [ "$rc" -eq 1 ]

# The line a row appended to the committed tsv gets.
appended="line $(($(wc -l <"$testdata/vectors.tsv") + 1))"

d=$tmp/short
copy "$d"
printf 'short\tlab\n' >>"$d/vectors.tsv"
before=$(sums "$d")
run -check "$d"
check "short line: check fails" [ "$rc" -eq 1 ]
check "short line: names the line" has_err "$appended"
check "short line: writes nothing" unchanged "$d" "$before"
run "$d"
check "short line: generate fails" [ "$rc" -eq 1 ]
check "short line: generate writes nothing" unchanged "$d" "$before"

d=$tmp/empty-field
copy "$d"
printf 'empty\tlab\t10.77.0.11\t\t20000\t20255\t10.77.0.11\t25001\t26001\t1\tdra\n' >>"$d/vectors.tsv"
run -check "$d"
check "empty field: check fails" [ "$rc" -eq 1 ]
check "empty field: names the line" has_err "$appended"

d=$tmp/long
copy "$d"
printf 'long\tlab\t10.77.0.11\t10.77.0.11\t20000\t20255\t10.77.0.11\t25001\t26001\t1\tdra\tdra\n' >>"$d/vectors.tsv"
run -check "$d"
check "extra field: check fails" [ "$rc" -eq 1 ]
check "extra field: names the line" has_err "$appended"

run -check "$tmp/missing"
check "missing directory: fails" [ "$rc" -ne 0 ]
run -check a b
check "two directories: usage" [ "$rc" -eq 2 ]

echo "${0##*/}: $passes passed, $fails failed"
((fails == 0))
