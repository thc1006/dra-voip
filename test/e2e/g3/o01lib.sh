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
# maintenance), step, fail and wait_for, the functions that lib steps
# call, and PATH and KUBECONFIG with dra-voip-plan, nftrules and the
# cluster.

# shellcheck disable=SC2154 # the driver sets them

mkdir -p "$out/guide"
operations=$(tr -s '[:space:]' ' ' <"$root/docs/operations.md")
# The words that stand in <> in the guide's commands.
declare -A words=()

# guide COMMAND [RUN...] runs COMMAND, which docs/operations.md has, in
# OUT_DIR/guide with its <words> replaced, prints what it prints and returns
# its status. commands.jsonl keeps it, and whether the guide has it. RUN takes
# the command as its last argument, in place of the bash here.
guide() {
  local c=$1 w at rc=0 got line listed=false run=("${@:2}")
  ((${#run[@]})) || run=(bash -e -o pipefail -c)
  line=$(tr -s '[:space:]' ' ' <<<"$1")
  [[ $operations != *"${line% }"* ]] || listed=true
  for w in "${!words[@]}"; do c=${c//"<$w>"/"${words[$w]}"}; done
  at=$(date +%s.%N)
  got=$(cd "$out/guide" && "${run[@]}" "$c" 2>"$out/guide/stderr.txt") || rc=$?
  jq -cn --argjson at "$at" --argjson end "$(date +%s.%N)" --arg guide "$1" --arg command "$c" \
    --argjson listed "$listed" --argjson rc "$rc" --rawfile output <(printf %s "$got") --rawfile stderr "$out/guide/stderr.txt" \
    '{at: $at, end: $end, guide: $guide, command: $command, listed: $listed, rc: $rc, output: $output, stderr: $stderr}' >>"$out/commands.jsonl" || fail "no record of $c"
  [[ -z $got ]] || printf '%s\n' "$got"
  return "$rc"
}

# mark keeps when the run first got to $1.
mark() { grep -qs "^$1"$'\t' "$out/marks.tsv" || printf '%s\t%s\n' "$1" "$(date +%s.%N)" >>"$out/marks.tsv"; }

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

list_blocks=$(cat <<'EOF'
kubectl get resourceslices --field-selector spec.nodeName=<node> -o json |
  jq -r '.items[] | select(.spec.driver == "dra.voip") | .spec.devices[]? |
    [.name, ([.taints[]? | select(.key == "dra.voip/state") | .value][0] // "Available")] | @tsv'
EOF
)
list_quarantines=$(cat <<'EOF'
kubectl get blockquarantines -o json |
  jq -r '.items[] | select(.spec.node == "<node>") | [.spec.block, .spec.reason, .spec.blockState, .spec.observedAt] | @tsv'
EOF
)
list_relays=$(cat <<'EOF'
kubectl get pods -A --field-selector spec.nodeName=<node> -o json |
  jq -r '.items[] | select(any(.spec.resourceClaims[]?; .resourceClaimTemplateName == "relay-endpoint")) |
    "\(.metadata.namespace)/\(.metadata.name)"'
EOF
)
list_epochs=$(cat <<'EOF'
kubectl get relayepochs -o json |
  jq -r '.items[] | select(.spec.node == "<node>") | [.metadata.name, .status.node.phase] | @tsv'
EOF
)
list_drains=$(cat <<'EOF'
kubectl get relaydrains -o json |
  jq -r '.items[] | select(.spec.target.node == "<node>") | .metadata.name'
EOF
)
access_rules=$(cat <<'EOF'
kubectl get endpointownership <record> -o json |
  nftrules -node <node> -access <address> >access.nft
EOF
)
incarnation="kubectl get controlterm kamailio-0 -o jsonpath='{.status.fenceAck.incarnation}{\"\n\"}'"
list_terms=$(cat <<'EOF'
kubectl get controlterms -o json |
  jq -r '.items[] | [.metadata.name, .status.admission, .status.admissionReason] | @tsv'
EOF
)
list_distrusted=$(cat <<'EOF'
kubectl get relayepochs -o json |
  jq -r --arg now "<incarnation>" '.items[] |
    select((.status.kamailio.candidate or .status.kamailio.registered and .status.kamailio.token != $now) and
      (.status.node.phase | IN("Registrable", "Draining", "DrainComplete"))) |
    [.spec.node, .spec.block, .spec.setID, .status.node.phase] | @tsv'
EOF
)
# shellcheck disable=SC2034 # o01lab.sh uses it
host_values=$(cat <<'EOF'
ip -4 -o addr show
cat /proc/sys/net/ipv4/ip_local_port_range
cat /proc/sys/net/ipv4/ip_local_reserved_ports
cat /proc/sys/net/ipv4/ip_unprivileged_port_start
EOF
)
# inventory_node turns what host_values prints into the node's entry of an
# inventory. The lab sets no metrics port.
inventory_node() {
  jq -Rs 'def ports: split("\\s+|-"; null) | map(tonumber) | {first: .[0], last: .[-1]};
    rtrimstr("\n") | split("\n") | {
      addresses: [.[:-3][] | capture(" inet (?<ip>[0-9.]+)").ip | select(startswith("127.") | not)],
      ipLocalPortRange: (.[-3] | ports),
      ipLocalReservedPorts: [.[-2] | split(",")[] | ports],
      metrics: [],
      ipUnprivilegedPortStart: (.[-1] | tonumber)}'
}

# all_in LIST STATE... : the second field of each line that the command LIST
# prints is one of STATE, and there is a line.
all_in() {
  local got s
  got=$(guide "$1") && [[ -n $got ]] || return 1
  while IFS=$'\t' read -r _ s; do
    [[ " ${*:2} " == *" $s "* ]] || return 1
  done <<<"$got"
}
cordoned() { [[ $(guide "kubectl get node <node> -o jsonpath='{.spec.unschedulable}'") == true ]]; }
no_relays() { local got; got=$(guide "$list_relays") && [[ -z $got ]]; }
node_runs() {
  guide 'kubectl get pods -n dra-voip-system -o wide --field-selector spec.nodeName=<node>' |
    awk '$1 ~ /^dra-voip-node-/ && $2 == "1/1" && $3 == "Running" {n++} END {exit n != 1}'
}
# waits ARG... : the one Pod that kubectl get ARG... finds has no node, as the
# scheduler can place it on none.
waits() {
  kubectl get "$@" -o json | jq -e '(.items // [.]) | length == 1 and (.[0] | .spec.nodeName == null and
    any(.status.conditions[]?; .type == "PodScheduled" and .reason == "Unschedulable"))'
}
# opened OLD: Kamailio is open in another incarnation than OLD.
opened() {
  local now
  now=$(guide "$incarnation") && [[ -n $now && $now != "$1" && $(guide "$list_terms") == *$'\tOpen\t'*"$now"* ]]
}

# watch RESOURCE ARG... keeps the events of RESOURCE in RESOURCE-watch.jsonl
# until unwatch.
watch() {
  watched_file=$1-watch.jsonl
  # Not a pipe: $! must be kubectl's PID.
  kubectl get "$@" --watch --output-watch-events -o json > >(jq -c --unbuffered '{at: now, event: .}' >"$out/$watched_file" 3>&-) 3>&- &
  watcher=$!
}

# cordon_node, drain_relays, rest and uncordon_node are the steps 1, 2, 3
# and 5 of "Maintenance of a node with relays" for words[node].
cordon_node() {
  step "step 1, the cordon"
  mark cordon
  guide 'kubectl cordon <node>'
  expect 30 "unschedulable node" cordoned
}

# drain_relays [COMMAND...] runs COMMAND, if given, between the request and the
# wait for the relays' end.
drain_relays() {
  step "step 2, the drain of the relays"
  mark drain
  guide 'dra-voip-plan drain -node <node>'
  "$@"
  expect 400 "end of each relay on the node" all_in "$list_epochs" Ended Quarantined
}

# rest STATE... waits until the node has no relay Pod and its blocks are in
# the STATEs.
rest() {
  step "step 3, the blocks"
  expect 90 "node without a relay Pod" no_relays
  expect 300 "node whose blocks are only $*" all_in "$list_blocks" "$@"
}

uncordon_node() {
  local r
  step "step 5, the uncordon"
  expect 120 "running dra-voip-node on the node" node_runs
  expect 180 "node whose blocks are Available" all_in "$list_blocks" Available
  guide "$list_quarantines"
  kubectl get blockquarantines -o json >"$out/blockquarantines.json"
  for r in $(guide "$list_drains"); do
    words[request]=$r
    guide 'kubectl delete relaydrain <request>'
  done
  mark uncordon
  guide 'kubectl uncordon <node>'
}

# maintain follows "Maintenance of a node with relays" while a call goes
# through the node's relay: ask_waiting asks for relay-w, which only this
# node may run, call_end waits for the call, and maintenance, if the
# driver has one, does what the node was drained for.
maintain() {
  cordon_node
  watch pods -n voip-ns2
  ask_waiting
  expect 60 "relay-w that waits for the node" waits -n voip-ns2 pod relay-w
  drain_relays
  call_end
  rest Cooling Available Retired
  step "step 4, the maintenance"
  guide 'kubectl drain <node> --ignore-daemonsets'
  if declare -F maintenance >/dev/null; then maintenance; fi
  uncordon_node
}

# replaced: the watch has seen Kamailio's new Pod get a node.
replaced() {
  jq -es --slurpfile old "$out/kamailio-before.json" 'any(.[]; .event.object | .spec.nodeName != null and
    .metadata.uid != $old[0].items[0].metadata.uid)' "$out/pods-watch.jsonl"
}

# maintain_kamailio NODE OTHER follows the same procedure for NODE, which runs
# Kamailio's Pod, and for the relays of OTHER step 1 of "Replacing blocks after
# a restart of Kamailio". at_node has the guide's commands name another node,
# hold_call ends the call through NODE's relay, and again asks for a relay on
# words[node] under a new name. kamailio_leaves runs before Kamailio's Pod is
# deleted, kamailio_left once the new one is open.
maintain_kamailio() {
  local old kamailio=(-n kamailio pods -l app.kubernetes.io/name=kamailio)
  at_node "$1"
  cordon_node
  drain_relays hold_call
  rest Available Retired
  at_node "$2"
  cordon_node
  drain_relays
  rest Available Retired

  at_node "$1"
  step "step 4, Kamailio's Pod and the drain"
  old=$(guide "$incarnation")
  kubectl get "${kamailio[@]}" -o json >"$out/kamailio-before.json"
  words[namespace]=kamailio
  words[pod]=$(jq -er '.items[0].metadata.name' "$out/kamailio-before.json")
  watch pods -n kamailio
  kamailio_leaves
  guide 'kubectl delete pod -n <namespace> <pod>'
  guide 'kubectl drain <node> --ignore-daemonsets'
  expect 60 "Pod of Kamailio that waits for the node" waits "${kamailio[@]}"
  uncordon_node

  step "step 6, once Kamailio is open again"
  expect 300 "Kamailio open in a new incarnation" opened "$old"
  # Not expect: a watch that misses it says nothing of the guide.
  wait_for 30 replaced || true
  unwatch
  kamailio_left
  words[incarnation]=$(guide "$incarnation")
  guide "$list_distrusted"
  again
  at_node "$2"
  uncordon_node
  again
}

# maintain_unregistered follows the same procedure for a node whose one relay
# was ready to register but was not registered, while no voip-controller runs
# that could carry out a request to drain. lose_epoch deletes the RelayEpoch,
# cooled_log finds the line that dra-voip-node logs of the block then, and
# resume starts voip-controller again.
maintain_unregistered() {
  local r
  cordon_node
  step "step 2, the relay's Pod"
  for r in $(guide "$list_relays"); do
    words[namespace]=${r%/*} words[pod]=${r#*/}
    guide 'kubectl delete pod -n <namespace> <pod>'
  done
  expect 60 "end of each relay on the node" all_in "$list_epochs" Ended Quarantined
  rest Cooling
  lose_epoch
  expect 90 "line in the log of dra-voip-node for the cooled block" cooled_log
  sleep "${O01_HOLD:-60}"
  resume
  mark retire
  retire
  step "step 4, the drain"
  guide 'kubectl drain <node> --ignore-daemonsets'
  uncordon_node
}

# watched: the watch has seen relay-w get a node.
watched() { jq -es 'any(.[]; .event.object | .metadata.name == "relay-w" and .spec.nodeName != null)' "$out/pods-watch.jsonl"; }

# unwatch ends the watch; RESOURCE-whole says that it ran until then.
unwatch() {
  [[ -n ${watcher:-} ]] || return 0
  if kill -0 "$watcher" 2>/dev/null; then touch "$out/${watched_file%-watch.jsonl}-whole"; fi
  kill "$watcher" 2>/dev/null || true
  watcher=
}

# published BLOCK: the node's ResourceSlice has BLOCK as Available.
published() { guide "$list_blocks" | grep -qxF "$1"$'\tAvailable'; }

# gone: the block that is retired left the slice, and the record names it.
gone() {
  local got
  got=$(guide "$list_blocks") || return
  ! cut -f1 <<<"$got" | grep -qxF "${words[block]}" &&
    kubectl get endpointownership "${words[record]}" -o json | jq -e --arg b "${words[block]}" 'any(.status.retiredBlocks[]?; .name == $b)'
}

# left: the watch has seen the block that is retired leave the slices.
left() {
  jq -es --arg b "${words[block]}" 'group_by(.event.object.metadata.name) |
    all(.[]; last.event | .type == "DELETED" or all(.object.spec.devices[]?; .name != $b))' "$out/resourceslices-watch.jsonl"
}

# retire follows "Retiring a block" for words[block]: new_plan has the plan
# with one more block written to words[plan] and prints that block, and
# load_counters and load_access load OUT_DIR/guide/counters.nft and access.nft
# on the node.
retire() {
  local b
  step "step 1, the block retired in the record"
  guide 'dra-voip-plan retire -record <record> -block <block> -witness-source <source>'
  guide "kubectl get endpointownership <record> -o json | jq '.spec.blocks[] | select(.name == \"<block>\")'"

  step "step 2, the block out of the slice and its set disabled"
  expect 60 "record and slice that show the block retired" gone
  # Not expect: a watch that misses it says nothing of the guide.
  wait_for 30 left || true
  mark retired
  guide 'dra-voip-plan retire -record <record> -block <block> -witness-source <source>'

  step "step 3, a new block"
  b=$(new_plan)
  guide 'dra-voip-plan add-block -plan <plan> -record <record> -witness-source <source>'
  guide 'kubectl get endpointownership <record> -o json | nftrules -node <node> >counters.nft'
  load_counters
  guide "$access_rules"
  load_access
  expect 180 "new block that is Available" published "$b"
}
