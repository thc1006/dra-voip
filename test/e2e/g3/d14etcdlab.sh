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

# Usage: D14_VARIANT=etcd-disk|etcd-memory-after-witness|etcd-memory-after-base-read|etcd-memory-after-cas KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/d14etcdlab.sh OUT_DIR 3<LAB_LOCK
#
# D14 on the lab with etcd and worker-a restored to the same cut, on the G2
# path that hack/lab/g3.sh installed with dra-voip-node's fault build and
# one block a worker. The snapshots, both named d14, are of worker-a, by
# labctl worker-snapshot, and of cp's etcd, by labctl etcd-snapshot. In
# etcd-disk they are taken before relay-1 is listed, with kubelet and
# dra-voip-node stopped on worker-a, and worker-a's has the disk alone. In
# etcd-memory-* they are taken while relay-1's Prepare is paused at the
# variant's point, and worker-a's has the memory.
#
# relay-1 then becomes Ready, and a call of D14_CALL, 420s by default, goes
# through it, which Kamailio on cp holds until after the run's last read.
# With kubelet and dra-voip-node stopped on worker-a, etcd is restored, and
# then worker-a. In etcd-memory-* relay-1's Prepare goes on. In etcd-disk,
# whose etcd does not have relay-1, relay-2 is listed, whose Prepare asks
# for a witness. The run waits D14_WITNESS seconds, 180 by default, for a
# BlockQuarantine, then D14_SETTLE seconds, 20 by default, for the slices.
#
# OUT_DIR gets what go run ./test/e2e/g3/cmd/judge D14 OUT_DIR reads, and
# worker-a's state.db at the etcd-disk cut and before the restore,
# Kamailio's dialogs after it, and d14lab.sh's times.tsv.

# wait_for evaluates its commands.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

# shellcheck source=test/e2e/g3/d14lab.sh
. "$(dirname "${BASH_SOURCE[0]}")/d14lab.sh"
case $variant in
etcd-disk) ;;
etcd-memory-after-witness | etcd-memory-after-base-read | etcd-memory-after-cas) point=prepare/${variant#etcd-memory-} ;;
*) echo "d14etcdlab.sh: D14_VARIANT is $variant, not etcd-disk, etcd-memory-after-witness, etcd-memory-after-base-read or etcd-memory-after-cas" >&2 && exit 2 ;;
esac
call=
# g2_call runs in a subshell; its g0run holds the lab lock on fd 3.
# shellcheck disable=SC2329 # the trap calls it
finish_call() {
  [[ -z $call ]] || { pkill -TERM -P "$call"; wait "$call"; } 2>/dev/null || true
  finish
}
trap finish_call EXIT

# etcd STEP runs labctl's etcd-STEP on snapshot d14 under the lab lock.
etcd() { "$state/bin/current/labctl" "etcd-$1" -state "$state" -name d14 -lock-fd 3 >"$out/etcd-$1.json"; }
quarantined() {
  k get blockquarantines -o json >"$out/blockquarantines-after.json" &&
    jq -e --slurpfile old "$out/blockquarantines-before.json" '(.items | length) > ($old[0].items | length)' "$out/blockquarantines-after.json"
}

echo "$variant" >"$out/variant"
: >"$out/marks.tsv"
log "the snapshots"
if [[ -n $point ]]; then
  pause_prepare
  node_log worker-a --all-containers >"$out/node-before-snapshot.log"
fi
controller_nodes
b=$(boot)
# Nothing writes the record from here to the second snapshot: a paused
# Prepare has its lock.
if [[ -z $point ]]; then node_state "$a" cut; fi
eo >"$out/eo-copy.json"
snapshot=1
if [[ -z $point ]]; then
  etcd snapshot
  worker worker-snapshot >"$out/snapshot.json"
  wait_for 300 'back "$b"'
  nft_table
  g2_relay "$ns" relay-1 worker-a nowait
else
  uptime_before
  worker worker-snapshot -memory >"$out/snapshot.json"
  etcd snapshot
  on "$a" "sudo touch $release"
fi

log "relay-1 and its call"
k wait -n "$ns" --for=condition=Ready pod/relay-1 --timeout=300s
claim "$ns" relay-1 >"$out/relay-1-claim.json"
wait_for 120 'candidate "$(jq -er .metadata.uid "$out/relay-1-claim.json")"'
call_reverted=$out/revert.json g2_call call "${D14_CALL:-420s}" &
call=$!
call_media "$call" 'relay_media "$ns" relay-1'
keep relay-1
eo >"$out/eo-granted.json"
node_log worker-a --all-containers >"$out/node-granted.log"

log "the restore"
b=$(boot)
echo "$b" >"$out/boot-before.txt"
# A dra-voip-node that is ahead of the restored record must not write it.
node_state "$a" granted
mark restore
etcd restore
wait_for 60 'eo >"$out/eo-restored.json"'
k get blockquarantines -o json >"$out/blockquarantines-before.json"
k exec -n kamailio deploy/kamailio -c kamailio -- kamcmd dlg.list >"$out/dialogs-restored.txt" || true
watch resourceslices slices-watch.json spec.nodeName=worker-a
watch endpointownerships eo-watch.json "metadata.name=$(jq -er .metadata.name "$out/eo-restored.json")"
mark revert
worker worker-revert >"$out/revert.json"

# What follows is judged, so a wait that ends without it does not stop the run.
if [[ -n $point ]]; then
  release_reverted
elif wait_for "$wait" 'back "$b"'; then
  nft_table
  g2_relay "$ns" relay-2 worker-a nowait || log "relay-2 has no Pod"
fi
clocks
wait_for "${D14_WITNESS:-180}" quarantined || true
mark wait-end
# Two more slice updates of 10 s each may follow the quarantine.
sleep "$settle"
unwatch
k get blockquarantines -o json >"$out/blockquarantines-after.json"
eo >"$out/eo-after.json"
# A read that is cut leaves only the .part file, which the judge takes as a
# log not read to its end.
if node_log worker-a --all-containers >"$out/node-after.log.part"; then
  mv "$out/node-after.log.part" "$out/node-after.log"
else
  log "dra-voip-node's log could not be read"
fi
if [[ -n $point ]]; then disarm; fi
times || log "times.tsv is not whole"
log "the call's end"
wait "$call" || true
call=
log "done"
