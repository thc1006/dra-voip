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

# Usage: test/e2e/g2/path.sh OUT_DIR
#
# The kind job's path case of docs/cases/g2.md, on the cluster that
# hack/demo/demo.sh makes, with its CONTAINER_RUNTIME and DEMO_KEEP.
# DRAVOIP_DEMO_CLUSTER names the cluster, dravoip-g1-g2-path by default,
# and DEMO_SEED is the seed of the inventory, the current time by default.
# The chart runs Kamailio, its PostgreSQL and the executor on the control
# plane node, from the chart's default images, which must be in the
# runtime's store and get a localhost/dra-voip name for the cluster.
# relay-1 runs on the first worker and relay-2 on the second, with
# protocol 2. ua-a calls ua-b through Kamailio for 20 s; then a RelayDrain
# drains the relay that carried the call. OUT_DIR gets what
# go run ./test/e2e/g2/cmd/path judge OUT_DIR reads, and in summary the
# logs of the cluster's parts, also when the run stops early.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g2-path}
DEMO_SEED=${DEMO_SEED:-$(date +%s)}
# shellcheck source=hack/demo/demo.sh
source "$root/hack/demo/demo.sh"

path() {
  (cd "$root" && go run ./test/e2e/g2/cmd/path "$@")
}

# fenced: voip-controller raised the ControlTerm, and the executor fenced
# to that term and opened Kamailio.
fenced() {
  "${kubectl[@]}" get controlterm kamailio-0 -o json |
    jq -e '.spec.term >= 1 and .status.fenceAck.term == .spec.term and .status.admission == "Open"'
}

# acked: Kamailio holds the last revision of every SetAuthority.
acked() {
  "${kubectl[@]}" get setauthorities -o json |
    jq -e '.items | length > 0 and all(.status.revision >= .spec.revision and .status.readBack == "Matched")'
}

# candidate UID: Kamailio holds a candidate set under Claim UID UID.
candidate() {
  "${kubectl[@]}" get setauthorities -o json | jq -e --arg c "$1" 'any(.items[];
    .spec.claimUID == $c and .spec.candidate and .status.revision >= .spec.revision and .status.readBack == "Matched")'
}

# relay_log NS POD saves the log of relay POD in OUT_DIR's summary.
relay_log() {
  "${kubectl[@]}" logs -n "$1" "$2" -c relay >"$out/summary/relay-$2.log"
}

# carried NS POD: RTPengine in relay POD confirmed a side's media.
carried() {
  relay_log "$1" "$2"
  grep -q 'Confirmed peer address' "$out/summary/relay-$2.log"
}

# relay_epoch UID prints the RelayEpoch of Claim UID UID.
relay_epoch() {
  "${kubectl[@]}" get relayepochs -o json | jq -e --arg c "$1" 'first(.items[] | select(.spec.claimUID == $c))'
}

relay_ended() {
  relay_epoch "$1" | jq -e '.status.node.phase == "Ended"'
}

# drain NS POD creates the RelayDrain of relay POD.
drain() {
  jq -n --arg ns "$1" --arg name "$2" \
    --arg uid "$("${kubectl[@]}" get -n "$1" pod "$2" -o jsonpath='{.metadata.uid}')" \
    --arg user "$("${kubectl[@]}" auth whoami -o jsonpath='{.status.userInfo.username}')" \
    '{apiVersion: "dra.voip/v1alpha1", kind: "RelayDrain", metadata: {name: "path"},
      spec: {target: {relay: {namespace: $ns, name: $name, uid: $uid}}, requester: $user}}' |
    "${kubectl[@]}" create -f -
}

# freed NODE BLOCK: dra-voip-node on NODE moved BLOCK to Draining and,
# after that, from Cooling to Available.
freed() {
  local pod
  pod=$("${kubectl[@]}" get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node \
    --field-selector "spec.nodeName=$1" -o name)
  "${kubectl[@]}" logs -n dra-voip-system "$pod" --all-containers | sed -n 's/^dravoip-event //p' |
    jq -e -s --arg b "$2" '[.[] | select(.kind == "block-state" and .data.block == $b) | .data] |
      (map(.to) | index("Draining")) as $d | $d != null and any(.[$d:][]; .from == "Cooling" and .to == "Available")'
}

# evidence writes the logs and objects that explain a run to OUT_DIR.
evidence() {
  collected=1
  node_logs
  # A relay drained after the call is gone; carried kept its log.
  local r n p
  for r in "${relays[@]}"; do
    read -r n p <<<"$r"
    [[ -s $out/summary/relay-$p.log ]] || relay_log "$n" "$p" || true
  done
  for c in kamailio executor postgres; do
    "${kubectl[@]}" logs -n kamailio deploy/kamailio -c "$c" >"$out/summary/kamailio-$c.log"
  done
  "${kubectl[@]}" logs -n dra-voip-system deploy/voip-controller >"$out/summary/voip-controller.log"
  for k in setauthorities controlterms relayepochs relaydrains blockquarantines; do
    "${kubectl[@]}" get "$k" -o json >"$out/$k.json"
  done
  "${kubectl[@]}" get pods -A -o wide >"$out/summary/pods.txt"
}

# last_look: a run that stops early leaves its logs too. The image tags
# were only for the load.
last_look() {
  [[ -n ${collected:-} ]] || evidence
  if ((${#tagged[@]})); then "$runtime" rmi "${tagged[@]}" || true; fi
}

tagged=() relays=()
cluster_up 2

step "the Kamailio images"
built voip-kamailio-executor
g2images=("$(jq -r .image "$root/_output/images/voip-kamailio-executor.json")")
for img in kamailio postgres; do
  ref=$(sed -n "s/^  $img: //p" "$root/deployments/helm/dra-voip/values.yaml")
  "$runtime" image inspect "$ref" >/dev/null 2>&1 || fail "image $ref is missing; run $runtime pull $ref"
  # cluster.sh loads only localhost/REPO:TAG.
  short=${ref%@*}
  "$runtime" tag "$ref" "localhost/dra-voip/${short##*/}"
  tagged+=("localhost/dra-voip/${short##*/}")
  g2images+=("localhost/dra-voip/${short##*/}")
done
"$root/hack/kind/cluster.sh" load "$name" "${g2images[@]}" >"$out/digests-g2.txt"
mapfile -t g2digests <"$out/digests-g2.txt"

cp_ip=$("$runtime" inspect --format "{{(index .NetworkSettings.Networks \"$name\").IPAddress}}" "$name-control-plane")
path ualist -subnet "$subnet" -kamailio "$cp_ip" >"$out/ua.list"
manifests 2 -sets >"$out/sets.yaml"
"${kubectl[@]}" create namespace kamailio
install_chart --set witness.source=kamailio --set relay.protocol=2 --set "images.executor=${g2digests[0]}" \
  --set "images.kamailio=${g2digests[1]}" --set "images.postgres=${g2digests[2]}" \
  --set "kamailio.listen=$cp_ip:5060" --set-file "kamailio.uaList=$out/ua.list"

step "Kamailio and its executor"
"${kubectl[@]}" wait -n kamailio --for=condition=Ready pod -l app.kubernetes.io/name=kamailio --timeout=300s ||
  fail "the Kamailio Pod is not Ready"
wait_for 240 "ControlTerm that the executor fenced to and opened" fenced

step "the sets, then the blocks"
"${kubectl[@]}" apply -f "$out/sets.yaml"
wait_for 120 "read-back of every set from Kamailio" acked
blocks

step "the relays"
add_relay "$ns" relay-1 "$worker"
add_relay "$ns2" relay-2 "$worker2"
relays=("$ns relay-1" "$ns2 relay-2")
for r in "${relays[@]}"; do
  read -r n p <<<"$r"
  "${kubectl[@]}" wait -n "$n" --for=condition=Ready "pod/$p" --timeout=300s || fail "$p is not Ready"
  wait_for 120 "candidate set of $p in Kamailio" candidate "$(claim "$n" "$p" | jq -r .metadata.uid)"
done
"${kubectl[@]}" get endpointownerships -o json >"$out/endpointownerships.json"

step "the call"
path call -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -out "$out/call"

step "the drain of the relay that carried the call"
relay=
for r in "${relays[@]}"; do
  read -r n p <<<"$r"
  if carried "$n" "$p"; then
    [[ -z $relay ]] || fail "both relays carried media of the one call"
    relay=$r
  fi
done
[[ -n $relay ]] || fail "no relay carried the call's media"
read -r n p <<<"$relay"
uid=$(claim "$n" "$p" | jq -r .metadata.uid)
"${kubectl[@]}" get relayepochs --watch --output-watch-events -o json >"$out/relayepochs-watch.json" &
watcher=("$!")
drain "$n" "$p"
wait_for 180 "Ended RelayEpoch of $p" relay_ended "$uid"
relay_epoch "$uid" >"$out/relayepoch.json"
node=$(jq -r .spec.node "$out/relayepoch.json")
# The block is cleaned and cooled for 30 s first.
wait_for 120 "Available block of $p again" freed "$node" "$(jq -r .spec.block "$out/relayepoch.json")"
# The watch may have ended by itself.
kill "${watcher[@]}" 2>/dev/null || true
watcher=()

step "the verdict"
"$runtime" exec "$node" cat "/var/lib/dra-voip/journal/$uid/ng.journal" >"$out/ng.journal"
evidence
path judge "$out" | tee "$out/verdict.txt"
step "done"
