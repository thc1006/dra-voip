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


# Usage: STAGE=DIR GATEFAULT_CASE=M10|M11|M16|NG05|M17|NG11 [GATEFAULT_VARIANT=V] [GATEFAULT_ARM=0]
#        test/e2e/g2/gatefault-lab.sh OUT_DIR
#
# gatefault.sh's run_case on the lab, as the G3 runner runs it with STAGE
# and LAB_STATE set, after hack/lab/g3.sh installed the G2 path with its
# relays, two blocks a worker and relay-faults. R is relay-1 on worker-a,
# running STAGE's RELAY_FAULTS, and relay-2 on worker-b is Kamailio's
# other candidate. The image's files and the commit come from STAGE, and
# the digest from worker-a's containerd, under the name the chart took.
# X is path lab-call's call, and in NG11's early variant sipcase lab's.
#
# With G3_PURPOSE=formal, as the G3 runner sets it with the rest of G3_*,
# M11, M16, NG05, M17's replaced variant and NG11's delete-delay and
# tombstone place X in one formal run of g0run, x-1, which calls until the
# first offer goes to R, with a netem delay of 150 ms and a jitter of 70 ms,
# and G0's oracle judges it. A check with GATEFAULT_NETEM=1 does the same.
# X of NG11's early variant is never answered, so it has no media to judge.
#
# M11's run of g0run starts before R's drain is held, and calls once x-ready
# is there.
#
# M10 needs R as the only candidate while call A lands, so its install
# has no relays: the driver starts R, places A with lab-call -call
# active, and adds relay-2 once R carries A. X is then -call new, 10 s.
# Its formal run of g0run, call-a, has both calls and needs both relays from
# its start: it calls A until R takes it, and X once x-ready is there.
# Kamailio waits 5 s for the reply to an offer, and R's node reads a drain
# every 5 s, so in the planned variant X's offer comes 4.2 s before that.
#
# M17's before-child variant arms R before it starts, so R is relay-3,
# which the driver adds beside relay-1 on worker-a, and its install has
# three blocks a worker: relay-4 takes the third.

# R's node expands $d and what capture sends it.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

# M05 has a driver of its own, m05lab.sh, which sources this file.
[[ -n ${STAGE:-} && (${GATEFAULT_CASE:-} == @(M10|M11|M16|NG05|M17|NG11) || ${GATEFAULT_CASE:-} == M05 && ${BASH_SOURCE[0]} != "$0") ]] || {
  echo "usage: STAGE=DIR GATEFAULT_CASE=M10|M11|M16|NG05|M17|NG11 [GATEFAULT_VARIANT=V] [GATEFAULT_ARM=0] gatefault-lab.sh OUT_DIR" >&2
  exit 2
}
# shellcheck source=test/e2e/g2/gatefault.sh
source "$(dirname "${BASH_SOURCE[0]}")/gatefault.sh"
ns=voip-ns1 ns2=voip-ns2 worker=worker-a worker2=worker-b r_pod=relay-1 cp_ip=10.77.0.10
helper=$(<"$STAGE/gatefault-hold.sh")
x_formal=()
if [[ -z $bc && $judged != @(M05|NG11/early) && (${G3_PURPOSE:-} == formal || -n ${GATEFAULT_NETEM:-}) ]]; then
  x_formal=(-case "$case_id" -purpose formal -oracle "$approved_oracle" -plan "$(dirname "$out")/plan.json"
    -seed "${G3_SEED:?}" -series "${G3_SERIES:?}" -attempt "${G3_ATTEMPT:?}" -netem-delay-ms 150 -netem-jitter-ms 70)
  [[ $case_id != M17 ]] || x_formal+=(-variant replaced)
  [[ $case_id != @(M10|NG11) ]] || x_formal+=(-variant "$GATEFAULT_VARIANT")
  [[ $case_id != @(M10|M11) ]] || x_formal+=(-ready "$out/x-ready")
  # g0run calls up to 8 times itself, after it set up its captures and netem.
  x_tries=1 hit_limit=900
fi
[[ -z $bc ]] || r_pod="relay-3"
gatefault() { "$STAGE/bin/gatefault" "$@"; }

# formal_call NAME DURATION places g0run's call NAME in the background, in a
# process group of its own, which calls_stop ends.
formal_call() {
  # shellcheck disable=SC2034 # g2_call reads it
  stage=$STAGE
  set -m
  g2_call "$1" "$2" "${x_formal[@]}" </dev/null &
  set +m
}

# call_await PID WHAT CMD... waits up to hit_limit seconds until CMD succeeds,
# as long as formal call PID runs.
call_await() {
  local end=$((SECONDS + hit_limit))
  until "${@:3}"; do
    kill -0 "$1" 2>/dev/null || fail "g0run ended without $2"
    ((SECONDS < end)) || fail "no $2 within $hit_limit s"
    sleep 0.2
  done
}

# round_wait waits until an X that starts now has its offer at R's gate
# 4.2 s before one of the rounds 5 s apart of R's node, which alone write a
# heartbeat. The offer came 2.7 s after x-ready in two runs.
round_wait() {
  local at left
  at=$(node_log "$worker" --tail=200 | sed -n 's/.*"realtime":\([0-9]*\),"kind":"external-lock".*"holder":"heartbeat".*/\1/p' | tail -n 1)
  [[ -n $at ]] || fail "$worker's node logged no heartbeat"
  left=$((5000000000 - ($(date +%s%N) - at + 6900000000) % 5000000000))
  sleep "$(printf '%d.%09d' $((left / 1000000000)) $((left % 1000000000)))"
}

x_start() {
  local call=() scripts=$here/../../media/sipua/testdata
  if [[ $judged == NG11/early ]]; then
    "$STAGE/bin/sipcase" lab -ssh "$build/ssh" -sipua "$STAGE/bin/sipua" -limit 25s \
      -a "$scripts/ng11-early-ua-a.json" -b "$scripts/ng11-early-ua-b.json" -out "$out/x-$1" >"$out/x-$1.log" 2>&1 &
    placing=("$!")
    return
  fi
  if ((${#x_formal[@]})) && [[ $case_id == @(M10|M11) ]]; then
    if [[ $case_id == M10 ]]; then placing=("$placing_a"); elif ((${#placing[@]} == 0)); then x_ahead; fi
    [[ $case_id != M10 || $GATEFAULT_VARIANT != planned ]] || round_wait
    touch "$out/x-ready"
    return
  fi
  if ((${#x_formal[@]})); then
    formal_call "x-$1" 20s
    placing=("$!")
    return
  fi
  [[ $case_id != M10 ]] || call=(-call new)
  "$STAGE/bin/path" lab-call -ssh "$build/ssh" "${call[@]}" -duration 10s -out "$out/x-$1" >"$out/x-$1.log" 2>&1 &
  placing=("$!")
}

x_ahead() {
  [[ $case_id == M11 ]] && ((${#x_formal[@]})) || return 0
  formal_call x-1 20s
  placing=("$!")
  call_await "${placing[0]}" x-ready.wait test -e "$out/x-ready.wait"
}

a_start() {
  if ((${#x_formal[@]})); then
    r2_add
    # g0run adds 95 s for the tries of X.
    formal_call call-a 60s
    placing_a=$!
    call_await "$placing_a" "$r_pod's media of call A" grep -q 'Confirmed peer address' "$out/relay-R.log"
    return
  fi
  "$STAGE/bin/path" lab-call -ssh "$build/ssh" -call active -out "$out/call-a" >"$out/call-a.log" 2>&1 &
  placing_a=$!
  await 60 "$r_pod's media of call A" grep -q 'Confirmed peer address' "$out/relay-R.log"
}

r2_add() {
  [[ -z ${r2_added:-} ]] || return 0
  g2_relay "$ns2" relay-2 "$worker2" || fail "relay-2 is not a candidate"
  r2_added=1
}

r_drain() {
  jq -n --arg ns "$ns" --arg name "$r_pod" --arg uid "$(kc get -n "$ns" pod "$r_pod" -o jsonpath='{.metadata.uid}')" \
    --arg user "$(kc auth whoami -o jsonpath='{.status.userInfo.username}')" \
    '{apiVersion: "dra.voip/v1alpha1", kind: "RelayDrain", metadata: {name: "gatefault"},
      spec: {target: {relay: {namespace: $ns, name: $name, uid: $uid}}, requester: $user}}' | kc create -f - >/dev/null
}

# lab_r takes the faults build from STAGE and waits for R, which
# before-child starts: armed and held, or in its control run as it is.
lab_r() {
  local image
  step "the faults build of the stage, and R"
  # shellcheck disable=SC1091 # the stage's
  image=$(. "$STAGE/images.env" && echo "${RELAY_FAULTS:-}")
  [[ -n $image ]] || fail "$STAGE/images.env has no RELAY_FAULTS"
  cp "$STAGE/relay-faults/voip-relay" "$STAGE/relay-faults/sbom.txt" "$out/image/"
  node_sh "$worker" "ctr -n k8s.io images ls | awk '\$1 == \"$image\" {print \$3}'" >"$out/image/digest"
  [[ -s $out/image/digest ]] || fail "$worker has no image $image"
  cp "$STAGE/commit" "$out/commit"
  if [[ -n $bc ]]; then
    [[ $arm == 0 ]] || {
      held_r
      return
    }
    add_relay "$ns" "$r_pod" "$worker"
  fi
  kc wait -n "$ns" --for=condition=Ready "pod/$r_pod" --timeout=300s || fail "$r_pod is not Ready"
}

# A test that sources this file gets the functions and no run.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

drv_up
mkdir -p "$out/image"
[[ $case_id != M10 ]] || g2_relay "$ns" "$r_pod" "$worker" || fail "$r_pod is not a candidate"
lab_r
run_case
