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

# Usage: F02_VARIANT=cut|force-delete|node-deleted|out-of-service|pod|claim KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/f02lab.sh OUT_DIR 3<LAB_LOCK
#
# F02 on the lab, as test/e2e/g3/f02.sh runs it on kind, on the chart
# that hack/lab/g3.sh installed with one block on each worker. The
# stage's g0run drops worker-a's lab-mgmt traffic both ways for 600 s in
# cut, else 300 s, as one plan. Inside the cut the run waits for worker-a
# to be NotReady and 50 s more, makes the variant's API step (f02lib.sh's
# f02_step), lists the scheduler layer's probes, in cut again once
# relay-a's Pod is evicted, and makes f02-target with relay-a's
# allocation; node-deleted makes it after the cut, once a restart of
# kubelet over ssh has registered Node worker-a again. Over the run
# worker-a writes its relays' PIDs to its serial console every 2 s, and
# every 1 to 2 s whether it reaches kubelet's API server: api.txt keeps
# those lines, and steps.txt the longest run that did not. After the cut
# the run watches for F02_WINDOW seconds, 180 by default. pod and
# claim are F03's: in claim the run then deletes relay-a's Pod and waits
# up to 660 s for relay-a's end on record, and goes on also without it.
# OUT_DIR gets what go run ./test/e2e/g3/cmd/judge F02 (or F03) OUT_DIR
# reads.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$root/hack/lab/lib.sh"
# shellcheck source=test/e2e/g3/f02lib.sh
. "$root/test/e2e/g3/f02lib.sh"
variant=${F02_VARIANT:-cut} window=${F02_WINDOW:-180} cut_for=300
case $variant in
cut) cut_for=600 ;;
force-delete | node-deleted | out-of-service | pod | claim) ;;
*) echo "f02lab.sh: F02_VARIANT is $variant, not cut, force-delete, node-deleted, out-of-service, pod or claim" >&2 && exit 2 ;;
esac
ns=voip-ns1 worker=worker-a worker2=worker-b
# Without k's request timeout, which would end the watches.
kubectl=(kubectl --kubeconfig "$kc")

# f02lib.sh's steps call these as demo.sh has them.
step() { log "$1"; }
fail() {
  log "$*"
  exit 1
}
wait_for() {
  local end=$((SECONDS + $1))
  until "${@:3}" >/dev/null 2>&1; do
    ((SECONDS < end)) || fail "no $2 within $1 s"
    sleep 2
  done
}
mark() { printf '%s\t%s\n' "$1" "$(date +%s.%N)" >>"$out/marks.tsv"; }
add_relay() {
  jq -n --arg ns "$1" --arg name "$2" --arg node "$3" '{apiVersion: "dra.voip/v1alpha1", kind: "Relay",
    metadata: {name: $name, namespace: $ns}, spec: {nodeNames: [$node]}}' | k create -f -
  wait_for 60 "Pod $2 from voip-controller" k get -n "$1" pod "$2"
}
# shellcheck disable=SC2329 # f02_listed calls it too
serial_log() { sudo -n cat -- /var/lib/libvirt/images/dravoip-lab/worker-a-serial.log; }
kubelet_signal() { on "$a" "sudo systemctl kill --signal $1 kubelet"; }

cut=
node_deleted=
# shellcheck disable=SC2329 # the trap calls it
finish() {
  # A subshell forked as a signal came may run the trap too.
  [[ $BASHPID == "$$" ]] || return 0
  # Each step runs, also after one that failed.
  set +o errexit
  # The run's output may be a pipe that no one reads any more.
  exec >>"$out/finish.txt" 2>&1
  # A signal during the cleanup must not stop it halfway.
  trap '' INT TERM HUP
  if [[ -n $cut ]]; then
    kill "$cut" 2>/dev/null || true
    wait "$cut" || true
  fi
  # A run that stopped before the restart below would leave Node worker-a
  # deleted.
  if [[ -n $node_deleted ]]; then
    local end=$((SECONDS + 120))
    until on "$a" true || ((SECONDS >= end)); do sleep 2; done
    on "$a" 'sudo systemctl restart kubelet' || true
  fi
  f02_restore
  on "$a" 'sudo systemctl stop g3-heartbeat g3-api; sudo systemctl stop g3-node-log' || true
}
trap finish EXIT

echo "$variant" >"$out/variant"
k apply -f "$root/test/e2e/g3/f02-binder.yaml"
f02_watches
since=$(date -u +%FT%T.%NZ)
on "$a" 'cat >/tmp/g3-heartbeat.sh' <<'EOF'
pids() { pgrep -d, -x "$1" || [ $? = 1 ] || echo error; }
while :; do
  echo "g3-heartbeat $(date -u +%FT%T.%NZ) voip-relay=$(pids voip-relay) rtpengine=$(pids rtpengine)" >/dev/ttyS0
  sleep 2
done
EOF
on "$a" 'sudo systemd-run --unit=g3-heartbeat sh /tmp/g3-heartbeat.sh'
# Every 1 to 2 s worker-a writes the status of a TCP connect to kubelet's
# API server, HOST:PORT, with a 1 s timeout: 0 when it connected, 124 when
# the timeout ended it.
api=$(on "$a" "sudo sed -n 's|^ *server: https://||p' /etc/kubernetes/kubelet.conf")
[[ $api =~ ^[^:/[:space:]]+:[0-9]+$ ]] || fail "no API server in worker-a's kubelet.conf: $api"
on "$a" 'cat >/tmp/g3-api.sh' <<'EOF'
while :; do
  rc=0
  timeout 1 bash -c 'exec 3<>"/dev/tcp/${1%:*}/${1##*:}"' _ "$1" 2>/dev/null || rc=$?
  echo "g3-api $(date -u +%FT%T.%NZ) $1 $rc" >/dev/ttyS0
  sleep 1
done
EOF
on "$a" "sudo systemd-run --unit=g3-api bash /tmp/g3-api.sh $api"
# The log of dra-voip-node goes with its Pod, which the out-of-service
# taint evicts and a deleted Node takes along. So worker-a holds the log's
# file open, and all of it can be read also once the file is deleted.
f02_timed "$out/node-pods-watch.json" pods -n dra-voip-system --field-selector "spec.nodeName=$worker"
c=$(on "$a" 'sudo crictl ps -q --label io.kubernetes.pod.namespace=dra-voip-system --label io.kubernetes.container.name=node')
[[ $c =~ ^[0-9a-f]+$ ]] || fail "not one dra-voip-node container on $worker: $c"
node_log_file=$(on "$a" "sudo crictl inspect $c" | jq -r .status.logPath)
[[ $node_log_file =~ ^/var/log/pods/[A-Za-z0-9_./-]+\.log$ ]] || fail "no log file of container $c: $node_log_file"
on "$a" "sudo systemd-run --unit=g3-node-log --collect sh -c 'exec 3<$node_log_file && exec sleep infinity'"
f02_relays
wait_for 60 "a heartbeat with relay-a's voip-relay" f02_listed "$since"
held=/proc/$(on "$a" 'systemctl show -p MainPID --value g3-node-log')/fd/3
on "$a" "sudo test -e $held" || fail "worker-a does not hold $node_log_file open"

step "the cut"
jq -n --arg off "${cut_for}s" '{steps: [{id: "cut-worker-a", kind: "port-block", match: "iifname \"lg-worker-a\"", on: "0s", off: $off},
  {id: "cut-worker-a-in", kind: "port-block", match: "oifname \"lg-worker-a\"", on: "0s", off: $off}]}' >"$out/plan.json"
f02_faults -plan "$out/plan.json" -out "$out" -state "$state" -lock-fd 3
start=$(date +%s)
wait_for 120 "worker-a NotReady" notready
sleep 50
if [[ $variant == node-deleted ]]; then node_deleted=1; fi
f02_step "$variant"
f02_probes f02-probe
if [[ $variant == cut ]]; then
  wait_for 420 "relay-a evicted" evicted
  f02_probes f02-probe2
fi
f02_unprobe
if [[ $variant != node-deleted ]]; then f02_target; fi
wait "$cut" || fail "g0run faults: $(tail -1 "$out/faults.txt")"
cut=
mark release

if [[ $variant == node-deleted ]]; then
  # A running kubelet does not register a deleted Node again.
  wait_for 120 "ssh to worker-a" on "$a" true
  on "$a" 'sudo systemctl restart kubelet'
  mark kubelet-restart
  wait_for 120 "Node $worker back" k get node "$worker"
  node_deleted=
  k get node "$worker" -o json >"$out/node-back.json"
  f02_target
fi

step "the window"
sleep "$window"
if [[ $variant == claim ]]; then
  "${kubectl[@]}" delete -n "$ns" pod relay-a --wait=false
  # The run is judged also without relay-a's end or the heartbeat.
  # 60 s more than the judge gives the end, for relay-a to stop.
  (wait_for 660 "relay-a's end on record" f02_ended) || true
  since=$(date -u +%FT%T.%NZ)
  (wait_for 60 "a heartbeat after relay-a's end" f02_listed "$since" '=[0-9,]*$') || true
fi
mark collect
f02_unwatch
f02_collect
# held_at: worker-a's time, and the name that the file has then, with
# " (deleted)" after it once it is deleted. node-stream.txt adds the
# container, and is there only when all of the file was read.
held_at=$(on "$a" "date -u +%FT%T.%NZ; sudo readlink $held" | paste -sd' ') || true
# Without the time, the stream and the tag F, or P for a part of a line.
if on "$a" "sudo cat $held" |
  awk '{ tag = $3; sub(/^[^ ]+ [^ ]+ [^ ]+ /, ""); printf "%s%s", $0, tag == "P" ? "" : "\n" }' >"$out/node-stream.log"; then
  echo "$c $held_at" >"$out/node-stream.txt"
else
  # The last line may be cut: without its end the judge leaves it out.
  truncate -s -1 "$out/node-stream.log"
  log "no whole copy of dra-voip-node's log"
fi
if [[ -n $(node_pod "$worker") ]]; then
  node_log "$worker" --all-containers >"$out/node-after.log"
else
  cp "$out/node-stream.log" "$out/node-after.log"
fi
on "$a" "sudo journalctl -u kubelet --no-pager --since @$start" >"$out/kubelet-worker-a.log" || true
on "$a" "sudo journalctl -u containerd -o cat --no-pager --since @$start" >"$out/containerd-worker-a.log" || true
on "$a" 'sudo systemctl stop g3-heartbeat g3-api' || true
serial_log >"$out/serial-worker-a.log"
grep -aoE 'g3-api [^ ]+ [^ ]+ [0-9]+' "$out/serial-worker-a.log" >"$out/api.txt" || true
log "$(awk '
  $4 != 0 { if (!n++) s = $2; e = $2; next }
  n > m { m = n; ms = s; me = e }
  { n = 0 }
  END {
    if (!NR) { print "no API server probes in the serial log"; exit }
    if (n > m) { m = n; ms = s; me = e }
    print m ? "API server unreachable in " m " probes, " ms " to " me : "API server reachable in every probe"
  }' "$out/api.txt")"
step "done"
