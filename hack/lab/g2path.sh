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
# test/e2e/g2/path.sh does on kind, and judges it with path judge. A
# formal run's verdict is path judge -formal's, which it does not run.
#
#   g2path.sh STAGE OUT
#
# It reverts the lab to its base snapshot, takes the lab lock, sets
# ~/dra-voip-remote/QUIET and waits for the remote gate's jobs to end. It
# loads STAGE's images on cp and both workers and installs the chart with
# witness.source kamailio, relays of protocol 2, voip-controller on cp and
# Kamailio on cp at 10.77.0.10:5060. The blocks and sets come from a seed,
# DEMO_SEED or the current time, on the workers' lab-media addresses. relay-1 runs on
# worker-a and relay-2 on worker-b; ua-a on ua-1 calls ua-b on ua-2 for
# 20 s, then a RelayDrain drains the relay that carried the call; after
# M20's stop-relay, which ends the relay in the call, OUT keeps its Pod
# and its block's BlockQuarantine instead, with no drain, and path judge
# -stopped judges the run. A stop-relay run that stopped no relay is
# drained and judged as after M01. STAGE
# holds chart/, images/*.oci.tar, images.env (NODE, CONTROLLER, RELAY,
# EXECUTOR, POSTGRES: each image's localhost/dra-voip name), commit and
# bin/ with manifests, nftrules and path. Kamailio's image is the lab
# build's. With bin/g0run in STAGE, g0run lab m01 -g2 places the call, as
# a G0b smoke run, in place of path lab-call, or with G0RUN_VARIANT lab
# variant with its words and -seed with the blocks' seed, as that item's
# run; for X01 Kamailio forks the call to ua-b also to ua-d, for N01 and
# N02 ua-a is behind a NAT on ua-1 and Kamailio adds its alias, for N02 it
# takes ua-a's calls from any port, for M15-P2 Kamailio relays UPDATEs
# without SDP, for F05 the call is over SRTP, and for M01-DTLS over
# DTLS-SRTP. The dtls of M19 and of NG15 is such a call too, but Kamailio
# lets a re-INVITE change the codec and restores the call after a rejected
# one, with kamailio.rollback set, on relays with the lab build's RTPengine
# 26.3. OUT gets what
# path judge reads, with each setting of g2.cfg read back before and after
# the call in record/g2/cfg-reads.json, the other relay's journal as ng-RELAY.journal,
# Kamailio's Pod after the call, verdict.txt and run.json, whose case,
# variant and purpose are G0RUN_VARIANT's, or M01, none and check, and which
# for M20 has the relay of each try of ua-a's call. Once it holds the lock
# the lab is marked to revert, as it will hold the chart; at its end QUIET
# goes if this run set it. A formal run stops before the revert, with exit
# status 1, unless STAGE matches its SHA256SUMS. DEMO_SEED must be a
# positive integer.
# G0RUN_VARIANT must not name M04, M10, M11, M16, M17, NG05 or NG11, which have
# drivers and judges of their own, and is one line with -case, -variant and
# -purpose once at most. When the relay does not end within 180 s, or its
# block is not free or in quarantine 180 s later, the run goes on, and path
# judge fails it if OUT does not show them either. G2PATH_WAIT replaces both
# limits.
# Exit status: 0 when the run passed (after M20's stop-relay: the call
# went through the block of the relay Kamailio chose, and the stop ended
# that relay and quarantined its block; after its port-block and N02's
# return-dropped: as M01 but for what the UAs hear; G0's oracle judges the
# call itself), 1 when it or its call failed, it stopped or Kamailio's
# label matches no Pod or more than one, 2 for a usage error, 75 when the
# lab is locked or remote jobs did not drain, and the status of any other
# command that fails.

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
[[ ${G0RUN_VARIANT:-} != *$'\n'* ]] || {
  echo "g2path.sh: G0RUN_VARIANT is more than one line" >&2
  exit 2
}
# variant is G0RUN_VARIANT with each flag as " -flag value": g0run also takes
# --flag and -flag=value, and gets the words without the blanks around them.
variant=" $(sed -E 's/(^|[[:space:]]+)--?([a-z][a-z0-9-]*)(=|[[:space:]]+)/ -\2 /g; s/[[:space:]]+/ /g' <<<"${G0RUN_VARIANT:-}") "
for flag in case variant purpose; do
  [[ $variant != *" -$flag "*" -$flag "* ]] || {
    echo "g2path.sh: G0RUN_VARIANT has -$flag twice" >&2
    exit 2
  }
done
# path judge does not check what these cases add to the path case.
[[ ! $variant =~ " -case "(M04|M10|M11|M16|M17|NG05|NG11)[[:space:]] ]] || {
  echo "g2path.sh: ${BASH_REMATCH[1]} has another driver" >&2
  exit 2
}
stage=$(realpath -e "$1") out=$2
mkdir -p "$out/summary"
out=$(realpath -e "$out")
exec 2> >(tee -a "$out/stderr.txt" >&2)
# shellcheck source=hack/lab/lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
srtp=()
if [[ $variant =~ " -case "(M19|NG15)[[:space:]] ]]; then
  rtpengine_image=$(jq -er 'first(.images[] | select(.name == "rtpengine-26.3")).ref' "$build/images.json" 2>/dev/null) || {
    log "the lab build has no rtpengine-26.3"
    exit 1
  }
  srtp=(--set kamailio.dtls=true --set kamailio.rollback=true --set kamailio.codecChange=true)
fi

# The waits of test/e2e/g2/path.sh, beside lib.sh's.
relay_log() { k logs -n "$1" "$2" -c relay >"$out/summary/relay-$2.log"; }
# carried looks for ua-a, the caller: M20's stop-relay also has ua-c call
# ua-d, by either relay.
carried() { relay_log "$1" "$2" && grep -qF 'Confirmed peer address as 10.77.0.21:' "$out/summary/relay-$2.log"; }
quarantine() {
  k get blockquarantines -o json | jq -e --arg n "$1" --arg b "$2" 'first(.items[] | select(.spec.node == $n and .spec.block == $b))'
}

# journal IP UID FILE copies the gate journal of Claim UID UID from the VM
# at IP to OUT/FILE, its zero blocks as holes; a failed read leaves no FILE.
journal() {
  rm -f "$out/$3"
  on "$1" "sudo cat /var/lib/dra-voip/journal/$2/ng.journal" |
    dd of="$out/$3.part" bs=64K iflag=fullblock conv=sparse status=none || { rm -f "$out/$3.part"; return 1; }
  mv "$out/$3.part" "$out/$3"
}

# evidence writes the logs and objects that explain the run to OUT, and
# last each worker's state.db.
evidence() {
  local pod node n p c f
  collected=1
  k get pods -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node \
    -o jsonpath='{range .items[*]}{.metadata.name} {.spec.nodeName}{"\n"}{end}' |
    while read -r pod node; do
      f=$out/summary/node-$node.log
      # path judge -formal voids path-evidence for a cut log, and still fails
      # the run for what its events show.
      k logs -n dra-voip-system "$pod" --all-containers >"$f" || {
        log "the log of $node was not read to its end"
        mv "$f" "$f.cut"
        f+=.cut
      }
      # Its restart count shows whether an earlier container's log is missing.
      k get pod -n dra-voip-system "$pod" -o json >"$out/summary/node-$node-pod.json"
      sed -n 's/^dravoip-event //p' "$f" >"$out/summary/node-$node-events.jsonl"
    done
  for r in "voip-ns1 relay-1" "voip-ns2 relay-2"; do
    read -r n p <<<"$r"
    [[ -s $out/summary/relay-$p.log ]] || relay_log "$n" "$p" || true
    # Again at the run's end: the carried relay's log then holds the end
    # of the call.
    [[ -s $out/summary/relay-$p-end.log ]] || k logs -n "$n" "$p" -c relay >"$out/summary/relay-$p-end.log" || true
  done
  for c in kamailio executor postgres; do
    k logs -n kamailio deploy/kamailio -c "$c" >"$out/summary/kamailio-$c.log" || true
  done
  sed -n 's/^dravoip-event //p' "$out/summary/kamailio-executor.log" >"$out/summary/kamailio-executor-events.jsonl"
  k logs -n dra-voip-system deploy/voip-controller >"$out/summary/voip-controller.log" || true
  for c in setauthorities controlterms relayepochs relaydrains blockquarantines; do
    k get "$c" -o json >"$out/$c.json"
  done
  k get pods -A -o wide >"$out/summary/pods.txt"
  previous_logs || log "the logs before a restart were not saved"
  node_state "$a" worker-a || log "worker-a's state.db was not copied"
  node_state "$b" worker-b || log "worker-b's state.db was not copied"
}

# finish removes QUIET if this run set it, then keeps a run that stops
# early its logs.
finish() {
  [[ -z ${quiet:-} ]] || rm -f ~/dra-voip-remote/QUIET
  [[ -n ${collected:-} ]] || evidence || true
}

if [[ $variant == *" -purpose formal "* ]] && ! stage_matches; then
  log "the stage does not match its SHA256SUMS"
  exit 1
fi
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
mkdir -p ~/dra-voip-remote
[[ -e ~/dra-voip-remote/QUIET ]] || quiet=1
touch ~/dra-voip-remote/QUIET
log "QUIET set"
drained

g2_images
# The images' build records have the config IDs, images-*.txt only digests.
mkdir -p "$out/image-records"
cp "$stage"/*.json "$out/image-records/"
g2_manifests
# The port that N02's NAT gives ua-a's SIP is not known here: 0 is any.
[[ $variant != *" -case N02 "* ]] || echo "1 10.77.0.21 32 0" >>"$out/ua.list"
# given FLAG DEFAULT prints G0RUN_VARIANT's word for FLAG, or DEFAULT.
given() {
  if [[ $variant =~ " -$1 "([^[:space:]]+) ]]; then echo "${BASH_REMATCH[1]}"; else echo "$2"; fi
}
purpose=$(given purpose check)
# A case without a variant has none in run.json.
which=$(jq -n --arg case "$(given case M01)" --arg variant "$(given variant "")" '{case: $case} + if $variant == "" then {} else {variant: $variant} end')
jq -n --arg seed "$seed" --arg commit "$(cat "$stage/commit")" --arg purpose "$purpose" --argjson which "$which" \
  '$which + {purpose: $purpose, judge: "path judge", seed: ($seed | tonumber), commit: $commit}' >"$out/run.json"
# X01 forks the call to ua-b also to ua-d: Kamailio runs with WITH_FORK,
# and the call's R-URI gets an entry in its htable fork, read back here.
fork=()
[[ $variant != *" -case X01 "* ]] || fork=(--set kamailio.fork=true)
nat=()
[[ ! $variant =~ " -case N0"[12]" " ]] || nat=(--set kamailio.natAlias=true)
# M15-P2's UAs refresh the session by UPDATE.
refresh=()
[[ $variant != *" -case M15-P2 "* ]] || refresh=(--set kamailio.updateRefresh=true)
[[ $variant != *" -case F05 "* ]] || srtp=(--set kamailio.srtp=true)
[[ $variant != *" -case M01-DTLS "* ]] || srtp=(--set kamailio.dtls=true)
# shellcheck disable=SC2153 # images.env sets NODE
g2_chart "$NODE" "${fork[@]}" "${nat[@]}" "${refresh[@]}" "${srtp[@]}"
g2_kamailio
g2_config "$out/record/g2-start"
if ((${#fork[@]})); then
  kam=(k exec -n kamailio deploy/kamailio -c kamailio -- kamcmd)
  if ! "${kam[@]}" htable.sets fork s:sip:ua-b@10.77.0.22 s:sip:ua-d@10.77.0.24 >"$out/fork-set.txt" 2>&1 ||
    ! "${kam[@]}" htable.get fork s:sip:ua-b@10.77.0.22 >"$out/fork.txt" 2>&1 ||
    ! grep -qF 'sip:ua-d@10.77.0.24' "$out/fork.txt"; then
    log "no fork entry for ua-b in Kamailio: $(cat "$out/fork-set.txt" "$out/fork.txt" 2>/dev/null)"
    exit 1
  fi
fi
g2_blocks
g2_relays

log "the call"
call_rc=0
if [[ -x $stage/bin/g0run ]]; then
  # A G0b run of M01 over the G2 path, with G0b's captures, gates and
  # analysis; path judge reads its UAs' outputs as the call's.
  k get relayepochs -o json >"$out/relayepochs.json"
  how=(m01)
  [[ -z ${G0RUN_VARIANT:-} ]] || read -ra how <<<"variant $G0RUN_VARIANT -seed $seed"
  "$stage/bin/g0run" lab "${how[@]}" -state "$state" -out "$out/m01" -lock-fd 9 -g2 "$out" -g2-mark "g2path-$seed" >"$out/g0run.txt" 2>&1 || call_rc=$?
  ln -s m01 "$out/call"
  log "g0run lab ${how[0]}: exit $call_rc"
else
  "$stage/bin/path" lab-call -ssh "$build/ssh" -out "$out/call" || call_rc=$?
  log "lab-call: exit $call_rc"
fi
k get setauthorities -o json >"$out/setauthorities-at-call.json"
k get controlterms -o json >"$out/controlterms-at-call.json"
# The allocation as M21 reads it: evidence writes relayepochs.json again after the drain.
k get relayepochs -o json >"$out/relayepochs-at-call.json"
k get resourceclaims -A -o json >"$out/resourceclaims-at-call.json"
# The executor's image: its spec names it, its status the digest it ran.
pods=$(k get pods -n kamailio -l app.kubernetes.io/name=kamailio -o json)
n=$(jq '.items | length' <<<"$pods")
((n == 1)) || { log "app.kubernetes.io/name=kamailio matches $n Pods in kamailio"; exit 1; }
jq '.items[0]' <<<"$pods" >"$out/kamailio-pod-at-call.json"

# M20 gives up each try of ua-a's call that did not get relay-1, but its
# media shows in the other relay's log.
tries=null
[[ ! -s $out/m01/lab/first-call.json ]] || tries=$(jq -c . "$out/m01/lab/first-call.json")
last=$(jq -r 'last.relay // empty' <<<"$tries")
relay=
for r in "voip-ns1 relay-1" "voip-ns2 relay-2"; do
  read -r n p <<<"$r"
  [[ -z $last || $p == "$last" ]] || continue
  if carried "$n" "$p"; then
    [[ -z $relay ]] || { log "both relays carried media of the one call"; exit 1; }
    relay=$r
  fi
done
[[ -n $relay ]] || { log "no relay carried the call's media"; exit 1; }
read -r n p <<<"$relay"
uid=${uids[$p]}
# M20's stop-relay ends the relay during the call: its block goes to
# quarantine, which v1 does not release in place, so there is no drain. A
# run whose second call did not connect stopped no relay.
stopped=
if [[ $variant == *" -case M20 "* && $variant == *" -variant stop-relay "* ]] &&
  { jq -e 'any(.[]; .kind == "stop-relay" and .observed)' "$out/m01/injections/injections.json" || relay_ended "$uid"; } >/dev/null 2>&1; then
  stopped=1
fi
if [[ -n $stopped ]]; then
  log "the end of $p, stopped in the call"
  # Taken after the call: the run stopped rtpengine, not the Pod.
  k get -n "$n" pod "$p" -o json >"$out/relay-pod.json"
else
  log "the drain of $p, which carried the call"
  # voip-controller deletes the drained relay's Pod, and its log with it.
  k logs -f -n "$n" "$p" -c relay >"$out/summary/relay-$p-end.log" 9>&- &
  endlog=$!
  jq -n --arg ns "$n" --arg name "$p" --arg uid "$(k get -n "$n" pod "$p" -o jsonpath='{.metadata.uid}')" \
    --arg user "$(k auth whoami -o jsonpath='{.status.userInfo.username}')" \
    '{apiVersion: "dra.voip/v1alpha1", kind: "RelayDrain", metadata: {name: "path"},
      spec: {target: {relay: {namespace: $ns, name: $name, uid: $uid}}, requester: $user}}' | k create -f -
fi
# An end that does not come in time is for path judge to fail.
wait_for "${G2PATH_WAIT:-180}" 'relay_ended "$uid"' || true
relay_epoch "$uid" >"$out/relayepoch.json"
if [[ -z $stopped ]]; then
  # Read to its end, the log has the relay's last line. A cut log is put
  # aside, and path judge then voids a formal run.
  end=$out/summary/relay-$p-end.log
  if ! wait "$endlog" || ! grep -q "msg=drained epoch=$(jq -r .spec.epoch "$out/relayepoch.json") " "$end"; then
    log "the log of $p was not read to its end"
    mv "$end" "$end.cut"
  fi
fi
node=$(jq -r .spec.node "$out/relayepoch.json")
block=$(jq -r .spec.block "$out/relayepoch.json")
# dra-voip-node gives a block 120 s to clean and then 30 s to cool.
if [[ -n $stopped ]]; then
  wait_for "${G2PATH_WAIT:-180}" 'quarantine "$node" "$block"' || true
  quarantine "$node" "$block" >"$out/blockquarantine.json" || rm "$out/blockquarantine.json"
else
  wait_for "${G2PATH_WAIT:-180}" 'freed "$node" "$block"' || true
fi
ip=$a
[[ $node == worker-b ]] && ip=$b
journal "$ip" "$uid" ng.journal
# What the other relay's gate did with the call's offers.
for r in "relay-1 $a" "relay-2 $b"; do
  read -r o ip <<<"$r"
  [[ $o == "$p" ]] || journal "$ip" "${uids[$o]}" "ng-$o.journal"
done

g2_config "$out/record/g2" || log "g2.cfg was not read back at the end"
"$stage/bin/path" cfg-reads "$out" || log "record/g2/cfg-reads.json lacks a setting of g2.cfg"

log "the verdict"
# As g2_record: 10 s of clock probes to each VM.
clock_probes "$out" /dev/null || log "a clock probe failed"
evidence
rc=0
judge=(judge)
[[ -z $stopped ]] || judge=(judge -stopped)
# M20's port-block drops ua-a's media, so ua-b does not hear it.
[[ $variant != *" -case M20 "* || $variant != *" -variant port-block "* ]] || judge=(judge -blocked)
# In N02's return-dropped ua-a's NAT drops ua-b's.
[[ $variant != *" -case N02 "* || $variant != *" -variant return-dropped "* ]] || judge=(judge -blocked)
((${#refresh[@]} == 0)) || judge=(judge -refreshed)
# In X01's variant second ua-d answers the forked call; ua-b only rings.
[[ $variant != *" -case X01 "* || $variant != *" -variant second "* ]] || judge=(judge -callee ua-d)
"$stage/bin/path" "${judge[@]}" "$out" >"$out/verdict.txt" || rc=$?
jq -n --arg seed "$seed" --arg commit "$(cat "$stage/commit")" --arg relay "$p" --arg uid "$uid" \
  --arg g2cfg "$(g2cfg_sha256 "$stage/chart/files/g2.cfg")" --arg verdict "$(head -1 "$out/verdict.txt")" \
  --argjson callRC "$call_rc" --slurpfile re "$out/relayepoch.json" --slurpfile sa "$out/setauthorities-at-call.json" --slurpfile ct "$out/controlterms-at-call.json" \
  --arg judge "path ${judge[*]}" --arg purpose "$purpose" --argjson tries "$tries" --argjson which "$which" \
  '$which + {purpose: $purpose, judge: $judge, seed: ($seed | tonumber), commit: $commit, g2cfgSHA256: $g2cfg,
    allocation: {relay: $relay, claimUID: $uid, node: $re[0].spec.node, block: $re[0].spec.block, epoch: $re[0].spec.epoch},
    setAuthorities: $sa[0].items, controlTerms: $ct[0].items, callExit: $callRC, verdict: $verdict} +
    if $tries then {firstCallTries: $tries} else {} end' >"$out/run.json"
log "done: $(head -1 "$out/verdict.txt")"
# A call whose UAs failed fails the run, whatever path judge read.
((call_rc == 0)) || rc=1
exit "$rc"
