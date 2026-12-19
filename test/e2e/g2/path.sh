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
# go run ./test/e2e/g2/cmd/path judge OUT_DIR reads, the other relay's
# journal as ng-RELAY.journal, and in summary the logs of the cluster's
# parts, also when the run stops early.
#
# With DEMO_SURGE=1 the call lasts 60 s. Once a relay carries its media, a
# helm upgrade to maxSurge 1 and maxUnavailable 0 rolls dra-voip-node,
# whose new Pod on each worker waits for the old one's lock, and the run
# fails unless both workers have a new Ready Pod before the call ends and
# the same owners and devices in their slices. Meanwhile a sampler on each
# worker writes OUT_DIR/holders-WORKER.tsv: every 0.2 s, the Pods that
# have state.db open or a journal open for writing, which
# hack/demo/surge-verdict.sh judges with the two Pods' events.

set -o errexit -o nounset -o pipefail

DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g2-path}
DEMO_SEED=${DEMO_SEED:-$(date +%s)}
# shellcheck source=test/e2e/g2/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

# node_pod NODE prints the names of the dra-voip-node Pods on NODE.
node_pod() {
  "${kubectl[@]}" get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node \
    --field-selector "spec.nodeName=$1" -o jsonpath='{.items[*].metadata.name}'
}

# rolled NODE OLD: the only dra-voip-node Pod on NODE is not OLD, is Ready,
# registered and saw its slices. A Pod waiting for the lock is Ready too.
rolled() {
  local p
  p=$(node_pod "$1")
  [[ -n $p && $p != "$2" && $p != *" "* ]] &&
    "${kubectl[@]}" get -n dra-voip-system pod "$p" -o json | jq -e 'any(.status.conditions[]?; .type == "Ready" and .status == "True")' &&
    "${kubectl[@]}" logs -n dra-voip-system "$p" | sed -n 's/^dravoip-event //p' |
    jq -s -e 'any(.[]; .kind == "register-result" and .data.error == null) and any(.[]; .kind == "slice-seen")'
}

# slices NODE prints the owners and devices of NODE's slices, without the
# times of their taints, which a new publication sets again.
slices() {
  slice "$1" | jq -S -s 'map({owners: .metadata.ownerReferences, devices: [.spec.devices[] | del(.taints[]?.timeAdded)]})'
}

# sampler, run in a worker by bash -c with SECONDS, writes every 0.2 s for
# that long a tick line, and a line for each process that has state.db
# open or a journal open for writing: the time, what, its Pod, its PID and
# the file's inode.
# shellcheck disable=SC2016 # expanded in the worker
sampler='end=$((SECONDS + $1))
while ((SECONDS < end)); do
  t=$(date +%s.%N)
  printf "%s\ttick\n" "$t"
  for fd in $(find /proc/[0-9]*/fd -maxdepth 1 \( -lname "*/state.db" -o -lname "*/ng.journal" \) 2>/dev/null); do
    pid=${fd#/proc/} && pid=${pid%%/*}
    pod=$(grep -o "pod[0-9a-f_-]\{36\}" "/proc/$pid/cgroup" | head -n 1)
    flags=$(sed -n "s/^flags:\t*//p" "/proc/$pid/fdinfo/${fd##*/}")
    ino=$(stat -L -c %i "$fd")
    case $(readlink "$fd") in
      */state.db) printf "%s\tdb\t%s\t%s\t%s\n" "$t" "$pod" "$pid" "$ino" ;;
      *) if (((8#$flags & 3) != 0)); then printf "%s\tjournal\t%s\t%s\t%s\n" "$t" "$pod" "$pid" "$ino"; fi ;;
    esac
  done 2>/dev/null
  sleep 0.2
done'

# roll OLD1 OLD2: once a relay carries the call's media, rolls
# dra-voip-node with maxSurge 1 and waits until the workers, whose Pods
# were OLD1 and OLD2, have a new Ready one each with the same slices.
roll() {
  local olds=("$@") w i
  wait_for 60 "media of the call at a relay" carried_any
  for w in "$worker" "$worker2"; do slices "$w" >"$out/slices-before-$w.json"; done
  date +%s.%N >"$out/roll-start.txt"
  "$helm" upgrade dra-voip "$root/deployments/helm/dra-voip" --kubeconfig "$out/cluster/kubeconfig" \
    --namespace dra-voip-system --reuse-values \
    --set node.updateStrategy.maxSurge=1 --set node.updateStrategy.maxUnavailable=0 >"$out/helm-surge.txt"
  i=0
  for w in "$worker" "$worker2"; do
    wait_for 240 "a new Ready dra-voip-node Pod on $w" rolled "$w" "${olds[i]}"
    i=$((i + 1))
  done
  date +%s.%N >"$out/roll-end.txt"
  for w in "$worker" "$worker2"; do
    slices "$w" >"$out/slices-after-$w.json"
    diff "$out/slices-before-$w.json" "$out/slices-after-$w.json" || fail "the owners or devices of $w's slices changed in the rollout"
  done
}

# carried_any: a relay carries the call's media.
carried_any() {
  carried "$ns" relay-1 || carried "$ns2" relay-2
}

g2_up 2

step "the call"
if [[ ${DEMO_SURGE:-} == 1 ]]; then
  olds=()
  for w in "$worker" "$worker2"; do
    olds+=("$(node_pod "$w")")
    timeout 600 "${kubectl[@]}" logs -n dra-voip-system -f "${olds[-1]}" >"$out/summary/node-$w-old.log" &
    watcher+=("$!")
    "$runtime" exec "$w" bash -c "$sampler" _ 300 >"$out/holders-$w.tsv" &
    watcher+=("$!")
  done
  roll "${olds[@]}" &
  rolling=$!
  path call -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -out "$out/call" -duration 60s
  date +%s.%N >"$out/call-end.txt"
  wait "$rolling" || fail "the rollout of dra-voip-node during the call failed"
  awk '{print $1}' "$out/roll-end.txt" "$out/call-end.txt" | sort -n -c ||
    fail "the rollout of dra-voip-node ended after the call; see $out/roll-end.txt"
  # The old Pods' logs end with their containers; the samplers are stopped.
  { wait "${watcher[0]}" && wait "${watcher[2]}"; } || fail "the log of an old dra-voip-node did not end with its container"
  kill "${watcher[1]}" "${watcher[3]}" 2>/dev/null || true
  watcher=()
else
  path call -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -out "$out/call"
fi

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
other_journals "$p"
evidence
if [[ ${DEMO_SURGE:-} == 1 ]]; then
  # A node's record spans both its Pods, the old one's events first.
  for w in "$worker" "$worker2"; do
    f=$out/summary/node-$w-events.jsonl
    { sed -n 's/^dravoip-event //p' "$out/summary/node-$w-old.log"; cat "$f"; } >"$f.both" && mv "$f.both" "$f"
  done
fi
path judge "$out" | tee "$out/verdict.txt"
if [[ ${DEMO_SURGE:-} == 1 ]]; then
  for w in "$worker" "$worker2"; do
    "$root/hack/demo/surge-verdict.sh" "$out" "$w" || fail "dra-voip-node on $w did not hand its lock over in order"
  done
fi
step "done"
