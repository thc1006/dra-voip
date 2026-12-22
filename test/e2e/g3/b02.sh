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

# Usage: test/e2e/g3/b02.sh OUT_DIR
#
# The DRA arm of B02 (#2952) on kind, without calls: relay-1 and relay-2
# hold two of the first worker's three blocks, then relay-3 is added. The
# watches of the namespace's Relays, Pods and claims go to OUT_DIR as
# F02's do, and OUT_DIR/expansion.json gets when they saw each step of
# adding relay-3. The cluster and its steps are those of
# hack/demo/demo.sh; DRAVOIP_DEMO_CLUSTER names it, dravoip-g1-g3-b02 by
# default.
set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g3-b02}
# shellcheck source=hack/demo/demo.sh
source "$root/hack/demo/demo.sh"
# shellcheck source=test/e2e/g3/f02lib.sh
source "$root/test/e2e/g3/f02lib.sh"

# last_look stops the watches when the run fails.
# shellcheck disable=SC2329 # demo.sh's exit trap calls it
last_look() { f02_unwatch; }

# expansion stops the watches, writes OUT_DIR/expansion.json, and fails
# unless the watches ran until then and it has every step of relay-3.
expansion() {
  f02_unwatch
  (cd "$root" && go run ./test/e2e/g3/cmd/expansion "$out" relay-3) >"$out/expansion.json"
  f02_expanded accepted allocated ready
}

# A script that sources this file gets the functions above and no run.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

up 3
blocks
f02_timed "$out/relays-watch.json" relays -n "$ns"
f02_timed "$out/pods-watch.json" pods -n "$ns"
f02_timed "$out/claims-watch.json" resourceclaims -n "$ns"

step "relay-1 and relay-2"
for r in relay-1 relay-2; do
  add_relay "$ns" "$r" "$worker"
  "${kubectl[@]}" wait -n "$ns" --for=condition=Ready "pod/$r" --timeout=300s
done

step "relay-3"
add_relay "$ns" relay-3 "$worker"
"${kubectl[@]}" wait -n "$ns" --for=condition=Ready pod/relay-3 --timeout=300s
expansion
step "done"
