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

# Usage: KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/q03lab.sh OUT_DIR 3<LAB_LOCK
#
# Q03 on the lab, the gaps that VAD leaves (#2945), on the G2 path that
# hack/lab/g3.sh installed: ua-a calls ua-b for 120 s through relay-1 on
# worker-a, both with VAD on, and their tone stops after 2 s. OUT_DIR
# gets the call in call, and in gaps.json what go run
# ./test/e2e/g3/cmd/judge Q03 OUT_DIR reads: the longest gaps between each
# UA's packets to relay-1.

set -o errexit -o nounset -o pipefail

out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/../../../hack/lab/lib.sh"

pair=
# shellcheck disable=SC2329 # the trap calls it
finish() { [[ -z $pair ]] || { kill -TERM "$pair" && wait "$pair"; } 2>/dev/null || true; }
trap finish EXIT

g2_relay voip-ns1 relay-1 worker-a
log "the call"
g2_pair -talk 2s -duration 120s -hold 130s
wait "$pair"
pair=
"$stage/bin/g0run" send-gaps -dir "$out/call" -g2 "$out" >"$out/gaps.json"
log "done"
