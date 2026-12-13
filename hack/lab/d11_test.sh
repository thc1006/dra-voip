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

# d11_test.sh checks what d11.sh refuses before it touches the lab.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
fails=0
# refused runs d11.sh with its arguments and wants exit status 2, the
# usage, and nothing made in OUT.
refused() {
  local rc=0
  LAB_STATE=$T/none "$root/hack/lab/d11.sh" "$@" >"$T/out" 2>&1 || rc=$?
  if ((rc != 2)) || ! grep -q '^usage: d11.sh ' "$T/out" || [[ -e $T/run ]]; then
    echo "FAIL: d11.sh $*: exit $rc, $(cat "$T/out")" >&2
    fails=$((fails + 1))
  fi
}
mkdir "$T/stage"
refused
refused starting "$T/stage"
refused starting "$T/stage" "$T/run" extra
refused restarting "$T/stage" "$T/run"
LAB_PURPOSE=robustness refused starting "$T/stage" "$T/run"
((fails == 0)) && echo "d11_test.sh: ok"
