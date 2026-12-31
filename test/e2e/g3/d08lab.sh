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

# Usage: KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/d08lab.sh OUT_DIR 3<LAB_LOCK
#
# D08_VARIANT of D08 on the lab, node-pod-deleted by default, as
# hack/demo/handover.sh runs it on kind, on the G2 path that
# hack/lab/g3.sh installed with two blocks on each worker, and with two
# relays: relay-a and relay-c on worker-a are the only candidates, and
# relay-b, which only worker-a may run, waits Pending for a block. g0run's
# crosstalk different-relay places one oracle call through each, 60 s
# longer than its -duration of 60 s. Once both sides' media reach both
# relays, dra-voip-node's Pod on worker-a is replaced, or with
# node-sigkill its process killed, or with kubelet-restarted or
# containerd-restarted that service restarted. node-upgraded, with a
# -duration of 180 s, upgrades the base's dra-voip-node, which g3.sh
# installed with base-node, to the stage's; node-rolled-back, with 300 s,
# also goes back to the base's and upgrades it again. helm rollback cannot
# go back to the install, whose revision has the ControlTerm
# (docs/operations.md), so helm upgrade does. dra-voip-node is Ready again,
# and the identity of both relays and the blocks are read before and
# after. Then relay-a's Pod is deleted, relay-b gets its block on worker-a,
# and two more calls of 20 s go through relay-b and relay-c;
# voip-controller must not make relay-a again for
# D08_SETTLE seconds, 30 by default, as on kind. OUT_DIR gets what go run
# ./test/e2e/g3/cmd/judge D08 OUT_DIR reads; steps.txt has demo.sh's step
# lines, and on a failure the reason and the step it stopped at, as
# handover.sh leaves them. handover.sh's other summary snapshots, its
# checks of the node's log and its timeline, which the judge does not
# read, are left out.

set -o errexit -o nounset -o pipefail

out=$(realpath -e "$1") stage=${STAGE:?} settle=${D08_SETTLE:-30}
# shellcheck source=hack/lab/lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/../../../hack/lab/lib.sh"
# shellcheck source=hack/keep.sh
. "$(dirname "${BASH_SOURCE[0]}")/../../../hack/keep.sh"
# shellcheck source=test/e2e/g3/watchlib.sh
. "$(dirname "${BASH_SOURCE[0]}")/watchlib.sh"

variant=${D08_VARIANT:-node-pod-deleted} length=60s
case $variant in
  node-pod-deleted | node-sigkill | kubelet-restarted | containerd-restarted) ;;
  node-upgraded) length=180s ;;
  node-rolled-back) length=300s ;;
  *)
    log "D08_VARIANT=$variant is no variant of D08 on the lab"
    exit 2
    ;;
esac

current=start
step() {
  current=$1
  echo "demo: $1" >>"$out/steps.txt"
}
fail() {
  echo "demo: $*" >>"$out/steps.txt"
  exit 1
}
mark() { printf '%s\t%s\n' "$1" "$(date +%s.%N)" >>"$out/marks.tsv"; }
unschedulable() {
  k get -n voip-ns2 pod relay-b -o json | jq -e '.spec.nodeName == null and any(.status.conditions[]?;
    .type == "PodScheduled" and .reason == "Unschedulable" and (.message | contains("cannot allocate all claims")))'
}
# heard FILE N: in run.json FILE, of N directions, every RTP packet each
# side sent reached the other side through the relay.
heard() { jq -e --argjson n "$2" '[.directions[].loss.endToEnd | .denominator > 0 and .lost == 0] | length == $n and all' "$1" >/dev/null; }

# identities WHEN writes the identity of both relays.
identities() {
  relay_identity voip-ns1 relay-a >"$out/identity-$1.txt"
  relay_identity voip-ns1 relay-c >"$out/identity-$1-relay-c.txt"
}

# nodes_of WHEN writes dra-voip-node's Pods on worker-a.
nodes_of() { keep "$out/node-$1.json" k get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node --field-selector spec.nodeName=worker-a -o json; }

# cluster WHEN writes them and the blocks.
cluster() {
  local r
  nodes_of "$1"
  for r in relayepochs resourceslices blockquarantines; do keep "$out/$r-$1.json" k get "$r" -o json; done
}

# unit WHEN writes the InvocationID of the variant's service, which a
# restart changes.
unit() { keep "$out/unit-$1.txt" on "$a" "systemctl show -P InvocationID ${variant%-restarted}"; }

# upgrades: helm changes dra-voip-node's image in the variant.
upgrades() { [[ $variant == node-upgraded || $variant == node-rolled-back ]]; }

# helm_node ARG... runs helm ARG... on the release, then waits for the new
# Pod on every node, as Helm 3's --wait leaves out maxUnavailable of them.
# It adds the exit code to helm-rc.txt, which the judge reads.
helm_node() {
  local rc=0
  {
    helm "$@" --kubeconfig "$kc" --namespace dra-voip-system --wait --timeout 150s &&
      k rollout status -n dra-voip-system daemonset/dra-voip-node --timeout=150s
  } >>"$out/helm.log" 2>&1 || rc=$?
  echo "$rc" >>"$out/helm-rc.txt"
}

# upgrade_node IMAGE upgrades the release to dra-voip-node's IMAGE.
upgrade_node() { helm_node upgrade dra-voip "$stage/chart" --reuse-values --set "images.node=$1"; }

restarts() { k get -n dra-voip-system "$old" -o json | jq '.status.containerStatuses[0].restartCount'; }

# act does what the variant does to dra-voip-node, whose Pod on worker-a
# is $old, and waits until it shows.
act() {
  local n
  case $variant in
    node-pod-deleted) node_restart worker-a 300 ;;
    node-sigkill)
      n=$(restarts)
      on "$a" 'sudo pkill -KILL -x dra-voip-node' && wait_for 300 "(( \$(restarts) > $n ))"
      ;;
    node-upgraded) upgrade_node "$new_image" ;;
    node-rolled-back)
      upgrade_node "$new_image"
      nodes_of step-1
      upgrade_node "$old_image"
      nodes_of step-2
      upgrade_node "$new_image"
      ;;
    *)
      unit before && on "$a" "sudo systemctl restart ${variant%-restarted}" && unit after
      # The Pods' status is from before the restart until kubelet writes it again.
      sleep "${D08_KUBELET:-15}"
      ;;
  esac
}

# connected: both relays have connected to the dra-voip-node of Pod $new,
# which records each with the relay's epoch.
connected() {
  k logs -n dra-voip-system "$new" | sed -n 's/^dravoip-event //p' | jq -s -e --args \
    '[.[] | select(.kind == "relay-connected").data.epoch] as $got | $ARGS.positional | length == 2 and all(IN($got[]))' \
    "$(epoch before)" "$(epoch before-relay-c)"
}
epoch() { awk '$1 == "epoch" { print $3 }' "$out/identity-$1.txt"; }

# placed: relay-b's claim has a device and its Pod a node.
placed() {
  claim voip-ns2 relay-b | jq -e '.status.allocation.devices.results[0].device != null' &&
    [[ -n $(k get -n voip-ns2 pod relay-b -o jsonpath='{.spec.nodeName}') ]]
}

# g2_call runs in a subshell; its g0run holds the lab lock on fd 3.
relays=(relay-a relay-c) call=
# shellcheck disable=SC2329 # the trap calls it
finish() {
  local rc=$?
  if ((rc != 0)); then echo "demo: stopped at: $current" >>"$out/steps.txt"; fi
  [[ -z ${nodes_pid:-} ]] || kill "$nodes_pid" 2>/dev/null || true
  [[ -z $call ]] || { pkill -TERM -P "$call"; wait "$call"; } 2>/dev/null || true
}
trap finish EXIT
: >"$out/marks.tsv"
echo "$variant" >"$out/variant"
echo 2 >"$out/relay-protocol" # g3.sh installs the G2 path with it

if upgrades; then
  step "the image to upgrade to"
  # shellcheck source=/dev/null disable=SC2153 # images.env sets NODE
  (. "$stage/images.env" && digest "$NODE" "$out/images-worker-a.txt") >"$out/node-image"
  [[ -s $out/node-image ]] || fail "worker-a has no image of the stage's dra-voip-node"
  new_image=$(<"$out/node-image")
  old_image=$(k get -n dra-voip-system "$(node_pod worker-a)" -o jsonpath='{.spec.containers[0].image}')
  [[ $new_image != "$old_image" ]] || fail "the image to upgrade to is the installed one"
fi

step "relay-a"
g2_relay voip-ns1 relay-a worker-a
device=$(claim voip-ns1 relay-a | jq -er '.status.allocation.devices.results[0].device')

step "relay-c"
g2_relay voip-ns1 relay-c worker-a

step "relay-b waits"
g2_relay voip-ns2 relay-b worker-a nowait
wait_for 60 unschedulable || fail "relay-b is not Pending for want of a block"
claim voip-ns2 relay-b | jq -e '.status.allocation == null' >/dev/null || fail "relay-b's claim is allocated"
mark relay-b-pending
# relay-b waits for a block of worker-a alone: worker-b's are free.
k get resourceslices -o json | jq -e 'all(.items[] | select(.spec.nodeName == "worker-b") | .spec.devices[]; (.taints // []) == [])' >/dev/null ||
  fail "a block of worker-b is not free"

step "the calls through both relays and the restart of dra-voip-node"
old=$(node_pod worker-a)
nodes_watch "$(k get -n dra-voip-system "$old" -o jsonpath='{.spec.containers[0].image}')" worker-a || fail "the watch of worker-a gave nothing"
g2_call call-a "$length" -case crosstalk -variant different-relay -purpose check -oracle "$approved_oracle" &
call=$!
# The second call is placed again until it goes through the other relay.
call_media "$call" 'relay_media voip-ns1 relay-a && relay_media voip-ns1 relay-c' || fail "the media of both sides did not reach both relays"
identities before
mark identity-before
cluster before
mark node-delete
# Registered is not Ready: the new Pod is Ready once it has published its slices.
# Its status is kept, as the waits also fail when they cannot be made.
if act && mark node-wait && k wait -n dra-voip-system --for=condition=Ready "$(node_pod worker-a)" --timeout=120s; then
  mark node-ready
else
  mark node-not-ready
fi
nodes_unwatch
new=$(node_pod worker-a)
[[ -n $new && ($variant != node-pod-deleted || $new != "$old") ]] || fail "dra-voip-node's Pod on worker-a was not replaced"
k get -n dra-voip-system "$new" -o json >"$out/node-pod-after.json" || true
identities after
mark identity-after
cluster after
# The judge fails a relay that had 60 s for it and did not connect.
if [[ $variant != *-restarted ]]; then wait_for "${D08_CONNECT:-65}" connected || mark connect-wait; fi
keep "$out/node-after.log" k logs -n dra-voip-system "$new" || true
wait "$call"
call=
"$stage/bin/g0run" judge -dir "$out/call-a" -oracle "$approved_oracle" >"$out/call-a.judge" 2>&1 || log "g0run judge exited $?"
grep -q ^node-ready "$out/marks.tsv" || fail "dra-voip-node's Pod on worker-a is not Ready"
if upgrades && grep -qvx 0 "$out/helm-rc.txt"; then fail "helm failed; see $out/helm.log"; fi
! grep -q ^connect-wait "$out/marks.tsv" || fail "a relay did not connect to dra-voip-node again"
heard "$out/call-a/run.json" 4 || fail "packets of the calls through relay-a and relay-c were lost; see $out/call-a/run.json"
for r in "" -relay-c; do
  for f in epoch taints relay rtpengine gate; do
    (($(grep -c "^$f " "$out/identity-before$r.txt") == 1)) || fail "a relay has not one $f; see $out/identity-before$r.txt"
  done
  diff "$out/identity-before$r.txt" "$out/identity-after$r.txt" >&2 || fail "a relay changed in the restart of dra-voip-node; see $out/identity-after$r.txt"
done

step "relay-a's end"
for r in "${relays[@]}"; do k logs -n voip-ns1 "$r" -c relay >"$out/$r.log"; done
mark relay-a-delete
k delete -n voip-ns1 pod/relay-a --wait=false
wait_for 180 placed || fail "relay-b has no device and node within 180 s"
k wait -n voip-ns1 --for=delete pod/relay-a --timeout=60s
for _ in $(seq $((settle / 2))); do
  [[ -z $(k get -n voip-ns1 pod relay-a --ignore-not-found -o name) ]] || fail "voip-controller created relay-a again"
  sleep 2
done

step "relay-b takes the block"
k wait -n voip-ns2 --for=condition=Ready pod/relay-b --timeout=120s || fail "relay-b is not Ready"
node=$(k get -n voip-ns2 pod relay-b -o jsonpath='{.spec.nodeName}')
claimb=$(claim voip-ns2 relay-b)
got=$(jq -r '.status.allocation.devices.results[0].device' <<<"$claimb")
[[ $node == worker-a && $got == "$device" ]] || fail "relay-b runs on $node with $got, not on worker-a with $device"
mkdir -p "$out/summary"
k get endpointownerships,relayepochs,resourceslices -o json >"$out/summary/4-relay-b.json"

step "the calls through relay-b and relay-c"
# shellcheck disable=SC2034 # wait_for reads it
uid=$(jq -r .metadata.uid <<<"$claimb")
# shellcheck disable=SC2016 # wait_for evaluates it
wait_for 120 'candidate "$uid"' || fail "relay-b's set is not a candidate"
g2_call call-b 20s -case crosstalk -variant different-relay -purpose check -oracle "$approved_oracle"
heard "$out/call-b/run.json" 4 || fail "packets of the calls through relay-b and relay-c were lost; see $out/call-b/run.json"
k logs -n voip-ns2 relay-b -c relay >"$out/relay-b.log"
step "done"
