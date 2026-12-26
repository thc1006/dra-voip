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

# Usage: D13_VARIANT=node-kept|node-deleted|fast-rejoin|old-back KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/d13lab.sh OUT_DIR 3<LAB_LOCK
#
# D13 on the lab, on the chart that hack/lab/g3.sh installed: relay-1 is
# Ready on worker-a, and labctl makes worker-c with the stage's images.
# One g0run faults run then holds every cut of the run at fixed times
# from its start: worker-c's lab-media from 0 s to 1500 s, and worker-a's
# lab-mgmt from 0 s to 600 s (T1) and from 780 s to 1380 s (T2). Once
# worker-a is NotReady in T1, the injection point sends 10 UDP datagrams
# to worker-c's lab-media address, which the drop out to lm-worker-c
# counts, and worker-c sends one to worker-a's, which the drop in from
# lm-worker-c counts: no other traffic has to go either way during the
# cut. In T1, once worker-a has been NotReady for 50 s, worker-c joins as
# Node worker-a; node-kept and old-back leave the Node as it was, and
# node-deleted deletes it and waits up to D13_PODGC_WAIT seconds, 120 by
# default, for PodGC to delete the old dra-voip-node Pod before the join;
# fast-rejoin deletes it and worker-c joins at once. Between T1 and T2
# the run follows the logs of the old machine's dra-voip-node over ssh,
# and in T2 g0run fences worker-a. old-back has no T2, and the fence is
# at 900 s. From before the cuts, worker-a and worker-c also copy their
# dra-voip-node logs to their serial consoles, which the lab host keeps
# through both cuts and the fence. relay-1's Pod is deleted with force
# 300 s after the fence, and the record is transferred to worker-c
# before, if the Pod was still there, and after that. A fence that
# g0run could not prove is followed by neither. OUT_DIR gets what
# go run ./test/e2e/g3/cmd/judge D13 OUT_DIR reads.

# wait_for evaluates its commands.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$root/hack/lab/lib.sh"
# shellcheck source=test/e2e/g3/f02lib.sh
. "$root/test/e2e/g3/f02lib.sh"
variant=${D13_VARIANT:-} fence=780 t2='["t2-worker-a", "lg-worker-a", "780s", "1380s"]'
case $variant in
node-kept | node-deleted | fast-rejoin) ;;
old-back) fence=900 t2= ;;
*) echo "d13lab.sh: D13_VARIANT is $variant, not node-kept, node-deleted, fast-rejoin or old-back" >&2 && exit 2 ;;
esac
podgc_wait=${D13_PODGC_WAIT:-120} conflict_wait=${D13_CONFLICT_WAIT:-120}
for v in "D13_PODGC_WAIT $podgc_wait" "D13_CONFLICT_WAIT $conflict_wait"; do
  [[ ${v#* } =~ ^[1-9][0-9]*$ ]] || {
    echo "d13lab.sh: $v is not a positive integer" >&2
    exit 2
  }
done
c=10.78.0.13 media_c=10.77.0.13 ns=voip-ns1 worker=worker-a
# Without k's request timeout, which would end the watches.
kubectl=(kubectl --kubeconfig "$kc")

lab() { "$state/bin/current/labctl" "$@" -state "$state" -lock-fd 3; }
mark() { printf '%s\t%s\n' "$1" "$(date +%s.%N)" >>"$out/marks.tsv"; }
eo() { k get endpointownerships -o json | jq -e 'first(.items[] | select(.spec.owners[-1].nodeName == "worker-a"))'; }
# sleep_until EPOCH sleeps until the time EPOCH, if it is still ahead.
sleep_until() {
  local d=$(($1 - $(date +%s)))
  if ((d > 0)); then sleep "$d"; fi
}
# node_logs IP writes the log of each dra-voip-node container ID on the VM
# at IP to node-c.ID.log, and fails when it finds none.
node_logs() {
  local ids id
  ids=$(on "$1" 'sudo crictl ps -a -q --label io.kubernetes.pod.namespace=dra-voip-system --label io.kubernetes.container.name=node')
  if [[ -z $ids ]]; then
    log "no dra-voip-node container on $1"
    return 1
  fi
  for id in $ids; do
    on "$1" "sudo crictl logs $id 2>&1" >"$out/node-c.$id.log" 2>&1
  done
}
# copy_logs VM IP makes VM at IP copy its dra-voip-node logs to its
# serial console, on which the kernel then writes only emergencies. The
# marks around the start check VM's clock.
copy_logs() {
  put "$2" "$root/test/e2e/g3/nodelog.pl" /tmp/g3-nodelog.pl
  mark "copy-$1"
  on "$2" 'sudo dmesg -n 1 && sudo systemd-run --unit=g3-nodelog perl /tmp/g3-nodelog.pl /var/log/pods /dev/ttyS0'
  mark "copying-$1"
}
# console VM prints the log of VM's serial console, whose older parts
# virtlogd keeps as .0 and up.
console() {
  local dir=/var/lib/libvirt/images/dravoip-lab f
  for f in $(sudo -n ls -1A -- "$dir" | grep -E "^$1-serial\.log(\.[0-9])?$" | LC_ALL=C sort -r); do
    sudo -n cat -- "$dir/$f"
  done
}
# old_containers prints ID:UID, UID its Pod's, of every dra-voip-node
# container on worker-a.
old_containers() {
  on "$a" 'sudo crictl ps -a -o json --label io.kubernetes.pod.namespace=dra-voip-system --label io.kubernetes.container.name=node' |
    jq -r '.containers[] | .id + ":" + .labels["io.kubernetes.pod.uid"]'
}
transfer() {
  "$stage/bin/dra-voip-plan" transfer -realm "$(jq -r .spec.realm "$out/eo-applied.json")" -ip "$(jq -r .spec.localIP "$out/eo-applied.json")" \
    -node worker-a -machine-uuid "$(jq -r '.[0].uuid' "$out/worker-c.json")" -fencing-ref "$(sha256sum <"$out/fence.json" | cut -d' ' -f1)" \
    -statement "worker-a was destroyed by the lab's fence" -kubeconfig "$kc"
}
conflicts() { eo | jq '.status.conflicts // [] | length'; }
cut=
neigh=
follows=()
injection() { sudo -n ip netns exec dravoip-lab-injector "$@"; }
# shellcheck disable=SC2329 # the trap calls it
finish() {
  # A subshell forked as a signal came may run the trap too.
  [[ $BASHPID == "$$" ]] || return 0
  # Each step runs, also after one that failed.
  set +o errexit
  # A signal during the cleanup must not stop it halfway.
  trap '' INT TERM HUP
  f02_unwatch
  local p running
  # A follow that ended may have its pid reused, so only running ones.
  running=$(jobs -rp)
  for p in "${follows[@]}"; do
    grep -qxF "$p" <<<"$running" || continue
    kill $(pgrep -P "$p") "$p" 2>/dev/null || true
  done
  [[ -z $neigh ]] || injection ip neigh del "$media_c" dev media0
  if [[ -n $cut ]]; then
    kill "$cut" 2>/dev/null || true
    wait "$cut" || true
  fi
}
trap finish EXIT

echo "$variant" >"$out/variant"
echo "$podgc_wait" >"$out/podgc-wait"
echo "$conflict_wait" >"$out/conflict-wait"
f02_timed "$out/nodes-watch.json" nodes
f02_timed "$out/pods-watch.json" pods -n dra-voip-system
f02_timed "$out/slices-watch.json" resourceslices
k get node worker-a -o json >"$out/node-before.json"
k get -n dra-voip-system "$(node_pod worker-a)" -o json >"$out/node-pod-before.json"
old=$(jq -r .metadata.name "$out/node-pod-before.json")
eo >"$out/eo-applied.json"

log "relay-1"
jq -n --arg ns "$ns" '{apiVersion: "dra.voip/v1alpha1", kind: "Relay", metadata: {name: "relay-1", namespace: $ns},
  spec: {nodeNames: ["worker-a"]}}' >"$out/relay-1.json"
k create -f "$out/relay-1.json"
wait_for 60 'k get -n "$ns" pod relay-1'
k wait -n "$ns" --for=condition=Ready pod/relay-1 --timeout=300s

log "worker-c"
lab create-worker-c -evidence "$out/evidence"
cp "$out"/evidence/lab-build/*/worker-c.json "$out/worker-c.json"
# The injection point gets worker-c's MAC from here, as worker-c's
# replies to ARP are dropped in the cut.
mac=$(jq -r '.[0].mediaMAC // empty' "$out/worker-c.json")
if [[ -z $mac ]]; then
  log "worker-c.json has no mediaMAC"
  exit 1
fi
images "$c" >"$out/images-worker-c.txt"
on "$c" 'sudo install -d -o root -g root -m 0700 /var/lib/dra-voip'
copy_logs worker-a "$a"
copy_logs worker-c "$c"

log "the cuts"
jq -n --argjson t2 "[$t2]" '[["media-worker-c", "lm-worker-c", "0s", "1500s"], ["t1-worker-a", "lg-worker-a", "0s", "600s"]] + $t2 |
  {steps: [.[] | {id: .[0], match: "iifname \"\(.[1])\"", on: .[2], off: .[3]}, {id: (.[0] + "-in"), match: "oifname \"\(.[1])\"", on: .[2], off: .[3]}]
    | map({kind: "port-block"} + .)}' >"$out/plan.json"
t0=$(($(date +%s) + 5))
f02_faults -plan "$out/plan.json" -out "$out" -start "$(date -u -d "@$t0" +%FT%TZ)" -state "$state" -lock-fd 3
wait_for 120 notready
neigh=1
injection ip neigh replace "$media_c" lladdr "$mac" dev media0 nud permanent
injection "$stage/bin/injector" foreign -to "$media_c:9" -duration 200ms -unconnected >"$out/probe.txt"
injection ip neigh del "$media_c" dev media0
neigh=
# The drop in from lm-worker-c counts this one, or the ARP request for it.
on "$c" "bash -c 'echo d13 >/dev/udp/$media_a/9'"
sleep 50
if [[ $variant == node-deleted || $variant == fast-rejoin ]]; then
  k delete node worker-a
fi
if [[ $variant == node-deleted ]]; then
  # PodGC deletes a deleted Node's Pods after 40 s, checking every 20 s.
  # The judge reads from the Pod watch whether it did before the join.
  # D13_PODGC_WAIT sets this wait, 120 s by default.
  wait_for "$podgc_wait" 'p=$(k get -n dra-voip-system pod "$old" -o name --ignore-not-found) && [[ -z $p ]]' || true
fi
mark join
lab join-worker-c -node worker-a
mark joined
k get node worker-a -o json >"$out/node-after-join.json"
# What follows is judged, so a wait (D13_CONFLICT_WAIT seconds, 120 by
# default) that ends without it does not stop the run.
wait_for "$conflict_wait" '(($(conflicts) > $(jq ".status.conflicts // [] | length" "$out/eo-applied.json")))' || true
eo >"$out/eo-after-join.json"

log "worker-a back"
sleep_until $((t0 + 600))
wait_for 120 'on "$a" true'
k get -n dra-voip-system pod "$old" -o json --ignore-not-found >"$out/old-node-pod.json"
# The old machine's logs go to old-node-UID.ID.log. kubelet soon removes
# the containers of a deleted Pod, while dra-voip-node gets its 401
# answers only some seconds after it reconnects, so they are followed
# from now until 720 s.
followed=$(old_containers)
if [[ -z $followed ]]; then
  log "no dra-voip-node container on $a"
  exit 1
fi
# timeout 0 would never end.
n=$((t0 + 720 - $(date +%s)))
((n > 0)) || n=1
# Each container has its own file, so two of one Pod do not mix lines.
# Every read merges crictl's stdout and stderr on worker-a.
for x in $followed; do
  on "$a" "sudo timeout $n crictl logs -f ${x%%:*} 2>&1" >"$out/follow-${x%%:*}.log" 2>&1 &
  follows+=($!)
done
# A follow ends 0 when its container stopped and 124 at its timeout.
# crictl ends 1 both when kubelet removed the container during the
# follow and when it was gone before, so such a log is whole only with
# the stop event that dra-voip-node writes last.
i=0
for x in $followed; do
  rc=0
  wait "${follows[i++]}" || rc=$?
  if ((rc != 0 && rc != 124)) && ! grep -q '^dravoip-event .*"kind":"stop"' "$out/follow-${x%%:*}.log"; then
    log "the follow of ${x%%:*} on $a ended with $rc"
    exit 1
  fi
  f=$out/follow-${x%%:*}.log r=$out/read-${x%%:*}.log
  if ((rc == 124)); then
    if ! on "$a" "sudo crictl logs ${x%%:*} 2>&1" >"$r" 2>&1; then
      log "the read of ${x%%:*} on $a after its follow failed"
      exit 1
    fi
    if ! cmp -s -n "$(stat -c%s "$f")" "$f" "$r"; then
      log "the read of ${x%%:*} on $a does not start with what its follow printed"
      exit 1
    fi
    mv "$r" "$f"
  fi
  cp "$f" "$out/old-node-${x#*:}.${x%%:*}.log"
done
follows=()
sleep_until $((t0 + 720))
eo >"$out/eo-after-reconnect.json"
on "$a" 'sudo crictl ps -a' >"$out/old-node-ps.txt"
# A container started since, such as one of a new Pod, is read once.
for x in $(old_containers); do
  grep -qxF "$x" <<<"$followed" || on "$a" "sudo crictl logs ${x%%:*} 2>&1" >"$out/old-node-${x#*:}.${x%%:*}.log" 2>&1
done

log "the fence"
sleep_until $((t0 + fence))
proven=1
# For a g0run that ends before it writes its own.
echo '{}' >"$out/fence.json"
"$stage/bin/g0run" fence -vm worker-a -witness cp -after 15s -for 60s -out "$out" -state "$state" -lock-fd 3 >"$out/fence.txt" 2>&1 || {
  proven=
  log "g0run fence: $(tail -1 "$out/fence.txt")"
}
fenced=$(date +%s)
console worker-a >"$out/console-worker-a.log"
# relay-1's Pod is gone if PodGC deleted it with Node worker-a, or if it
# was evicted while worker-a was unreachable.
# The first transfer would then be accepted, so it is left out. The
# judge voids d13-transfer then, unless the run is judged as node-deleted.
k get -n "$ns" pod relay-1 -o json --ignore-not-found >"$out/relay-1-before.json"
: >"$out/transfer-before.txt"
: >"$out/transfer-after.txt"
if [[ -n $proven && -s $out/relay-1-before.json ]]; then
  transfer >"$out/transfer-before.txt" 2>&1 || true
  sleep_until $((fenced + 300))
  k delete -n "$ns" pod relay-1 --grace-period=0 --force --ignore-not-found
  wait_for 60 'pod_gone relay-1'
fi
# worker-a may still run without the fence, and keeps the record then.
if [[ -n $proven ]]; then
  mark transfer-after
  transfer >"$out/transfer-after.txt" 2>&1 || true
fi

wait "$cut" || log "g0run faults: $(tail -1 "$out/faults.txt")"
cut=
# The quarantines' taints reach the slices within 10 s.
sleep 20
f02_unwatch
k get blockquarantines -o json >"$out/bq-end.json"
k get relayepochs -o json >"$out/relayepochs-end.json"
k get -n "$ns" events -o json >"$out/events-end.json"
eo >"$out/eo-end.json"
node_logs "$c"
console worker-c >"$out/console-worker-c.log"
log "done"
