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
# Relays run in the host's network, so tcpdump runs on worker-a, with its
# PID in pid_dir there for the exit.
#
# M10 needs R as the only candidate while call A lands, so its install
# has no relays: the driver starts R, places A with lab-call -call
# active, and adds relay-2 once R carries A. X is then -call new, 10 s.
#
# M17's before-child variant arms R before it starts, so R is relay-3,
# which the driver adds beside relay-1 on worker-a, and its install has
# three blocks a worker: relay-4 takes the third.

# R's node expands $d and what capture sends it.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

[[ -n ${STAGE:-} && ${GATEFAULT_CASE:-} == @(M10|M11|M16|NG05|M17|NG11) ]] || {
  echo "usage: STAGE=DIR GATEFAULT_CASE=M10|M11|M16|NG05|M17|NG11 [GATEFAULT_VARIANT=V] [GATEFAULT_ARM=0] gatefault-lab.sh OUT_DIR" >&2
  exit 2
}
# shellcheck source=test/e2e/g2/gatefault.sh
source "$(dirname "${BASH_SOURCE[0]}")/gatefault.sh"
ns=voip-ns1 ns2=voip-ns2 worker=worker-a worker2=worker-b r_pod=relay-1 pid_dir=/run cp_ip=10.77.0.10
helper=$(<"$STAGE/gatefault-hold.sh")
[[ -z $bc ]] || r_pod="relay-3"
gatefault() { "$STAGE/bin/gatefault" "$@"; }

capture() {
  bg node_sh "$worker" "echo \$\$ >$pid_dir/gatefault-$1.pid; exec tcpdump -i $2 -l -U --immediate-mode -B 16384 -s 0$(printf ' %q' "${@:3}")" \
    >"$out/$1" 2>"$out/$1.stderr"
  capture_started "$1"
}

capture_signal() { node_sh "$worker" "kill -$2 \$(<$pid_dir/gatefault-$1.pid)"; }

capture_kill() {
  node_sh "$worker" "f=$pid_dir/gatefault-$1.pid; [[ ! -s \$f ]] || kill -INT \$(<\$f); rm -f \$f" || true
}

x_start() {
  local call=() scripts=$here/../../media/sipua/testdata
  if [[ $judged == NG11/early ]]; then
    "$STAGE/bin/sipcase" lab -ssh "$build/ssh" -sipua "$STAGE/bin/sipua" -limit 25s \
      -a "$scripts/ng11-early-ua-a.json" -b "$scripts/ng11-early-ua-b.json" -out "$out/x-$1" >"$out/x-$1.log" 2>&1 &
    placing=("$!")
    return
  fi
  [[ $case_id != M10 ]] || call=(-call new)
  "$STAGE/bin/path" lab-call -ssh "$build/ssh" "${call[@]}" -duration 10s -out "$out/x-$1" >"$out/x-$1.log" 2>&1 &
  placing=("$!")
}

a_start() {
  "$STAGE/bin/path" lab-call -ssh "$build/ssh" -call active -out "$out/call-a" >"$out/call-a.log" 2>&1 &
  placing_a=$!
  await 60 "$r_pod's media of call A" grep -q 'Confirmed peer address' "$out/relay-R.log"
}

r2_add() { g2_relay "$ns2" relay-2 "$worker2" || fail "relay-2 is not a candidate"; }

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
