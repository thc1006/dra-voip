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

# Usage: hack/fetch-suite-artifacts.sh RUN_ID DIR
#
# Downloads every artifact of the baseline workflow run RUN_ID with gh
# into DIR, missing or empty, one directory per artifact, and checks
# each against the SHA256SUMS at its top. A listed file that is missing
# or has another hash fails the fetch, as does an artifact without
# SHA256SUMS. hack/archive-suite.sh then archives each directory.

set -o errexit -o nounset -o pipefail

[[ $# == 2 ]] || { echo "usage: $0 RUN_ID DIR" >&2; exit 2; }
run=$1 dir=$2

fail() { echo "fetch-suite-artifacts: $*" >&2; exit 1; }

[[ $run =~ ^[0-9]+$ ]] || fail "$run is not a run ID"
[[ ! -e $dir || -z $(ls -A "$dir") ]] || fail "$dir is not empty"
gh run download "$run" --dir "$dir" || fail "gh could not download the artifacts of run $run"

shopt -s nullglob
n=0
for a in "$dir"/*/; do
  [[ -f $a/SHA256SUMS ]] || fail "${a%/}: no SHA256SUMS"
  (cd "$a" && sha256sum --check --quiet --strict SHA256SUMS) ||
    fail "${a%/}: a file is missing or does not match SHA256SUMS"
  n=$((n + 1))
done
((n > 0)) || fail "run $run has no artifact"
echo "fetched $n artifacts of run $run into $dir"
