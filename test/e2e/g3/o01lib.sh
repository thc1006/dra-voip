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

# The steps of O01, the procedures of docs/operations.md, sourced by its
# lab driver, o01lab.sh. The driver gives root, out, node (the node under
# maintenance), step and fail, the functions that lib steps call, and PATH
# and KUBECONFIG with dra-voip-plan, nftrules and the cluster.

# shellcheck disable=SC2154 # the driver sets them

mkdir -p "$out/guide"
operations=$(tr -s '[:space:]' ' ' <"$root/docs/operations.md")
# The words that stand in <> in the guide's commands.
declare -A words=()

# guide COMMAND runs COMMAND, which docs/operations.md has, in
# OUT_DIR/guide with its <words> replaced, prints what it prints and returns
# its status. commands.jsonl keeps it, and whether the guide has it.
guide() {
  local c=$1 w at rc=0 got line listed=false
  line=$(tr -s '[:space:]' ' ' <<<"$1")
  [[ $operations != *"${line% }"* ]] || listed=true
  for w in "${!words[@]}"; do c=${c//"<$w>"/"${words[$w]}"}; done
  at=$(date +%s.%N)
  got=$(cd "$out/guide" && bash -e -o pipefail -c "$c" 2>"$out/guide/stderr.txt") || rc=$?
  jq -cn --argjson at "$at" --argjson end "$(date +%s.%N)" --arg guide "$1" --arg command "$c" \
    --argjson listed "$listed" --argjson rc "$rc" --rawfile output <(printf %s "$got") --rawfile stderr "$out/guide/stderr.txt" \
    '{at: $at, end: $end, guide: $guide, command: $command, listed: $listed, rc: $rc, output: $output, stderr: $stderr}' >>"$out/commands.jsonl" || fail "no record of $c"
  [[ -z $got ]] || printf '%s\n' "$got"
  return "$rc"
}

mark() { printf '%s\t%s\n' "$1" "$(date +%s.%N)" >>"$out/marks.tsv"; }

# expect SECONDS WHAT COMMAND... waits up to SECONDS for COMMAND to
# succeed. If it does not, unmet.txt gets WHAT and the run stops.
expect() {
  local end=$((SECONDS + $1))
  until "${@:3}" >/dev/null; do
    if ((SECONDS >= end)); then
      echo "no $2 within $1 s" >>"$out/unmet.txt"
      fail "no $2 within $1 s"
    fi
    sleep "${O01_POLL:-3}"
  done
}
