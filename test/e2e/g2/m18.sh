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

# Usage: test/e2e/g2/m18.sh OUT_DIR
#
# M18's worker variant of docs/cases/g2.md, on kind or on the lab as
# workerdrv.sh picks. The worker access rules of nftrules -access go
# into table inet dravoip on relay-1's and relay-2's nodes for the run,
# and come out again on every way out. Each worker's table is listed
# before, once installed, after the tests and once removed. OUT_DIR gets
# what M18 in test/e2e/g2 reads.

set -o errexit -o nounset -o pipefail

# shellcheck source=test/e2e/g2/workerdrv.sh
source "$(dirname "${BASH_SOURCE[0]}")/workerdrv.sh"

# nftrules runs the stage's build on the lab, the source on kind.
nftrules() {
  if [[ -n ${STAGE:-} ]]; then
    "$STAGE/bin/nftrules" "$@"
  else
    (cd "$here/../../.." && go run ./hack/kind/nftrules "$@")
  fi
}

# list NODE WHEN keeps NODE's table in nft-NODE-WHEN.json.
list() { node_sh "$1" "nft -j list table inet dravoip" >"$out/nft-$1-$2.json"; }

# load NODE FILE [ARG...] gives nft on NODE the batch FILE with ARGs.
load() {
  node_sh "$1" "nft ${*:3} -f - <<'BATCH'
$(cat "$out/$2")
BATCH"
}

unload() { load "$1" "remove-$1.batch" && list "$1" removed; }

drv_up
step "Kamailio and the workers"
kc get deployment -n kamailio kamailio -o json >"$out/kamailio.json"
listen=$(jq -r '.spec.template.spec.containers[] | select(.name == "kamailio") | .args[] | select(startswith("udp:")) | ltrimstr("udp:")' \
  "$out/kamailio.json")
[[ $listen == *:* ]] || fail "no udp listen address in Kamailio's arguments"
kc get endpointownerships -o json | jq -c '.items[]' >"$out/endpointownerships.json"
workers=()
for r in voip-ns1/relay-1 voip-ns2/relay-2; do
  workers+=("$(kc get -n "${r%/*}" pod "${r#*/}" -o json | jq -r .spec.nodeName)")
done

step "the access rules on ${workers[*]}"
for w in "${workers[@]}"; do
  list "$w" before
  nftrules -node "$w" -access "${listen%:*}" <"$out/endpointownerships.json" >"$out/access-$w.batch"
  nftrules -node "$w" -remove <"$out/endpointownerships.json" >"$out/remove-$w.batch"
  at_exit "unload $w"
  load "$w" "access-$w.batch" -c
  load "$w" "access-$w.batch"
  list "$w" installed
done

step "what the rules left"
for w in "${workers[@]}"; do list "$w" tested; done
mkdir -p "$out/objects"
kc get blockquarantines -o json >"$out/objects/blockquarantines.json"
step "done"
