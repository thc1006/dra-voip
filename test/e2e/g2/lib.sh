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

# The functions of the kind job's G2 cases, after those of
# hack/demo/demo.sh, which this file sources with the caller's arguments
# unless demo.sh itself sources this file.

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
# shellcheck source=hack/demo/demo.sh
declare -F cluster_up >/dev/null || source "$root/hack/demo/demo.sh"

bin=$root/_output/bin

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

# set_times writes to OUT_DIR/set-times.txt how many seconds after the
# first set's creation each was created and read back.
set_times() {
  "${kubectl[@]}" get setauthorities -o json |
    jq -r '(.items | map(.metadata.creationTimestamp | fromdate) | min) as $t | .items[] |
      "\(.metadata.name) created \((.metadata.creationTimestamp | fromdate) - $t) read back \((.status.time | fromdate) - $t)"' >"$out/set-times.txt"
  step "the last of $(wc -l <"$out/set-times.txt") sets read back after $(sort -n -k6 "$out/set-times.txt" | tail -n 1 | cut -d' ' -f6) s"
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

# draining UID: the relay of Claim UID UID drains.
draining() {
  relay_epoch "$1" | jq -e '.status.node.phase == "Draining"'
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

# plan COMMAND [ARG...] runs dra-voip-plan, which the caller has built in
# bin, and adds what it prints to OUT_DIR/plan.txt.
plan() {
  "$bin/dra-voip-plan" "$@" -kubeconfig "$out/cluster/kubeconfig" | tee -a "$out/plan.txt"
}

# freed NODE BLOCK: after dra-voip-node on NODE last moved BLOCK to
# Draining, it moved it from Cooling to Available.
freed() {
  local pod
  pod=$("${kubectl[@]}" get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node \
    --field-selector "spec.nodeName=$1" -o name)
  "${kubectl[@]}" logs -n dra-voip-system "$pod" --all-containers | sed -n 's/^dravoip-event //p' |
    jq -e -s --arg b "$2" '[.[] | select(.kind == "block-state" and .data.block == $b) | .data] |
      (map(.to) | rindex("Draining")) as $d | $d != null and any(.[$d:][]; .from == "Cooling" and .to == "Available")'
}

# journal NODE UID FILE copies the gate journal of Claim UID UID on NODE to
# OUT_DIR/FILE, its zero blocks as holes; a failed read leaves no FILE.
journal() {
  rm -f "$out/$3"
  "$runtime" exec "$1" cat "/var/lib/dra-voip/journal/$2/ng.journal" |
    dd of="$out/$3.part" bs=64K iflag=fullblock conv=sparse status=none || { rm -f "$out/$3.part"; return 1; }
  mv "$out/$3.part" "$out/$3"
}

# other_journals POD saves the gate journal of each relay but POD to
# OUT_DIR/ng-RELAY.journal.
other_journals() {
  local r n p uid
  for r in "${relays[@]}"; do
    read -r n p <<<"$r"
    [[ $p != "$1" ]] || continue
    uid=$(claim "$n" "$p" | jq -r .metadata.uid)
    journal "$(relay_epoch "$uid" | jq -r .spec.node)" "$uid" "ng-$p.journal"
  done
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

# last_look: a run that stops early leaves its logs too, once it has a
# cluster. The image tags were only for the load.
last_look() {
  # A call stopped early removes its UAs before the cluster goes.
  if ((${#placing[@]})); then
    kill "${placing[@]}" 2>/dev/null || true
    wait "${placing[@]}" || true
  fi
  [[ -n ${collected:-} || -z ${created:-} ]] || evidence
  if ((${#tagged[@]})); then "$runtime" rmi "${tagged[@]}" || true; fi
}

# fresh_neighbors CALL HOST... makes every node forget the addresses of
# the subnet's HOSTs, the UAs of CALL, so that none sends to the MAC of a
# UA container of a call before; what each node had goes to OUT_DIR/summary.
fresh_neighbors() {
  local c h
  for c in "$name-control-plane" "$worker" "$worker2"; do
    "$runtime" exec "$c" ip neigh show >"$out/summary/neigh-$c-$1.txt"
    for h in "${@:2}"; do
      "$runtime" exec "$c" ip neigh flush to "${subnet%.*}.$h"
    done
  done
}

# refused_psql fails unless the Kamailio Pod's PostgreSQL refuses psql
# from a second hostNetwork Pod on its node, where 127.0.0.1 is the
# node's loopback. It runs as postgres: the chart admits no Pod in
# kamailio without a user.
refused_psql() {
  local node
  node=$("${kubectl[@]}" get pods -n kamailio -l app.kubernetes.io/name=kamailio -o jsonpath='{.items[0].spec.nodeName}')
  "${kubectl[@]}" run psql -n kamailio --restart=Never --image="${g2digests[2]}" \
    --overrides="$(jq -nc --arg n "$node" '{spec: {hostNetwork: true, nodeName: $n, securityContext: {runAsUser: 70}}}')" \
    --command -- psql -h 127.0.0.1 -p 5432 -U kamailio -d kamailio -Atc 'SELECT count(*) FROM rtpengine'
  "${kubectl[@]}" wait -n kamailio --for=jsonpath='{.status.phase}'=Failed pod/psql --timeout=120s || true
  "${kubectl[@]}" logs -n kamailio psql >"$out/summary/psql.log" 2>&1 || true
  grep -q 'Connection refused' "$out/summary/psql.log" ||
    fail "psql from another hostNetwork Pod on $node was not refused: $(head -c 300 "$out/summary/psql.log")"
  "${kubectl[@]}" delete pod -n kamailio psql --wait=false
}

# g2_up UAS [HELM_ARG...] makes the cluster of the path case, from the
# node image to Ready relays on both workers, with the first UAS of G0a's
# UAs on Kamailio's address list and HELM_ARGs added to the chart's. Each
# worker gets g2_blocks blocks, 2 unless set, g2_media_ports ports wide
# when set (with DEMO_SEED); with g2_relays=1 only relay-1 starts, on
# worker-a. g2_extra_uas, LAST_OCTET:PORT words, adds more UAs to the list.
# With g2_kamailio_node Kamailio runs on that worker, not the control plane
# node, relay-1 on the other one, also with g2_relays=1, and relay-2 beside
# Kamailio. With g2_relay_faults=1 the relays run the faults image, which
# gatefault-image.sh builds. With a DEMO_SEED, OUT_DIR/record/run.json gets
# it with the blocks that it drew.
g2_up() {
  local count=${g2_blocks:-2} media_ports=${g2_media_ports:-} extra=() u at=() first=$worker second=$worker2
  local kamailio_node=${g2_kamailio_node:-$name-control-plane} faults
  tagged=() relays=() placing=()
  case $kamailio_node in
    "$name-control-plane" | "$worker" | "$worker2") ;;
    *) fail "g2_kamailio_node $kamailio_node is not one of $name-control-plane, $worker and $worker2" ;;
  esac
  # An earlier run in OUT_DIR may have left it.
  rm -f "$out/record/run.json"
  cluster_up "$count"
  # Without a seed the inventory is the fixed one.
  [[ ${DEMO_SEED:-0} == 0 ]] || path run-json -case "$(basename "$0" .sh)" -seed "$DEMO_SEED" -commit "$head" "$out"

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

  if [[ -n ${g2_relay_faults:-} ]]; then
    faults=$("$root/test/e2e/g2/gatefault-image.sh" "$(jq -r .image "$root/_output/images/voip-relay.json")" "$out/image-build")
    faults=$("$root/hack/kind/cluster.sh" load "$name" "$faults")
    at+=(--set "relay.image=$faults")
  fi

  if [[ $kamailio_node != "$name-control-plane" ]]; then
    at+=(--set 'kamailio.nodeSelector.node-role\.kubernetes\.io/control-plane=null'
      --set "kamailio.nodeSelector.kubernetes\.io/hostname=$kamailio_node")
    [[ $kamailio_node != "$worker" ]] || first=$worker2 second=$worker
  fi
  cp_ip=$("$runtime" inspect --format "{{(index .NetworkSettings.Networks \"$name\").IPAddress}}" "$kamailio_node")
  for u in ${g2_extra_uas:-}; do extra+=(-extra "$u"); done
  path ualist -subnet "$subnet" -kamailio "$cp_ip" -uas "$1" "${extra[@]}" >"$out/ua.list"
  manifests "$count" -sets >"$out/sets.yaml"
  "${kubectl[@]}" create namespace kamailio
  install_chart --set witness.source=kamailio --set relay.protocol=2 --set "images.executor=${g2digests[0]}" \
    --set "images.kamailio=${g2digests[1]}" --set "images.postgres=${g2digests[2]}" \
    --set "kamailio.listen=$cp_ip:5060" --set-file "kamailio.uaList=$out/ua.list" "${at[@]}" "${@:2}"

  step "Kamailio and its executor"
  "${kubectl[@]}" wait -n kamailio --for=condition=Ready pod -l app.kubernetes.io/name=kamailio --timeout=300s ||
    fail "the Kamailio Pod is not Ready"
  wait_for 240 "ControlTerm that the executor fenced to and opened" fenced

  step "PostgreSQL refuses a psql from another hostNetwork Pod on its node"
  refused_psql

  step "the sets, then the blocks"
  "${kubectl[@]}" apply -f "$out/sets.yaml"
  wait_for 120 "read-back of every set from Kamailio" acked
  set_times
  blocks

  step "the relays"
  add_relay "$ns" relay-1 "$first"
  relays=("$ns relay-1")
  if [[ ${g2_relays:-2} != 1 ]]; then
    add_relay "$ns2" relay-2 "$second"
    relays+=("$ns2 relay-2")
  fi
  for r in "${relays[@]}"; do
    read -r n p <<<"$r"
    "${kubectl[@]}" wait -n "$n" --for=condition=Ready "pod/$p" --timeout=300s || fail "$p is not Ready"
    wait_for 120 "candidate set of $p in Kamailio" candidate "$(claim "$n" "$p" | jq -r .metadata.uid)"
  done
  "${kubectl[@]}" get endpointownerships -o json >"$out/endpointownerships.json"
}
