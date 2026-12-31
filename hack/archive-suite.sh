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

# Usage: hack/archive-suite.sh DIR HOST
#
# Archives the G0 suite in DIR on the lab host HOST, over ssh, or on this
# host when HOST is -, as for a G0b suite on the lab host: each run
# directory to ~/dra-voip-evidence/G0/RUN-ID/, suite.json and
# SHA256SUMS to ~/dra-voip-evidence/G0/index/ENV/SUITE-ID.json and
# SUITE-ID.SHA256SUMS, and each file of the suite's own that SHA256SUMS
# lists, such as robustness.txt, to index/ENV/SUITE-ID.NAME. It refuses
# a suite of an oracle that is not approved, a suite with a run not yet
# captured or analyzed, a file that SHA256SUMS lists with another hash or
# does not list, and a path HOST has already; it overwrites nothing. HOST
# then checks every file against SHA256SUMS before the index's
# SUITE-ID.json marks the suite archived.

set -o errexit -o nounset -o pipefail

[[ $# == 2 ]] || { echo "usage: $0 DIR HOST" >&2; exit 2; }
dir=$1 host=$2 where=$2
[[ $host != - ]] || where="this host"

fail() { echo "archive-suite: $*" >&2; exit 1; }

# on runs the shell command $1 on HOST, with this script's stdin.
on() {
  if [[ $host == - ]]; then
    bash -c "$1"
  else
    # shellcheck disable=SC2029 # the callers expand the names on purpose
    ssh "$host" "$1"
  fi
}

suite=$dir/suite.json
jq -e '.unapproved != true' "$suite" >/dev/null || fail "$suite: the oracle is not approved"
jq -e 'all(.runs[]; .runID != null and .result != null)' "$suite" >/dev/null ||
  fail "$suite: a run is not captured or not analyzed yet"
id=$(jq -r .suiteID "$suite")
env=$(jq -r .environment "$suite")
mapfile -t runs < <(jq -r '.runs[].runID' "$suite")
form='^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{4}$'
for n in "$id" "${runs[@]}"; do
  [[ $n =~ $form ]] || fail "$suite: $n is not a run or suite ID"
done
[[ $env =~ ^g0a-(podman|docker)$|^g0b$ ]] || fail "$suite: $env is not a G0 environment"
# sha256sum starts the line of a name with a backslash or a line break with
# a backslash and escapes the name, which the reads below would take wrong.
# Refused first: uutils sha256sum 0.10.0 cannot check such a line.
esc=$(grep -s -m 1 '^[\]' "$dir/SHA256SUMS" || true)
[[ -z $esc ]] || fail "$dir: SHA256SUMS escapes the name ${esc:67}"
(cd "$dir" && sha256sum --check --quiet --strict SHA256SUMS) || fail "$dir: a file does not match SHA256SUMS"
# Only listed files are archived: anything else in a run directory, a
# file added after the analysis or a link, is refused.
declare -A listed
# The check above passed, so a name starts after the hash and two
# characters; read alone would trim its spaces.
while IFS= read -r l; do listed[${l:66}]=1; done <"$dir/SHA256SUMS"
while IFS= read -r -d '' f; do
  [[ -n ${listed[$f]-} ]] || fail "$dir: $f is not listed in SHA256SUMS"
done < <(cd "$dir" && find "${runs[@]}" -mindepth 1 ! -type d -print0)
mapfile -t tops < <(for f in "${!listed[@]}"; do [[ $f == */* ]] || echo "$f"; done)
for f in "${tops[@]}"; do
  # SUITE-ID.json is the index's mark of an archived suite.
  [[ $f =~ ^[a-z0-9][a-z0-9.-]*$ && $f != suite.json && $f != json && ! -L $dir/$f ]] ||
    fail "$dir: $f is not a suite file to archive"
done

index=index/$env
on "cd ~ && mkdir -p dra-voip-evidence/G0/$index && cd dra-voip-evidence/G0 &&
  for p in ${runs[*]} ${tops[*]/#/$index/$id.} $index/$id.json $index/$id.SHA256SUMS $index/$id.SHA256SUMS.part; do
    if [ -e \"\$p\" ]; then echo \"\$p is archived already\" >&2; exit 1; fi
  done" || fail "$where has part of suite $id already"
(cd "$dir" && find "${runs[@]}" -mindepth 1 ! -type d -print0) |
  tar -C "$dir" --null --no-recursion -T - -cf - |
  on 'tar -C ~/dra-voip-evidence/G0 --keep-old-files -xf -'
for f in "${tops[@]}"; do
  on "cat > ~/dra-voip-evidence/G0/$index/$id.$f" <"$dir/$f"
done
on "cat > ~/dra-voip-evidence/G0/$index/$id.SHA256SUMS.part" <"$dir/SHA256SUMS"
# The check reads SHA256SUMS with the suite's own files at their index
# names, and the copy of SHA256SUMS itself. suite.json in the index marks
# the suite archived, so it goes last.
{
  sed -E "s#^([0-9a-f]{64})  ([^/]+)\$#\1  $index/$id.\2#" "$dir/SHA256SUMS"
  echo "$(sha256sum <"$dir/SHA256SUMS" | cut -d' ' -f1)  $index/$id.SHA256SUMS.part"
} | on "cd ~/dra-voip-evidence/G0 && sha256sum --check --quiet --strict - &&
  mv $index/$id.SHA256SUMS.part $index/$id.SHA256SUMS" || fail "$where: a file does not match SHA256SUMS"
on "cat > ~/dra-voip-evidence/G0/$index/$id.json" <"$suite"
echo "archived suite $id on $where"
