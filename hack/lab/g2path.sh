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

# g2path.sh runs the path case of docs/cases/g2.md on the lab host, as
# test/e2e/g2/path.sh does on kind, and judges it with path judge. It is a
# check of the G2 path in the lab, not a formal M01 run.
#
#   g2path.sh STAGE OUT
#
# It reverts the lab to its base snapshot, takes the lab lock, sets
# ~/dra-voip-remote/QUIET and waits for the remote gate's jobs to end. It
# loads STAGE's images on cp and both workers and installs the chart with
# witness.source kamailio, relays of protocol 2 and Kamailio on cp at
# 10.77.0.10:5060. The blocks and sets come from a seed, DEMO_SEED or the
# current time, on the workers' lab-media addresses. relay-1 runs on
# worker-a and relay-2 on worker-b; ua-a on ua-1 calls ua-b on ua-2 for
# 20 s, then a RelayDrain drains the relay that carried the call; after
# M20's stop-relay, which ends the relay in the call, OUT keeps its Pod
# and its block's BlockQuarantine instead, with no drain, and path judge
# -stopped judges the run. STAGE
# holds chart/, images/*.oci.tar, images.env (NODE, CONTROLLER, RELAY,
# EXECUTOR, POSTGRES: each image's localhost/dra-voip name), commit and
# bin/ with manifests, nftrules and path. Kamailio's image is the lab
# build's. With bin/g0run in STAGE, g0run lab m01 -g2 places the call, as
# a G0b smoke run, in place of path lab-call, or with G0RUN_VARIANT lab
# variant with its words, as that item's run. OUT gets what path judge
# reads, the other relay's journal as ng-RELAY.journal, Kamailio's Pod
# after the call, verdict.txt and run.json. Once it holds the lock the lab
# is marked to revert, as it will hold the chart; at its end QUIET goes if
# this run set it. DEMO_SEED must be a positive integer.
# Exit status: 0 when the run passed (after M20's stop-relay: the call
# went through the block of the relay Kamailio chose, and the stop ended
# that relay and quarantined its block; G0's oracle judges the call
# itself), 1 when it or its call failed or it stopped, 2 for a usage
# error, 75 when the lab is locked or remote jobs did not drain.

# Commands for the VMs and for wait_for expand there, not here, and
# wait_for calls the waits' functions.
# shellcheck disable=SC2016,SC2317
set -o errexit -o nounset -o pipefail

(($# == 2)) || {
  echo "usage: g2path.sh STAGE OUT" >&2
  exit 2
}
seed=${DEMO_SEED:-$(date +%s)}
# manifests takes seed 0 for the fixed inventory.
[[ $seed =~ ^[1-9][0-9]*$ ]] || {
  echo "g2path.sh: DEMO_SEED $seed is not a positive integer" >&2
  exit 2
}
stage=$(realpath -e "$1") out=$2
mkdir -p "$out/summary"
out=$(realpath -e "$out")
exec 2> >(tee -a "$out/stderr.txt" >&2)
state=${LAB_STATE:-$HOME/dra-voip-lab}
# The home as the remote jobs' working directories name it.
home=$(cd ~ && pwd -P)
build=$state/builds/$(cat "$state/current")
kc=$build/kubeconfig
# cp, worker-a and worker-b on lab-mgmt; the workers on lab-media.
cp=10.78.0.10 a=10.78.0.11 b=10.78.0.12 media_a=10.77.0.11 media_b=10.77.0.12
ssh_opts=(-F none -o BatchMode=yes -o IdentitiesOnly=yes -i "$build/ssh/id_ed25519" -o "UserKnownHostsFile=$build/ssh/known_hosts"
  -o StrictHostKeyChecking=yes -o ConnectTimeout=10 -o ServerAliveInterval=5 -o ServerAliveCountMax=3)

log() { echo "$(date -u +%FT%T.%3NZ) $*" | tee -a "$out/steps.txt" >&2; }
# A hung API server must not hold the lab: no call outlasts the longest wait.
k() { kubectl --kubeconfig "$kc" --request-timeout=6m "$@"; }
on() { ssh "${ssh_opts[@]}" "dravoip@$1" -- "$2"; }
put() { scp -q "${ssh_opts[@]}" "$2" "dravoip@$1:$3"; }
# wait_for runs $2 every 2 s until it succeeds, for at most $1 s.
wait_for() {
  local end=$((SECONDS + $1))
  until eval "$2" >/dev/null 2>&1; do
    ((SECONDS < end)) || { log "not within $1 s: $2"; return 1; }
    sleep 2
  done
}

# images imports STAGE's archives into the containerd of the VM at $1 and
# names each by its digest too, as the chart takes images.
images() {
  local f
  for f in "$stage"/images/*.oci.tar; do put "$1" "$f" /tmp/; done
  on "$1" 'set -e; for f in /tmp/*.oci.tar; do sudo ctr -n k8s.io images import --platform linux/amd64 "$f" >/dev/null; rm "$f"; done
    sudo ctr -n k8s.io images ls | awk '\''$1 ~ /^localhost\/dra-voip\// && $1 !~ /@/ {print $1, $3}'\'' |
    while read -r n d; do sudo ctr -n k8s.io images tag --force "$n" "${n%:*}@$d" >/dev/null; echo "$n $d"; done'
}

# digest prints the digest name of image $1 in list $2.
digest() { awk -v n="$1" '$1 == n {split(n, p, ":"); print p[1] "@" $2}' "$2"; }

# The waits of test/e2e/g2/path.sh.
fenced() {
  k get controlterm kamailio-0 -o json |
    jq -e '.spec.term >= 1 and .status.fenceAck.term == .spec.term and .status.admission == "Open"'
}
acked() {
  k get setauthorities -o json |
    jq -e '.items | length > 0 and all(.status.revision >= .spec.revision and .status.readBack == "Matched")'
}
candidate() {
  k get setauthorities -o json | jq -e --arg c "$1" 'any(.items[];
    .spec.claimUID == $c and .spec.candidate and .status.revision >= .spec.revision and .status.readBack == "Matched")'
}
claim() { k get -n "$1" resourceclaim -o json "$(k get -n "$1" pod "$2" -o jsonpath='{.status.resourceClaimStatuses[0].resourceClaimName}')"; }
relay_log() { k logs -n "$1" "$2" -c relay >"$out/summary/relay-$2.log"; }
carried() { relay_log "$1" "$2" && grep -q 'Confirmed peer address' "$out/summary/relay-$2.log"; }
relay_epoch() { k get relayepochs -o json | jq -e --arg c "$1" 'first(.items[] | select(.spec.claimUID == $c))'; }
relay_ended() { relay_epoch "$1" | jq -e '.status.node.phase == "Ended"'; }
node_pod() { k get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node --field-selector "spec.nodeName=$1" -o name; }
quarantine() {
  k get blockquarantines -o json | jq -e --arg n "$1" --arg b "$2" 'first(.items[] | select(.spec.node == $n and .spec.block == $b))'
}
freed() {
  k logs -n dra-voip-system "$(node_pod "$1")" --all-containers | sed -n 's/^dravoip-event //p' |
    jq -e -s --arg b "$2" '[.[] | select(.kind == "block-state" and .data.block == $b) | .data] |
      (map(.to) | index("Draining")) as $d | $d != null and any(.[$d:][]; .from == "Cooling" and .to == "Available")'
}

# drained is d11.sh's: it waits up to 40 min for the remote gate's jobs.
drained() {
  local n=0
  jobs() {
    for p in $(pgrep -u "$USER"); do
      case $(readlink "/proc/$p/cwd" 2>/dev/null) in
      *" (deleted)") ;;
      "$home"/dra-voip-remote/jobs/*) case $(cat "/proc/$p/comm" 2>/dev/null) in bash | sh | sleep | flock) ;; *) echo "$p" ;; esac ;;
      esac
    done | wc -l
  }
  while [[ $(jobs) != 0 ]]; do
    ((n++ < 240)) || { log "remote jobs did not drain in 40 min"; exit 75; }
    touch ~/dra-voip-remote/QUIET
    sleep 10
  done
  log "remote jobs drained"
}

slices_of() { k get resourceslices -o json | jq --arg n "$1" '[.items[] | select(.spec.nodeName == $n) | .spec.devices[]] | length'; }

# evidence writes the logs and objects that explain the run to OUT.
evidence() {
  local pod node n p c
  collected=1
  k get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node \
    -o jsonpath='{range .items[*]}{.metadata.name} {.spec.nodeName}{"\n"}{end}' |
    while read -r pod node; do
      k logs -n dra-voip-system "$pod" --all-containers >"$out/summary/node-$node.log"
      sed -n 's/^dravoip-event //p' "$out/summary/node-$node.log" >"$out/summary/node-$node-events.jsonl"
    done
  for r in "voip-ns1 relay-1" "voip-ns2 relay-2"; do
    read -r n p <<<"$r"
    [[ -s $out/summary/relay-$p.log ]] || relay_log "$n" "$p" || true
  done
  for c in kamailio executor postgres; do
    k logs -n kamailio deploy/kamailio -c "$c" >"$out/summary/kamailio-$c.log" || true
  done
  k logs -n dra-voip-system deploy/voip-controller >"$out/summary/voip-controller.log" || true
  for c in setauthorities controlterms relayepochs relaydrains blockquarantines; do
    k get "$c" -o json >"$out/$c.json"
  done
  k get pods -A -o wide >"$out/summary/pods.txt"
}

# finish removes QUIET if this run set it, then keeps a run that stops
# early its logs.
finish() {
  [[ -z ${quiet:-} ]] || rm -f ~/dra-voip-remote/QUIET
  [[ -n ${collected:-} ]] || evidence || true
}

labctl=$state/bin/current/labctl
log "revert"
"$labctl" revert -state "$state" >"$out/revert.txt" 2>&1 || {
  grep -q 'the lab is locked' "$out/revert.txt" && { log "the lab is locked"; exit 75; }
  log "revert failed"
  exit 1
}
exec 9>>"$HOME/.dra-voip-lab.lock"
flock -n 9 || { log "the lab is locked"; exit 75; }
printf 'pid %d\ncommand g2path\nstate %s\n' $$ "$state" >"$HOME/.dra-voip-lab.lock"
# The mark first: from here on the lab may hold the chart, and only a
# revert removes the mark, also after a SIGKILL.
printf '{"schema": 1, "runID": "g2path-%s", "reason": "g2path.sh installs the chart", "at": "%s"}\n' \
  "$seed" "$(date -u +%FT%TZ)" >"$build/needs-revert"
trap finish EXIT
[[ -e ~/dra-voip-remote/QUIET ]] || quiet=1
touch ~/dra-voip-remote/QUIET
log "QUIET set"
drained

log "images"
# shellcheck source=/dev/null
. "$stage/images.env"
cp "$stage/images.env" "$stage/commit" "$out/"
images "$cp" >"$out/images-cp.txt"
images "$a" >"$out/images-worker-a.txt"
images "$b" >"$out/images-worker-b.txt"
for w in "$a" "$b"; do on "$w" 'sudo install -d -o root -g root -m 0700 /var/lib/dra-voip'; done

log "the chart, seed $seed"
"$stage/bin/path" lab-ualist >"$out/ua.list"
uuids=$(k get node worker-a -o 'jsonpath={.status.nodeInfo.systemUUID}'),$(k get node worker-b -o 'jsonpath={.status.nodeInfo.systemUUID}')
manifests() { "$stage/bin/manifests" -seed "$seed" -blocks 2 -node worker-a,worker-b -ip "$media_a,$media_b" -machine-uuid "$uuids" "$@"; }
manifests >"$out/manifests.yaml"
jq -n --arg seed "$seed" --arg commit "$(cat "$stage/commit")" \
  '{case: "M01", purpose: "check", judge: "path judge", seed: ($seed | tonumber), commit: $commit}' >"$out/run.json"
manifests -sets >"$out/sets.yaml"
for ns in kamailio voip-ns1 voip-ns2; do k create namespace "$ns"; done
# shellcheck disable=SC2153 # images.env sets them
helm install dra-voip "$stage/chart" --kubeconfig "$kc" --namespace dra-voip-system --create-namespace --wait --timeout 5m \
  --set witness.source=kamailio --set relay.protocol=2 --set 'managedNamespaces={voip-ns1,voip-ns2}' \
  --set "images.node=$(digest "$NODE" "$out/images-worker-a.txt")" \
  --set "images.controller=$(digest "$CONTROLLER" "$out/images-worker-a.txt")" \
  --set "images.executor=$(digest "$EXECUTOR" "$out/images-cp.txt")" \
  --set "images.postgres=$(digest "$POSTGRES" "$out/images-cp.txt")" \
  --set "relay.image=$(digest "$RELAY" "$out/images-worker-a.txt")" \
  --set "relay.rtpengineImage=$(digest localhost/dra-voip/rtpengine:mr26.0.1.30 "$out/images-worker-a.txt")" \
  --set kamailio.listen=10.77.0.10:5060 --set-file "kamailio.uaList=$out/ua.list" >"$out/helm.txt"

log "Kamailio and its executor"
k wait -n kamailio --for=condition=Ready pod -l app.kubernetes.io/name=kamailio --timeout=300s
wait_for 240 fenced
k apply -f "$out/sets.yaml"
wait_for 120 acked

log "the blocks"
for w in worker-a worker-b; do
  ip=$a
  [[ $w == worker-b ]] && ip=$b
  "$stage/bin/nftrules" -node "$w" <"$out/manifests.yaml" >"$out/nft-$w.batch"
  on "$ip" 'sudo nft -c -f -' <"$out/nft-$w.batch"
  on "$ip" 'sudo nft -f -' <"$out/nft-$w.batch"
  on "$ip" 'sudo nft list table inet dravoip' >"$out/nft-$w.txt"
done
k apply -f "$out/manifests.yaml"
for w in worker-a worker-b; do
  wait_for 180 '[[ $(slices_of "$w") == 2 ]]'
done

log "the relays"
# The claims' UIDs, by relay: a stopped relay's claim is gone after the call.
declare -A uids
for r in "voip-ns1 relay-1 worker-a" "voip-ns2 relay-2 worker-b"; do
  read -r n p w <<<"$r"
  jq -n --arg ns "$n" --arg name "$p" --arg node "$w" '{apiVersion: "dra.voip/v1alpha1", kind: "Relay",
    metadata: {name: $name, namespace: $ns}, spec: {nodeNames: [$node]}}' | k create -f -
  wait_for 60 'k get -n "$n" pod "$p"'
  k wait -n "$n" --for=condition=Ready "pod/$p" --timeout=300s
  uids[$p]=$(claim "$n" "$p" | jq -r .metadata.uid)
  wait_for 120 'candidate "${uids[$p]}"'
done
k get endpointownerships -o json >"$out/endpointownerships.json"

log "the call"
call_rc=0
if [[ -x $stage/bin/g0run ]]; then
  # A G0b run of M01 over the G2 path, with G0b's captures, gates and
  # analysis; path judge reads its UAs' outputs as the call's.
  k get relayepochs -o json >"$out/relayepochs.json"
  how=(m01)
  [[ -z ${G0RUN_VARIANT:-} ]] || read -ra how <<<"variant $G0RUN_VARIANT"
  "$stage/bin/g0run" lab "${how[@]}" -state "$state" -out "$out/m01" -lock-fd 9 -g2 "$out" -g2-mark "g2path-$seed" >"$out/g0run.txt" 2>&1 || call_rc=$?
  ln -s m01 "$out/call"
  log "g0run lab ${how[0]}: exit $call_rc"
else
  "$stage/bin/path" lab-call -ssh "$build/ssh" -out "$out/call" || call_rc=$?
  log "lab-call: exit $call_rc"
fi
k get setauthorities -o json >"$out/setauthorities-at-call.json"
k get controlterms -o json >"$out/controlterms-at-call.json"
# The executor's image: its spec names it, its status the digest it ran.
k get pods -n kamailio -l app.kubernetes.io/name=kamailio -o json |
  jq -e '.items | select(length == 1)[0]' >"$out/kamailio-pod-at-call.json"

# M20's stop-relay ends the relay during the call: its block goes to
# quarantine, which v1 does not release in place, so there is no drain.
stopped=
[[ " ${G0RUN_VARIANT:-} " != *" -case M20 "* || " ${G0RUN_VARIANT:-} " != *" -variant stop-relay "* ]] || stopped=1
if [[ -n $stopped ]]; then
  log "the end of the relay that carried the call, stopped in the call"
else
  log "the drain of the relay that carried the call"
fi
relay=
for r in "voip-ns1 relay-1" "voip-ns2 relay-2"; do
  read -r n p <<<"$r"
  if carried "$n" "$p"; then
    [[ -z $relay ]] || { log "both relays carried media of the one call"; exit 1; }
    relay=$r
  fi
done
[[ -n $relay ]] || { log "no relay carried the call's media"; exit 1; }
read -r n p <<<"$relay"
uid=${uids[$p]}
if [[ -n $stopped ]]; then
  # Taken after the call: the run stopped rtpengine, not the Pod.
  k get -n "$n" pod "$p" -o json >"$out/relay-pod.json"
else
  jq -n --arg ns "$n" --arg name "$p" --arg uid "$(k get -n "$n" pod "$p" -o jsonpath='{.metadata.uid}')" \
    --arg user "$(k auth whoami -o jsonpath='{.status.userInfo.username}')" \
    '{apiVersion: "dra.voip/v1alpha1", kind: "RelayDrain", metadata: {name: "path"},
      spec: {target: {relay: {namespace: $ns, name: $name, uid: $uid}}, requester: $user}}' | k create -f -
fi
wait_for 180 'relay_ended "$uid"'
relay_epoch "$uid" >"$out/relayepoch.json"
node=$(jq -r .spec.node "$out/relayepoch.json")
block=$(jq -r .spec.block "$out/relayepoch.json")
if [[ -n $stopped ]]; then
  wait_for 120 'quarantine "$node" "$block"'
  quarantine "$node" "$block" >"$out/blockquarantine.json"
else
  wait_for 120 'freed "$node" "$block"'
fi
ip=$a
[[ $node == worker-b ]] && ip=$b
on "$ip" "sudo cat /var/lib/dra-voip/journal/$uid/ng.journal" >"$out/ng.journal"
# What the other relay's gate did with the call's offers.
for r in "relay-1 $a" "relay-2 $b"; do
  read -r o ip <<<"$r"
  [[ $o == "$p" ]] || on "$ip" "sudo cat /var/lib/dra-voip/journal/${uids[$o]}/ng.journal" >"$out/ng-$o.journal"
done

log "the verdict"
evidence
rc=0
judge=(judge)
[[ -z $stopped ]] || judge=(judge -stopped)
"$stage/bin/path" "${judge[@]}" "$out" >"$out/verdict.txt" || rc=$?
jq -n --arg seed "$seed" --arg commit "$(cat "$stage/commit")" --arg relay "$p" --arg uid "$uid" \
  --arg g2cfg "$(sed -z 's/\n$//' "$stage/chart/files/g2.cfg" | sha256sum | cut -d' ' -f1)" --arg verdict "$(head -1 "$out/verdict.txt")" \
  --argjson callRC "$call_rc" --slurpfile re "$out/relayepoch.json" --slurpfile sa "$out/setauthorities-at-call.json" --slurpfile ct "$out/controlterms-at-call.json" \
  --arg judge "path ${judge[*]}" \
  '{case: "M01", purpose: "check", judge: $judge, seed: ($seed | tonumber), commit: $commit, g2cfgSHA256: $g2cfg,
    allocation: {relay: $relay, claimUID: $uid, node: $re[0].spec.node, block: $re[0].spec.block, epoch: $re[0].spec.epoch},
    setAuthorities: $sa[0].items, controlTerms: $ct[0].items, callExit: $callRC, verdict: $verdict}' >"$out/run.json"
log "done: $(head -1 "$out/verdict.txt")"
# A call whose UAs failed fails the run, whatever path judge read.
((call_rc == 0)) || rc=1
exit "$rc"
