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


# Usage: STAGE=DIR GATEFAULT_CASE=M16|NG05|M17 [GATEFAULT_ARM=0] test/e2e/g2/gatefault-lab.sh OUT_DIR
#
# gatefault.sh's run_case on the lab, as the G3 runner runs it with STAGE
# and LAB_STATE set, after hack/lab/g3.sh installed the G2 path with its
# relays, two blocks a worker and relay-faults. R is relay-1 on worker-a,
# running STAGE's RELAY_FAULTS, and relay-2 on worker-b is Kamailio's
# other candidate. The image's files and the commit come from STAGE, and
# the digest from worker-a's containerd, under the name the chart took.
# X is path lab-call's call. Relays run in the host's network, so
# tcpdump runs on worker-a, with its PID in pid_dir there for the exit.

# R's node expands $d and what capture sends it.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

[[ -n ${STAGE:-} && ${GATEFAULT_CASE:-} == @(M16|NG05|M17) && ${GATEFAULT_VARIANT:-} != before-child ]] || {
  echo "usage: STAGE=DIR GATEFAULT_CASE=M16|NG05|M17 [GATEFAULT_ARM=0] gatefault-lab.sh OUT_DIR" >&2
  exit 2
}
# shellcheck source=test/e2e/g2/gatefault.sh
source "$(dirname "${BASH_SOURCE[0]}")/gatefault.sh"
ns=voip-ns1 worker=worker-a worker2=worker-b r_pod=relay-1 pid_dir=/run
helper=$(<"$STAGE/gatefault-hold.sh")
gatefault() { "$STAGE/bin/gatefault" "$@"; }

capture() {
  bg node_sh "$worker" "echo \$\$ >$pid_dir/gatefault-$1.pid; exec tcpdump -i $2 -l -U --immediate-mode -s 0 ${*:3}" \
    >"$out/$1" 2>"$out/$1.stderr"
  at_exit "capture_kill $1"
  await 10 "capture $1" grep -q "listening on" "$out/$1.stderr"
}

capture_kill() {
  node_sh "$worker" "f=$pid_dir/gatefault-$1.pid; [[ ! -s \$f ]] || kill -INT \$(<\$f); rm -f \$f" || true
}

x_start() { "$STAGE/bin/path" lab-call -ssh "$build/ssh" -out "$out/x-$1"; }

# lab_r takes the faults build from STAGE and waits for R.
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
  kc wait -n "$ns" --for=condition=Ready "pod/$r_pod" --timeout=300s || fail "$r_pod is not Ready"
}

# A test that sources this file gets the functions and no run.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

drv_up
mkdir -p "$out/image"
lab_r
run_case
