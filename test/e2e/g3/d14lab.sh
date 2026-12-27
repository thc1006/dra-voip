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

# Usage: D14_VARIANT=disk|memory-after-witness|memory-after-base-read|memory-after-cas|memory-call KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/d14lab.sh OUT_DIR 3<LAB_LOCK
#
# D14 on the lab, as test/e2e/g3/d14.sh runs it on kind, on the G2 path
# that hack/lab/g3.sh installed: while no block of worker-a is granted,
# labctl takes snapshot d14 of worker-a's disk. relay-1 then gets a block of
# worker-a and is Ready, and worker-a is reverted to d14, so that
# dra-voip-node boots on a state from before the grant. In the variants
# memory-after-*, with dra-voip-node's fault build and two blocks a
# worker, relay-1's Prepare pauses at the variant's point
# (prepare/after-witness, after-base-read or after-cas), the snapshot keeps
# worker-a's memory, and relay-2 is Ready on worker-a too before the
# revert; the paused Prepare goes on after the snapshot and again after the
# revert. Once both relays are candidates in Kamailio, the oracle call of
# lab m01 goes through one of them for 20 s and ends before the revert, with
# the lab lock its caller holds on fd 3. After the revert and before the
# Prepare goes on, worker-a's TCP connections to port 443, which came back
# with its memory, are closed, so that dra-voip-node opens a new one.
# memory-call, with one block a worker, pauses nothing: relay-1 is a
# candidate before the snapshot of the memory, and the same call goes
# through it after. The record's writeID has to change between the snapshot
# and the call, and again before the revert. The run waits D14_WRITE
# seconds, 60 by default, for each change, and stops without it. The revert
# leaves the connections that came back with worker-a's memory alone, and
# connections-after-revert.txt lists those to port 443.
# In every variant times.tsv has on one timeline, in seconds from the
# revert's end, what followed it: the first event of dra-voip-node that
# shows an answer of the API server, each warning in its log, each Grant CAS
# with its txnID and result, each Prepare that gave a CDI ID, the first new
# witness by its readTime with its dialogs, each block Quarantined, and each
# new BlockQuarantine with its block and reason. Nothing judges it.
# OUT_DIR/record gets the NG journal and the log of each relay as they are
# before the revert, which takes them back, for the record of
# hack/lab/g3.sh.
# controller-node.txt lists the nodes of voip-controller's Pods just
# before the snapshot, and relay-1-crictl.txt relay-1's containers on
# worker-a after the revert; a last line, listed, says that each is whole.
# The run then waits D14_SETTLE seconds, 20 by default, for the slices, and
# deletes the snapshot. OUT_DIR gets what go run ./test/e2e/g3/cmd/judge
# D14 OUT_DIR reads. In the disk variant that has what nodes_watch records
# of worker-a from before the revert, its boot ID then, dra-voip-node's
# Pods there once the wait for the return ends, and in marks.tsv when the
# revert began, worker-a was first Ready in its new boot, and that wait
# ended. D14_BACK is the seconds that wait may take, 300 by default.
# relay-1-crictl.txt is missing when dra-voip-node did not come back and
# worker-a could not be asked for relay-1's containers.

# wait_for evaluates its commands.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$root/hack/lab/lib.sh"
# shellcheck source=test/e2e/g3/watchlib.sh
. "$root/test/e2e/g3/watchlib.sh"
variant=${D14_VARIANT:-} settle=${D14_SETTLE:-20} wait=${D14_BACK:-300} point=
ns=voip-ns1 release=/var/lib/dra-voip/d14-release
faults="/var/lib/dra-voip/faults.json /var/lib/dra-voip/faults.json.tmp /var/lib/dra-voip/fault-hits.log"

# worker STEP runs labctl's STEP on snapshot d14 of worker-a under the lab lock.
worker() { "$state/bin/current/labctl" "$1" -state "$state" -vm worker-a -name d14 -lock-fd 3 "${@:2}"; }
eo() { k get endpointownerships -o json | jq -e 'first(.items[] | select(.spec.owners[-1].nodeName == "worker-a"))'; }
boot() { k get node worker-a -o 'jsonpath={.status.nodeInfo.bootID}'; }
# back BOOT: worker-a booted again, and dra-voip-node registered on the new boot.
back() {
  local b
  b=$(boot)
  [[ -n $b && $b != "$1" ]] && registered worker-a "$b" ""
}
mark() { printf '%s\t%s\n' "$1" "$(date +%s.%N)" >>"$out/marks.tsv"; }
# ready BOOT: worker-a is Ready in a boot after BOOT; the first time is marked.
ready() {
  k get node worker-a -o json | jq -e --arg b "$1" '.status.nodeInfo.bootID != $b and
    any(.status.conditions[]; .type == "Ready" and .status == "True")' || return
  grep -q ^node-ready "$out/marks.tsv" || mark node-ready
}
# g3.sh's table inet dravoip, whose counters Prepare reads, is gone after a boot.
nft_table() { on "$a" 'sudo nft -f -' <"$out/nft-worker-a.batch"; }
# keep NAME... saves each relay's NG journal and log for g2_record. A read
# that is cut leaves only a .part file.
keep() {
  local r uid
  mkdir -p "$out/record"
  for r; do
    uid=$(claim "$ns" "$r" | jq -er .metadata.uid)
    on "$a" "sudo cat /var/lib/dra-voip/journal/$uid/ng.journal" >"$out/record/journal.part"
    mv "$out/record/journal.part" "$out/record/journal-worker-a-$uid.ng.journal"
    k logs -n "$ns" "$r" -c relay >"$out/record/relay.part"
    mv "$out/record/relay.part" "$out/record/relay-$ns-$r.log"
  done
}
# rewritten OLD NEW: the record has another writeID than OLD. NEW keeps the
# last one read.
rewritten() {
  eo >"$2" && jq -e --slurpfile old "$1" '.status.writeID | . != null and . != $old[0].status.writeID' "$2"
}
# containers lists relay-1's on worker-a.
containers() {
  on "$a" "sudo crictl ps -q --label io.kubernetes.pod.namespace=$ns --label io.kubernetes.pod.name=relay-1 && echo listed" >"$out/relay-1-crictl.txt"
}
uptime_before() { on "$a" 'cut -d" " -f1 /proc/uptime' >"$out/uptime-before-snapshot.txt" || true; }
# clocks reads the host's time, worker-a's uptime and time, and the host's
# again, which times needs.
clocks() { { date +%s.%N && on "$a" 'cut -d" " -f1 /proc/uptime && date +%s.%N' && date +%s.%N; } >"$out/clocks.txt" || true; }
# times writes times.tsv from the logs and watches. worker-a's clocks went
# back with its memory, or began again with its boot. What the log has up to
# the last event of another boot, or at or before the uptime from before a
# memory snapshot, is left out. Zero is the end of the revert.
times() {
  local zero up=0
  zero=$(date -d "$(jq -r .ended "$out/revert.json")" +%s.%N)
  [[ $variant == *disk ]] || up=$(cat "$out/uptime-before-snapshot.txt")
  jq -rn --argjson zero "$zero" --argjson up "$up" --slurpfile c "$out/clocks.txt" --rawfile log "$out/node-after.log" --slurpfile eo "$out/eo-watch.json" \
    --slurpfile old "$out/blockquarantines-before.json" --slurpfile new "$out/blockquarantines-after.json" '
    def event: select(startswith("dravoip-event ")) | .[14:] | fromjson? | .boottime /= 1e9;
    (($c[0] + $c[3]) / 2 - $zero) as $since | ($c[1] - $since) as $boot | ($c[2] - $since) as $real |
    ($log | split("\n")) as $l |
    ([$l[] | event] | last | .bootID) as $id |
    ([range($l | length) | select(any($l[.] | event; .boottime <= $up or .bootID != $id))] | last // -1) as $i |
    $l[$i + 1:] as $l | [$l[] | event] as $e |
    (first($e[] | select(.kind == "slice-seen" or .kind == "epoch-status" or
      .kind == "block-state" and .data.to == "Quarantined")) | ["first-answer", .boottime - $boot, .kind]),
    ($l[] | select(test("^[0-9/]{10} [0-9:]{8} WARN ")) | ["warning", (.[:19] | strptime("%Y/%m/%d %H:%M:%S") | mktime) - $real, .[20:]]),
    ($e[] | select(.kind == "cas" and .data.kind == "Grant") |
      ["grant-cas", .boottime - $boot, "\(.data.txn) \(if .data.ok then "ok" elif .data.conflict then "conflict" else "error" end)"]),
    ($e[] | select(.kind == "prepare-result" and .data.cdiID) | ["prepared", .boottime - $boot, .data.claim]),
    (first($eo[].object.status.witness // {} | select((.nonce // "") | . != "" and . != ($eo[0].object.status.witness.nonce // ""))) |
      ["witness", (.readTime | (.[:19] + "Z" | fromdateiso8601) + (.[19:-1] | if . == "" then 0 else "0\(.)" | tonumber end)) - $zero, "\([.counts[]?.dialogs] | add // 0) dialogs"]),
    ($e[] | select(.kind == "block-state" and .data.to == "Quarantined") | ["quarantined", .boottime - $boot, .data.block]),
    ([$old[0].items[].metadata.name] as $o | $new[0].items[] | select(.metadata.name | IN($o[]) | not) |
      ["blockquarantine", (.metadata.creationTimestamp | fromdateiso8601) - $zero, "\(.metadata.name) \(.spec.block) \(.spec.reason)"]) |
    .[1] |= (. * 1000 | round / 1000) | @tsv' >"$out/times.tsv"
}
hits() { on "$a" 'sudo cat /var/lib/dra-voip/fault-hits.log 2>/dev/null || true'; }
tainted() {
  k get resourceslices -o json | jq -e --arg d "$1" 'any(.items[] | select(.spec.nodeName == "worker-a") | .spec.devices[]?;
    .name == $d and (.taints // []) != [])'
}
watcher=() watched=() snapshot=
armed=
# shellcheck disable=SC2329 # the trap calls it
finish() {
  if ((${#watcher[@]})); then kill "${watcher[@]}" 2>/dev/null || true; fi
  if [[ -n ${nodes_pid:-} ]]; then kill "$nodes_pid" 2>/dev/null || true; fi
  # Without the release file a paused Prepare never goes on.
  if [[ -n $armed ]]; then on "$a" "sudo touch $release; sudo rm -f $faults" || true; fi
  if [[ -n $snapshot ]]; then worker worker-snapshot-delete >"$out/snapshot-delete.json" || true; fi
}
# pause_prepare lists relay-1 and waits until its Prepare is paused at point.
pause_prepare() {
  # Files left from before could log a hit, or end the pause and its wait.
  on "$a" "sudo rm -f $faults $release"
  jq -n --arg p "$point" --arg f "$release" '[{point: $p, action: "pause", count: 1, file: $f}]' >"$out/faults.json"
  armed=1
  # dra-voip-node may read it at any time.
  on "$a" 'sudo tee /var/lib/dra-voip/faults.json.tmp >/dev/null && sudo mv /var/lib/dra-voip/faults.json.tmp /var/lib/dra-voip/faults.json' <"$out/faults.json"
  g2_relay "$ns" relay-1 worker-a nowait
  wait_for 120 'hits | grep -qx "$point pause"'
}
# release_reverted lets the Prepare of the reverted worker-a go on, whose
# disk has no release file, on a new connection to the API server.
release_reverted() {
  on "$a" "sudo ss -HKtnp dport = :443 && sudo touch $release" >"$out/connections-closed.txt"
  hits >"$out/fault-hits.log"
  on "$a" 'chronyc tracking' >"$out/chrony-after-revert.txt" || true
}
# disarm removes the fault: a later run's Prepare is to pause again, and
# its wait to see its own hit.
disarm() { on "$a" "sudo rm -f $faults $release" && armed=; }
# controller_nodes lists the nodes of voip-controller's Pods: one on
# worker-a voids the run unless another check fails it.
controller_nodes() {
  k get pods -n dra-voip-system -l app.kubernetes.io/name=voip-controller \
    -o 'jsonpath={range .items[*]}{.spec.nodeName}{"\n"}{end}' >"$out/controller-node.txt"
  echo listed >>"$out/controller-node.txt"
}
# watch KIND FILE SELECTOR starts a watch of worker-a's objects of KIND into
# FILE. Not k: $! must be kubectl's own PID.
watch() {
  kubectl --kubeconfig "$kc" get "$1" --field-selector "$3" --watch --output-watch-events -o json >"$out/$2" &
  watcher+=("$!") watched+=("$*")
  wait_for 30 '[[ -s $out/'"$2"' ]]'
}
# unwatch ends the watches, and marks them whole if each still ran and has
# the last version.
unwatch() {
  local i kind file selector whole=1
  for i in "${!watcher[@]}"; do
    read -r kind file selector <<<"${watched[i]}"
    [[ -n $whole ]] && kill -0 "${watcher[i]}" 2>/dev/null &&
      watch_current "$out/$file" k get "$kind" --field-selector "$selector" -o json --request-timeout=10s || whole=
  done
  [[ -z $whole ]] || touch "$out/watch-whole"
  kill "${watcher[@]}" 2>/dev/null || true
  watcher=()
}
trap finish EXIT

# d14etcdlab.sh sources this file for what is above.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

case $variant in
disk | memory-call) ;;
memory-after-witness | memory-after-base-read | memory-after-cas) point=prepare/${variant#memory-} ;;
*) echo "d14lab.sh: D14_VARIANT is $variant, not disk, memory-after-witness, memory-after-base-read, memory-after-cas or memory-call" >&2 && exit 2 ;;
esac

echo "$variant" >"$out/variant"
log "the snapshot"
if [[ $variant == memory-call ]]; then g2_relay "$ns" relay-1 worker-a; fi
if [[ -n $point ]]; then pause_prepare; fi
if [[ $variant != disk ]]; then
  claim "$ns" relay-1 >"$out/relay-1-claim.json"
  node_log worker-a --all-containers >"$out/node-before-snapshot.log"
fi
eo >"$out/eo-copy.json"
k get relayepochs -o json >"$out/relayepochs-copy.json"
controller_nodes
# A memory revert takes the guest clock back to the snapshot.
b=$(boot) since=$(date +%s)
snapshot=1
if [[ $variant == disk ]]; then
  worker worker-snapshot >"$out/snapshot.json"
  wait_for 300 'back "$b"'
  nft_table
  g2_relay "$ns" relay-1 worker-a nowait
else
  uptime_before
  worker worker-snapshot -memory >"$out/snapshot.json"
  if [[ -n $point ]]; then
    on "$a" "sudo touch $release"
  else
    # The first writeID to compare is the one after the snapshot.
    eo >"$out/eo-copy.json"
  fi
fi

log "relay-1"
k wait -n "$ns" --for=condition=Ready pod/relay-1 --timeout=300s
wait_for 60 'k get relayepochs -o json | jq -e ".items | length > 0"'
# A new taint takes up to 10 s to reach the slice; the watch is to start after it.
wait_for 30 'tainted "$(claim "$ns" relay-1 | jq -er ".status.allocation.devices.results[0].device")"'
if [[ $variant == memory-call ]]; then
  wait_for "${D14_WRITE:-60}" 'rewritten "$out/eo-copy.json" "$out/eo-next.json"'
elif [[ $variant != disk ]]; then
  wait_for 120 'candidate "$(jq -er .metadata.uid "$out/relay-1-claim.json")"'
  g2_relay "$ns" relay-2 worker-a
  k get -n "$ns" pod relay-2 -o json >"$out/relay-2.json"
fi
if [[ $variant != disk ]]; then
  log "the call"
  # What it did is judged, so a call that failed does not stop the run.
  g2_call call 20s
fi
if [[ -n $point ]]; then keep relay-2; fi
keep relay-1
if [[ $variant == memory-call ]]; then
  wait_for "${D14_WRITE:-60}" 'rewritten "$out/eo-next.json" "$out/eo-granted.json"'
  k get -n "$ns" pod relay-1 -o json >"$out/relay-1-before.json"
else
  eo >"$out/eo-granted.json"
fi

log "the revert"
watch resourceslices slices-watch.json spec.nodeName=worker-a
watch endpointownerships eo-watch.json "metadata.name=$(jq -er .metadata.name "$out/eo-granted.json")"
k get blockquarantines -o json >"$out/blockquarantines-before.json"
b=$(boot)
if [[ $variant == disk ]]; then
  echo "$b" >"$out/boot-before.txt"
  : >"$out/marks.tsv"
  nodes_watch "$(k get -n dra-voip-system "$(node_pod worker-a)" -o 'jsonpath={.spec.containers[0].image}')" worker-a
  mark revert
fi
worker worker-revert >"$out/revert.json"
if [[ $variant == disk ]]; then
  # A run whose dra-voip-node did not come back goes on, for the judge.
  if wait_for "$wait" 'ready "$b" && back "$b"'; then
    nft_table
    touch "$out/node-back"
  fi
  mark wait-end
  k get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node --field-selector spec.nodeName=worker-a -o json >"$out/node-pods.json"
  nodes_unwatch
elif [[ $variant == memory-call ]]; then
  on "$a" 'sudo ss -Htnp dport = :443' >"$out/connections-after-revert.txt" || true
else
  release_reverted
fi

clocks

# What follows is judged, so a wait that ends without it does not stop the run.
want=$(($(jq '.spec.blocks | length' "$out/eo-granted.json") + $(jq '.items | length' "$out/blockquarantines-before.json")))
for _ in {1..60}; do
  k get blockquarantines -o json >"$out/blockquarantines-after.json"
  (($(jq '.items | length' "$out/blockquarantines-after.json") >= want)) && break
  sleep 2
done
if [[ $variant != memory-call ]] && ! containers; then
  # worker-a may not have booted again. The judge takes a missing file as
  # not read.
  [[ $variant == disk && ! -e $out/node-back ]]
  rm "$out/relay-1-crictl.txt"
fi
# Two more slice updates of 10 s each may follow the quarantine.
sleep "$settle"
# List relay-1's containers only after the quarantine, which ends them.
if [[ $variant == memory-call ]]; then containers || rm "$out/relay-1-crictl.txt"; fi
unwatch
k get -n "$ns" pod relay-1 -o json >"$out/relay-1-after.json"
k get blockquarantines -o json >"$out/blockquarantines-after.json"
eo >"$out/eo-after.json"
# A container that was never made has no log. The judge takes the part as a
# log that was not read to its end.
part=$out/node-after.log.part
if node_log worker-a --all-containers >"$part" || [[ $variant == disk && ! -e $out/node-back && ! -s $part ]]; then
  mv "$part" "$out/node-after.log"
else
  [[ $variant == disk && ! -e $out/node-back ]]
  log "node-after.log.part is not the whole log of dra-voip-node"
fi
if [[ $variant != disk ]]; then
  on "$a" "sudo journalctl -u kubelet --no-pager --since @$since" >"$out/kubelet-worker-a.log" || true
fi
if [[ -n $point ]]; then disarm; fi
times || log "times.tsv is not whole"
log "done"
