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

# Usage: X03_PLAN=FILE KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/x03seqlab.sh OUT_DIR 3<LAB_LOCK
#
# Sequences 1 to 9 of X03's handover on the lab, on the G2 path that
# hack/lab/g3.sh installed with blocks-on=worker-a. The TestLab tests of
# test/media/kamailiocfg run on cp as the executor's user. The chart's
# executor runs its dravoip_faults build, and its ctl socket is the test's,
# which passes each command on to Kamailio and records it. The leader is the
# test in sequences 2 to 8, two processes of the chart's voip-controller on
# cp in 1, and the chart's Deployment in 9, with SIPp's calls from ua-1 to
# ua-2 over relay-1. Each run of 9 adds a block: install with seed=42 and
# media-ports=128, which leave room for 100. Those of the default width run
# into the gate ports before.
#
# X03_PLAN has the runs in order, a JSON list of slot, sequence, kind and
# timing_seed. X03_SEQUENCES takes some sequences of it, and X03_ROUNDS its
# first rounds. 2 to 8 run first, then 1, then 9. OUT_DIR gets a log of each
# test and seq/<slot>/, with slot.json, the test's steps in observer.log and
# the logs of the executor and Kamailio, which have the commands and the
# replies too. kubelet on cp starts a container again at most 1 s after it
# ended, so that the runs which kill one do not wait for minutes. Revert the
# lab after this.

# shellcheck disable=SC2016 # the VM and wait_for expand them
set -o errexit -o nounset -o pipefail

out=$(realpath -e "$1") stage=${STAGE:?} plan=$(realpath -e "${X03_PLAN:?}")
here=$(dirname "${BASH_SOURCE[0]}")
# shellcheck source=hack/lab/lib.sh
. "$here/../../../hack/lab/lib.sh"
dir=/var/lib/dra-voip-seq
sequences=${X03_SEQUENCES:-1 2 3 4 5 6 7 8 9} rounds=${X03_ROUNDS:-1000000}
[[ $sequences =~ ^[1-9](\ [1-9])*$ && $rounds =~ ^[1-9][0-9]*$ ]] ||
  { echo "x03seqlab.sh: X03_SEQUENCES='$sequences' X03_ROUNDS='$rounds', want sequences 1 to 9 and a number" >&2 && exit 2; }
jq -e --arg s "$sequences" --argjson r "$rounds" 'map(select((.sequence | tostring | IN($s | split(" ")[])) and (.slot[5:] | tonumber) <= $r)) |
  if length > 0 then . else error("no run") end' "$plan" >"$out/plan.json"

log "relay-1"
g2_relay voip-ns1 relay-1 worker-a
set=$(k get setauthorities -o json | jq -er --arg c "${uids[relay-1]}" '[.items[] | select(.spec.claimUID == $c)][0].metadata.name')
k get deployment -n dra-voip-system voip-controller -o json | jq -e '.spec.template.spec.containers[0].args' >"$out/controller-args.json"

log "the files on cp"
on "$cp" "set -e
  sudo groupadd -g 10002 x03seq
  sudo useradd -u 10003 -g 10002 -M x03seq
  sudo install -d $dir
  sudo install -d -o 10003 -g 10002 $dir/executor $dir/ctl $dir/out $dir/tmp
  sudo cp /proc/\$(pgrep -x voip-controller)/exe $dir/voip-controller
  sudo sed -i '/^crashLoopBackOff:/d' /var/lib/kubelet/config.yaml
  echo 'crashLoopBackOff: {maxContainerRestartPeriod: 1s}' | sudo tee -a /var/lib/kubelet/config.yaml >/dev/null
  sudo systemctl restart kubelet
  ssh-keygen -q -t ed25519 -N '' -f /tmp/kubelet-key"
for f in "$stage/bin/kamailiocfg.test" "$stage/bin/dra-voip-plan" "$stage/bin/m04" "$here/x03seqvm.sh" "$here/../../../hack/lab/vm/etcd.sh" \
  "$out/plan.json" "$out/controller-args.json"; do put "$cp" "$f" /tmp/; done
on "$cp" "set -e
  sudo install -m 0755 /tmp/kamailiocfg.test /tmp/dra-voip-plan /tmp/m04 /tmp/x03seqvm.sh /tmp/etcd.sh $dir/
  sudo install -m 0644 /tmp/plan.json /tmp/controller-args.json $dir/
  sudo install -m 0600 /tmp/kubelet-key $dir/
  sudo install -o 10003 -m 0600 /etc/kubernetes/admin.conf $dir/kubeconfig
  sudo ln -s /var/lib/dra-voip-executor $dir/record
  echo $set | sudo tee $dir/set >/dev/null
  echo $a | sudo tee $dir/relay-node >/dev/null
  printf '#!/bin/sh\nexec sudo -n $dir/x03seqvm.sh \"\$@\"\n' | sudo tee $dir/vm >/dev/null
  sudo chmod 0755 $dir/vm
  echo 'x03seq ALL=(root) NOPASSWD: $dir/x03seqvm.sh' | sudo tee /etc/sudoers.d/x03seq >/dev/null"
awk -v n="$a" '$1 == n' "$build/ssh/known_hosts" | on "$cp" "sudo tee $dir/known_hosts >/dev/null"
key=$(on "$cp" 'cat /tmp/kubelet-key.pub' </dev/null)
on "$a" 'cat >>.ssh/authorized_keys' <<<"restrict,command=\"case \$SSH_ORIGINAL_COMMAND in stop|start) exec sudo systemctl \$SSH_ORIGINAL_COMMAND kubelet ;; esac; exit 2\" $key"

log "the executor's fault build, with the test's ctl socket"
# shellcheck source=/dev/null
image=$(. "$stage/images.env" && digest "$EXECUTOR_FAULTS" <(on "$cp" "sudo ctr -n k8s.io images ls | awk '{print \$1, \$3}'" </dev/null))
k get deployment -n kamailio kamailio -o json | jq --arg image "$image" --arg dir "$dir/executor" '.spec.template.spec |= (
  .volumes += [{name: "seq", hostPath: {path: $dir}}] |
  (.containers[] | select(.name == "executor")) |= (.image = $image | .volumeMounts += [{name: "seq", mountPath: "/var/lib/dra-voip"}] |
    .args |= map(if startswith("--ctl=") then "--ctl=/var/lib/dra-voip/ctl" else . end)))' | k replace -f -
pod() { k get pods -n kamailio -l app.kubernetes.io/name=kamailio -o json | jq -er '.items | select(length == 1) | .[0] |
  select(all(.spec.volumes, .status.containerStatuses; . != null) and any(.spec.volumes[]; .name == "seq") and all(.status.containerStatuses[]; .started)) | .metadata.uid'; }
wait_for 300 pod
on "$cp" "sudo mount --bind /var/lib/kubelet/pods/$(pod)/volumes/kubernetes.io~empty-dir/ctl $dir/ctl"

# leaders sets how many voip-controllers the chart's Deployment runs.
leaders() {
  k scale -n dra-voip-system deployment/voip-controller --replicas="$1"
  wait_for 120 '(($(k get pods -n dra-voip-system -l app.kubernetes.io/name=voip-controller -o name | wc -l) == '"$1"'))'
}
# tests TEST runs the plan's slots of TEST.
tests() {
  log "$1"
  on "$cp" "cd $dir && sudo -u x03seq env TMPDIR=$dir/tmp DRAVOIP_SEQ_LAB=$dir \
    ./kamailiocfg.test -test.v -test.timeout ${X03_TIMEOUT:-12h} -test.run '^$1\$'" >"$out/$1.log" 2>&1 </dev/null || rc=$?
}
planned() { jq -e --argjson from "$1" --argjson to "$2" 'any(.[]; .sequence >= $from and .sequence <= $to)' "$out/plan.json" >/dev/null; }
# collect keeps the runs' logs, also when a step between the tests failed.
# shellcheck disable=SC2329 # the trap calls it
collect() {
  local rc=$?
  mkdir "$out/seq"
  on "$cp" "sudo tar -C $dir/out -c ." </dev/null | tar -C "$out/seq" -x || rc=1
  k get controlterms,setauthorities,relayepochs -o json >"$out/objects-after.json" || rc=1
  k get pods -A -o json >"$out/pods-after.json" || rc=1
  log "done, exit $rc"
  exit "$rc"
}

rc=0
trap collect EXIT
leaders 0
if planned 2 8; then tests TestLabSequences; fi
if ((rc == 0)) && planned 1 1; then tests TestLabLeaderResumes; fi
if ((rc == 0)) && planned 9 9; then
  log "voip-controller again, and the calls"
  on "$a" 'sudo systemctl start kubelet' </dev/null
  old=$(k get controlterms kamailio-0 -o json | jq -e .spec.term)
  leaders 1
  # The executor acknowledges the new term once the test relays for it.
  wait_for 120 'k get controlterms kamailio-0 -o json | jq -e ".spec.term > $old"'
  sipp_vms
  sipp_ua "$ua1" uac-seq 10.77.0.21 10.77.0.10:5060 -sf uac.xml -key callee 10.77.0.22:5070 -set media 7 \
    -cid_str "x03-%u@%s" -r 1 -rp 3000 -d 40000 -trace_stat -stf seq.csv -fd 1
  tests TestLabPlanReload
  sipp_answers || rc=1
  on "$ua1" 'sudo podman kill --signal USR1 dravoip-load-uac-seq >/dev/null; sudo podman wait dravoip-load-uac-seq >/dev/null; cat /tmp/load/seq.csv' </dev/null >"$out/calls.csv" || rc=1
  on "$ua1" 'cat /tmp/load/uac-seq.err' </dev/null >"$out/calls.err" || true
fi
((rc == 0))
