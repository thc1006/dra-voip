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

# Usage: KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/upgradelab.sh OUT_DIR 3<LAB_LOCK
#
# The upgrade, rollback and second upgrade of test/e2e/g3/upgrade.sh on the
# lab's G2 path, from the older chart and images that hack/lab/g3.sh
# installed from STAGE with base and blocks=2, to STAGE's own. With
# UPGRADE_STRICT=1 both upgrades also set kamailio.strictSource, which g3.sh's
# no-strict-source left off, and the rollback unsets it. relay-1 runs
# on worker-a, and relay-2 on worker-b, whose first Pod voip-controller
# aborts as on kind, so that relay-2.2 runs there. The rollback is a helm
# upgrade to the older chart with the install's values: helm rollback cannot
# go back to the install, whose revision has the ControlTerm
# (docs/operations.md). Each step runs during a call of 180 s through relay-1
# or relay-2.2, as its Call-ID picks, and the next waits until Kamailio's
# executor has set each relay again: a step that changes the executor's
# image also replaces Kamailio, which shares its Pod. After the last step
# relay-4, a relay of the new build, starts on worker-a, and up to 20 calls
# of 20 s follow until one goes through it or fails. OUT_DIR gets what go run
# ./test/e2e/g3/cmd/judge UPGRADE OUT_DIR reads, as on kind, at each step
# media_flags's media-WHEN and helm's values in values-WHEN.json, and the log
# of each Kamailio Pod that a step replaced in kamailio-pods/, with
# kamailio-pods.txt as test/e2e/g1's g2record.go reads it.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$root/hack/lab/lib.sh"
# shellcheck source=hack/keep.sh
. "$root/hack/keep.sh"
# shellcheck source=hack/state-schemas.sh
. "$root/hack/state-schemas.sh"
# shellcheck source=test/e2e/g3/watchlib.sh
. "$root/test/e2e/g3/watchlib.sh"

fail() {
  log "$*"
  exit 1
}
# late WAIT WHY ends the run after WAIT, a wait for the product, ran its whole
# time. late.txt names it for the judge if the API server answers.
late() {
  if ! { keep "$out/setauthorities-late.json" k get setauthorities -o json && keep "$out/pods-late.json" k get pods -A -o json; }; then
    fail "$2, and the API server does not answer"
  fi
  echo "$1" >"$out/late.txt"
  fail "$2"
}
mark() { printf '%s\t%s\n' "$1" "$(date +%s.%N)" >>"$out/marks.tsv"; }
confirmations() { { k logs -n voip-ns1 relay-1 -c relay; k logs -n voip-ns2 relay-2.2 -c relay; } | grep -c 'Confirmed peer address' || true; }
media_after() { (($(confirmations) >= $1 + 4)); }
helm_dra() { helm "$@" --kubeconfig "$kc" --namespace dra-voip-system; }

# set_again: the executor set every relay in Kamailio's present
# incarnation; a set of the Pod before counts for the old one alone.
set_again() {
  local inc
  inc=$(k get controlterm kamailio-0 -o jsonpath='{.status.incarnation}') && fenced &&
    k get setauthorities -o json | jq -e --arg i "$inc" '$i != "" and (.items | length > 0 and
      all(.status.revision >= .spec.revision and .status.readBack == "Matched" and .status.incarnation == $i))'
}

relay4_ready() { k get -n voip-ns1 pod relay-4 -o json | jq -e 'any(.status.conditions[]?; .type == "Ready" and .status == "True")'; }
relay4_candidate() {
  local uid
  uid=$(claim voip-ns1 relay-4 | jq -er .metadata.uid) && candidate "$uid"
}

# state WHEN writes the cluster as the judge reads it, and what the media
# path runs with. media_flags's own failure is in its files.
state() {
  local r
  keep "$out/relays-$1.json" k get pods -A -o json
  keep "$out/ledgers-$1.json" k get configmaps -A --field-selector metadata.name=voip-relays-ledger -o json
  keep "$out/relayobjects-$1.json" k get relays -A -o json
  keep "$out/resourceclaims-$1.json" k get resourceclaims -A -o json
  for r in relayepochs resourceslices blockquarantines; do keep "$out/$r-$1.json" k get "$r" -o json; done
  keep "$out/values-$1.json" helm_dra get values dra-voip --all -o json || log "helm's values at $1 could not be read"
  media_flags "$1" || log "media_flags $1 is not whole"
}

# follow_kamailio UID writes the log of Kamailio's Pod UID to its end, and
# fails when the Pod may stay: its container restarted or the read broke off.
follow_kamailio() {
  local pod got
  pod=$(k get pods -n kamailio -l app.kubernetes.io/name=kamailio -o jsonpath='{.items[0].metadata.name}') || return
  # In the foreground it stays in the script's process group, whose TERM ends it.
  timeout --foreground 1800 kubectl --kubeconfig "$kc" logs -n kamailio "$pod" -c kamailio -f >"$out/kamailio-pods/$1.log" || return
  got=$(k get pod -n kamailio "$pod" --ignore-not-found -o jsonpath='{.metadata.uid} {.metadata.deletionTimestamp}') || return
  [[ $got != "$1 " ]]
}

call="" follower=""
stop_follower() {
  [[ -n $follower ]] || return 0
  { pkill -TERM -P "$follower"; kill "$follower"; wait "$follower"; } 2>/dev/null || true
  follower=
}

# during STEP HELM_ARG... runs helm with HELM_ARGs during a call, then writes
# the cluster's state after the call as STEP. A helm or a call that fails is
# judged, so the run goes on.
during() {
  local seen media="" rc=0 uid restarts next whole=cut side=from
  [[ $1 != rollback ]] || side=to
  log "the $1 during a call"
  read -r uid restarts _ < <(kamailio_restarts) || fail "no Kamailio Pod before the $1"
  # A step that kept the Pod left its log, which is not this reader's.
  : >"$out/kamailio-pods/$uid.log"
  follow_kamailio "$uid" 3>&- & # without the lab lock
  follower=$!
  seen=$(confirmations)
  call_g2cfg=$side g2_call "call-$1" 180s &
  call=$!
  # g0run waits up to 15 min for the VMs' clocks before it places the call.
  wait_for 1080 "{ media_after $seen && media=1; } || ! kill -0 $call" || true
  if [[ -z $media ]]; then
    # Once a step has run, a call without media is the judge's to fail.
    if [[ $1 != upgrade ]]; then
      wait "$call" || true
      call=
    fi
    fail "the media of both sides reached no relay for the $1"
  fi
  # A reader that starts after the step would follow the next Pod.
  # shellcheck disable=SC2016 # wait_for evaluates it
  wait_for "${UPGRADE_LOG_WAIT:-30}" '[[ -s $out/kamailio-pods/$uid.log ]]' || stop_follower
  mark "$1"
  if [[ $1 == upgrade* ]]; then
    # make apply-crds's command; the lab host has no make.
    k apply --server-side --force-conflicts --field-manager=dra-voip-crds -f "$stage/chart/crds/" || fail "the CRDs were not applied"
  fi
  helm_dra "${@:2}" --wait --timeout 150s >"$out/helm-$1.log" 2>&1 || rc=$?
  echo "$rc" >"$out/helm-$1-rc.txt"
  mark "$1-done"
  wait "$call" || log "the call of the $1 failed"
  call=
  state "$1"
  wait_for "${UPGRADE_WAIT:-240}" set_again || late "set-$1" "after the $1 the executor did not set every relay again"
  read -r next _ < <(kamailio_restarts) || fail "no Kamailio Pod after the $1"
  if [[ $next == "$uid" ]]; then
    stop_follower
  else
    if [[ -n $follower ]] && wait "$follower" && [[ $restarts == 0 ]]; then whole=whole; fi
    echo "$uid $next $whole" >>"$out/kamailio-pods.txt"
  fi
  follower=
  mark "$1-set"
}

frozen=
# shellcheck disable=SC2329 # the trap calls it
finish() {
  [[ -z $call ]] || { pkill -TERM -P "$call"; wait "$call"; } 2>/dev/null || true
  stop_follower
  [[ -z ${nodes_pid:-} ]] || kill "$nodes_pid" 2>/dev/null || true
  [[ -z $frozen ]] || on "$b" 'sudo systemctl kill --signal CONT kubelet' || true
}
trap finish EXIT

[[ -f $stage/images-base.env ]] || fail "$stage has no older build; g2stage.sh -base makes a stage with it"
base=$(<"$stage/commit-base")
echo "$base" >"$out/base"
mkdir -p "$out/base-src/internal/state"
git -C "$root" show "$base:internal/state/schema.go" >"$out/base-src/internal/state/schema.go"
echo "$(reads "$out/base-src") $(writes "$root")" >"$out/schemas.txt"
# names ENV prints the digest names of the images that ENV of the stage lists.
names() (
  # shellcheck source=/dev/null
  . "$stage/$1"
  # shellcheck disable=SC2153 # ENV sets them
  digest "$NODE" "$out/images-worker-a.txt" && digest "$CONTROLLER" "$out/images-cp.txt" &&
    digest "$RELAY" "$out/images-worker-a.txt" && digest "$EXECUTOR" "$out/images-cp.txt"
)
names images-base.env >"$out/digests-base.txt"
names images.env >"$out/digests.txt"
mapfile -t new <"$out/digests.txt"
((${#new[@]} == 4)) || fail "the VMs have ${#new[@]} of the stage's 4 Go images; see $out/digests.txt"
: >"$out/marks.tsv"
mkdir -p "$out/kamailio-pods"
helm_dra get values dra-voip -o yaml >"$out/base-values.yaml"

log "relay-1"
g2_relay voip-ns1 relay-1 worker-a
log "relay-2, aborted once"
# With kubelet stopped, relay-2's claim is allocated and its UID unprepared
# before the first Prepare, so each Prepare is refused until voip-controller
# aborts the Pod after relay.startDeadlineSeconds and makes relay-2.2.
bound() { k get -n voip-ns2 pod relay-2 -o json | jq -e '.spec.nodeName != null' && claim voip-ns2 relay-2 | jq -e '.status.allocation != null'; }
put "$b" "$stage/bin/prepare" /tmp/prepare
frozen=1
on "$b" 'sudo systemctl kill --signal STOP kubelet'
g2_relay voip-ns2 relay-2 worker-b nowait
wait_for 30 bound || fail "relay-2 is not bound with its claim allocated"
claim voip-ns2 relay-2 >"$out/claim-relay-2.json"
on "$b" "sudo timeout 60 /tmp/prepare -unprepare -namespace voip-ns2 -name $(jq -r .metadata.name "$out/claim-relay-2.json") -uid $(jq -r .metadata.uid "$out/claim-relay-2.json")" >"$out/unprepare-relay-2.json"
on "$b" 'sudo systemctl kill --signal CONT kubelet'
frozen=
wait_for 300 'k get -n voip-ns2 pod relay-2.2' || fail "voip-controller made no relay-2.2"
k wait -n voip-ns2 --for=condition=Ready pod/relay-2.2 --timeout=300s || fail "relay-2.2 is not Ready"
wait_for 240 set_again || fail "the executor did not set every relay"
# The slices show a new taint up to 10 s late.
sleep "${UPGRADE_SETTLE:-15}"
# The first step replaces the Pod that refused relay-2's claim.
keep "$out/node-before.log" node_log worker-b --all-containers || log "the log of dra-voip-node on worker-b could not be read"
state before

upgrade=(upgrade dra-voip "$stage/chart" --reset-then-reuse-values --set "images.node=${new[0]}" --set "images.controller=${new[1]}"
  --set "relay.image=${new[2]}" --set "images.executor=${new[3]}")
# relay-1 and relay-2 keep the older build, whose gate refuses
# port-latching if its chart has no value for it.
grep -q '^  portLatching:' "$stage/chart-base/values.yaml" || upgrade+=(--set kamailio.portLatching=false)
[[ -z ${UPGRADE_STRICT:-} ]] || upgrade+=(--set kamailio.strictSource=true)
during upgrade "${upgrade[@]}"
during rollback upgrade dra-voip "$stage/chart-base" --reset-values -f "$out/base-values.yaml"
during upgrade-2 "${upgrade[@]}"
keep "$out/history.json" helm_dra history dra-voip -o json

log "relay-4, of the new build"
nodes_watch "${new[2]}" worker-a || fail "the watch of worker-a gave nothing"
# A voip-controller that makes no Pod is late too.
g2_relay voip-ns1 relay-4 worker-a nowait || k get -n voip-ns1 relays relay-4 >/dev/null || fail "relay-4 could not be created"
ready=1
wait_for "${UPGRADE_WAIT:-300}" relay4_ready || ready=
nodes_unwatch
[[ -n $ready ]] || late relay-4-ready "relay-4 is not Ready"
wait_for "${UPGRADE_WAIT:-120}" relay4_candidate || late relay-4-candidate "relay-4 is no candidate"
media_flags relay-4 || fail "RTPengine's arguments or the offer flags could not be read with relay-4"
# Kamailio picks one of the three relays by the Call-ID: that 20 calls miss
# relay-4 has a chance of 1 in 3000. A call that failed is the last one too,
# whichever took it, so that the judge sees it.
for i in {1..20}; do
  g2_call "call-last-$i" 20s
  if [[ $(<"$out/call-last-$i.exit") != 0 ]] || relay_media voip-ns1 relay-4; then
    echo "last-$i" >"$out/last-call"
    break
  fi
done
if [[ ! -e $out/last-call ]]; then
  # relay_media also fails when the log cannot be read.
  k logs -n voip-ns1 relay-4 -c relay >"$out/relay-4.log" || fail "relay-4's log cannot be read"
  (($(grep -c 'Confirmed peer address' "$out/relay-4.log") < 4)) || fail "a call went through relay-4 unseen"
  late relay-4-calls "none of $i calls went through relay-4"
fi
# A step back past HEAD's schema is meant to fail, and the judge checks
# that it did.
rcs=("$out"/helm-*-rc.txt)
read -r base_reads head_writes <"$out/schemas.txt"
if ((head_writes > base_reads)); then rcs=("$out"/helm-upgrade*-rc.txt); fi
if grep -qvx 0 "${rcs[@]}"; then fail "a helm step failed; see $out/helm-*.log"; fi
# The judge reads the calls, as one across a new Kamailio Pod ends without
# its NG delete.
log "done"
