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

# Usage: KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/t01.sh OUT_DIR 3<LAB_LOCK
#
# T01, the trial of the G3 runner on the lab, on the G2 path that
# hack/lab/g3.sh installed: relay-1 is listed in voip-ns1 on worker-a and
# becomes a candidate. Then the stage's g0run places the oracle call of
# lab m01 over the G2 path, with the lab lock its caller holds on fd 3.
# OUT_DIR gets what go run ./test/e2e/g3/cmd/judge T01 OUT_DIR reads:
# the Pod as last read and the call's run in call/, or relay.exit when
# relay-1 never became a candidate and no call was placed.

set -o errexit -o nounset -o pipefail

out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/../../../hack/lab/lib.sh"

# Without a candidate relay-1 the call could not reach it: relay.exit
# tells the judge, which fails the run.
g2_relay voip-ns1 relay-1 worker-a || echo $? >"$out/relay.exit"
k get -n voip-ns1 pod relay-1 -o json >"$out/pod.json" || echo '{}' >"$out/pod.json"
[[ -e $out/relay.exit ]] || g2_call call 20s
