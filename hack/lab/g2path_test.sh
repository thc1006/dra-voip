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

# g2path_test.sh checks g2path.sh's refusals, its lab lock and QUIET, and
# a whole run against fakes of kubectl, helm, ssh, scp, labctl and the
# stage's tools.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
T=$(mktemp -d)
holder=
trap '[[ -z $holder ]] || kill "$holder"; rm -rf "$T"' EXIT
# shellcheck source=hack/lib/selftest.sh
source "$root/hack/lib/selftest.sh"
H=$T/home
export HOME=$H LAB_STATE=$T/state
mkdir -p "$H/dra-voip-remote" "$T/bin" "$T/stage/bin" "$T/stage/images" "$T/stage/chart/files" \
  "$T/state/builds/b1/ssh" "$T/state/bin/current"
echo b1 >"$T/state/current"
touch "$T/state/builds/b1/kubeconfig"

# lock_holders prints the processes that have the lab lock's file open.
lock_holders() {
  local fd
  find /proc/[0-9]*/fd -lname "$H/.dra-voip-lab.lock" 2>/dev/null |
    while read -r fd; do
      echo "lab lock open: $fd $(tr '\0' ' ' <"${fd%/fd/*}/cmdline")"
    done || true
}

# stage_sums writes the stage's SHA256SUMS, as g2stage.sh does.
stage_sums() {
  (cd "$T/stage" && find . -type f ! -name SHA256SUMS -printf '%P\0' | sort -z | xargs -0r sha256sum >"$T/sums")
  mv "$T/sums" "$T/stage/SHA256SUMS"
}

# g2path RUN [ARG...] runs g2path.sh with its stdin closed and puts its
# exit status in rc. After an exit 75 it also runs lock_holders.
g2path() {
  rc=0
  rm -f "$T/called" "$T/reads" "$T/drained"
  [[ -n ${KEEP_SUMS:-} ]] || stage_sums
  # cat ends only after the script's stderr tee, which outlives the script.
  PATH=$T/bin:$PATH timeout -k 5 120 "$root/hack/lab/g2path.sh" "$@" 2>&1 </dev/null | cat >"$T/out" || rc=$?
  ((rc != 75)) || lock_holders >&2
}

# A usage error exits 2 and makes no OUT.
for args in "" "$T/stage" "$T/stage $T/run extra"; do
  # shellcheck disable=SC2086 # the words are the arguments
  g2path $args
  if ((rc != 2)) || ! grep -q '^usage: g2path.sh ' "$T/out" || [[ -e $T/run ]]; then
    fail "g2path.sh $args: exit $rc, $(cat "$T/out")"
  fi
done
DEMO_SEED=0 g2path "$T/stage" "$T/run"
if ((rc != 2)) || [[ -e $T/run ]]; then fail "seed 0: exit $rc, $(cat "$T/out")"; fi
# The cases that have other drivers, as g0run's flags may name them.
for v in "-case M04 -variant main" "-variant main -case  M04" "--case M10" -case=M11 --case=M16 "-case M17" "-case NG05" "-case NG11 -variant tombstone"; do
  [[ $v =~ M[01][0-9]|NG[01][0-9] ]]
  G0RUN_VARIANT="$v -purpose formal" g2path "$T/stage" "$T/run"
  if ((rc != 2)) || ! grep -qx "g2path.sh: ${BASH_REMATCH[0]} has another driver" "$T/out" || [[ -e $T/run ]]; then
    fail "$v: exit $rc, $(cat "$T/out")"
  fi
done
# g0run takes the last of two flags, and the script passes it one line.
while IFS='|' read -r v why; do
  G0RUN_VARIANT=$(printf '%b' "$v") g2path "$T/stage" "$T/run"
  if ((rc != 2)) || ! grep -qx "g2path.sh: G0RUN_VARIANT $why" "$T/out" || [[ -e $T/run ]]; then
    fail "$v: exit $rc, $(cat "$T/out")"
  fi
done <<'EOF'
-case M01 -purpose formal --case=M15-P2|has -case twice
-variant=first -case X01 -variant second|has -variant twice
-purpose check -case M01 -purpose=formal|has -purpose twice
-case M01\n-purpose formal|is more than one line
EOF

# labctl revert takes the lab lock, as the real one does.
cat >"$T/state/bin/current/labctl" <<'SH'
#!/bin/bash
exec 8>>"$HOME/.dra-voip-lab.lock"
flock -n 8 || { echo "labctl: the lab is locked ($HOME/.dra-voip-lab.lock)"; exit 1; }
echo "$@" >>"$HOME/reverts"
SH
chmod +x "$T/state/bin/current/labctl"

# A lab lock that another process holds: exit 75, and its QUIET stays.
touch "$H/dra-voip-remote/QUIET"
timeout -k 5 60 flock "$H/.dra-voip-lab.lock" sleep 60 &
holder=$!
for _ in $(seq 50); do
  flock -n "$H/.dra-voip-lab.lock" true || break
  sleep 0.1
done
g2path "$T/stage" "$T/run" 2>"$T/holders"
((rc == 75)) || fail "with the lock held: exit $rc, $(cat "$T/out")"
grep -q 'lab lock open: .* sleep 60' "$T/holders" || fail "with the lock held: no holder in '$(cat "$T/holders")'"
[[ -e $H/dra-voip-remote/QUIET ]] || fail "with the lock held: QUIET removed"
grep -q 'the lab is locked' "$T/run/steps.txt" || fail "with the lock held: no step says so"
kill "$holder"
wait "$holder" || true
holder=
rm "$H/dra-voip-remote/QUIET"

# The fakes of a whole run: relay-1 carries the call and drains.
for t in kubectl helm ssh scp; do ln -s fake "$T/bin/$t"; done
cat >"$T/bin/fake" <<'SH'
#!/bin/bash
# The fake of kubectl, helm, ssh and scp for g2path_test.sh.
a="$*"
case ${0##*/} in
helm)
  echo "$a" >>"$T/helm.args"
  # A helm that hangs, as one does on an API server that does not answer.
  [[ -z ${FAKE_HELM_HANG:-} ]] || { echo $$ >"$T/helm.pid"; exec timeout -k 5 120 sleep 120; }
  ;;
scp) ;;
ssh)
  cmd=${*: -1}
  in=$(cat | sha256sum | cut -c1-64)
  echo "ssh ${*: -3:1} $in $cmd" >>"$T/ssh.log"
  echo "ssh ${*: -3:1} $cmd" >>"$T/seq.log"
  # FAKE_FAIL_STEP fails that step on worker-a; with FAKE_NO_NODE worker-b
  # runs no dra-voip-node container.
  [[ -z ${FAKE_FAIL_STEP:-} || ${*: -3:1} != *.11 || $cmd != *"$FAKE_FAIL_STEP"* ]] || exit 1
  case $cmd in
  # Worker-a runs two node containers.
  *"crictl ps -q"*) [[ -n ${FAKE_NO_NODE:-} && ${*: -3:1} == *.12 ]] || printf 'c1\nc2\n' ;;
  # cp's digests differ, so the install shows which list each comes from.
  *"images import"*)
    d=0123
    [[ ${*: -3:1} != *.10 ]] || d=c0c0
    sed "s/^[A-Z]*=//; s/\$/ sha256:$d/" "$T/stage/images.env"
    printf '%s sha256:%s\n' localhost/dra-voip/rtpengine:mr26.0.1.33 "$d" localhost/dra-voip/rtpengine-26.3:t "$d"
    ;;
  *"list table inet dravoip"*) echo "table inet dravoip {}" ;;
  # A journal is its first line and 1 MiB of zeros; a failed read ends
  # after its first line.
  */ng.journal)
    j=${cmd#*journal/} && echo "journal of ${j%%/*} on ${*: -3:1}"
    [[ -z ${FAKE_JOURNAL_FAIL:-} || $j != uid-relay-2/* ]] || exit 255
    head -c 1M /dev/zero ;;
  # With FAKE_STATE_FAIL worker-a's copy fails and worker-b's state.db
  # changes after its copy.
  *"cat /var/lib/dra-voip/state.db"*) [[ -z ${FAKE_STATE_FAIL:-} || ${*: -3:1} != *.11 ]] || exit 1; printf db ;;
  *"sha256sum /var/lib/dra-voip/state.db"*)
    s=$(printf db | sha256sum | cut -c1-64)
    [[ -z ${FAKE_STATE_FAIL:-} ]] || s=$(printf other | sha256sum | cut -c1-64)
    echo "$s  /var/lib/dra-voip/state.db" ;;
  esac
  ;;
kubectl)
  echo "$a" >>"$T/kubectl.args"
  echo "kubectl $a" >>"$T/seq.log"
  # An API server that stops answering while the evidence is collected.
  [[ -z ${FAKE_KUBECTL_HANG:-} || $a != *"get pods -A -o wide"* ]] || { echo $$ >"$T/kubectl.pid"; exec timeout -k 5 120 sleep 120; }
  case $a in
  *InternalIP*) n=${a#*get node } && echo "ip-${n%% *}" ;;
  *"get node worker-"*) echo "uuid" ;;
  # FAKE_FORK=refused: Kamailio refuses the fork entry; lost: it takes it
  # but does not keep it.
  # FAKE_NO_CFG: Kamailio's Pod does not answer after the drain.
  *"cat /cfg/g2.cfg"*) [[ -z ${FAKE_NO_CFG:-} || ! -e $T/drained ]] || exit 1; echo debug=2 ;;
  *"kamcmd cfg.get"*) printf '%s\t2 \n' "${a##* }" ;;
  *"kamcmd htable.sets fork"*) echo "${a#*kamcmd }" >>"$T/fork.args"; [[ ${FAKE_FORK:-} != refused ]] || exit 1 ;;
  *"kamcmd htable.get fork"*) echo "${a#*kamcmd }" >>"$T/fork.args"; [[ ${FAKE_FORK:-} == lost ]] || echo '{ item: { value: sip:ua-d@10.77.0.24 } }' ;;
  *"create -f -"* | *"apply -f -"*)
    in=$(cat)
    echo "$in" >>"$T/created"
    [[ $in != *'"kind": "RelayDrain"'* ]] || touch "$T/drained" ;;
  *"get controlterm kamailio-0 -o json"*) echo '{"spec": {"term": 1}, "status": {"fenceAck": {"term": 1}, "admission": "Open"}}' ;;
  *"get setauthorities -o json"*)
    echo '{"items": [{"spec": {"claimUID": "uid-relay-1", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}},
      {"spec": {"claimUID": "uid-relay-2", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}]}' ;;
  *"get resourceslices -o json"*)
    echo '{"items": [{"spec": {"nodeName": "worker-a", "devices": [{}, {}]}}, {"spec": {"nodeName": "worker-b", "devices": [{}, {}]}}]}' ;;
  # A stopped relay's Pod is terminal and its claim goes after the call.
  *resourceClaimStatuses*) [[ ! -e $T/called ]] || { echo "NotFound" >&2; exit 1; }; p=${a#* pod }; echo "claim-${p%% *}" ;;
  *"resourceclaim -o json claim-"*) echo "{\"metadata\": {\"uid\": \"uid-${a##*claim-}\"}}" ;;
  # voip-controller deletes the drained relay's Pod.
  *"logs -n voip-ns1 relay-1 -c relay"*) [[ ! -e $T/drained ]] || exit 1; echo "Confirmed peer address as 10.77.0.21:4000" ;;
  *"logs -f -n voip-ns1 relay-1 -c relay"*) echo "Confirmed peer address"; [[ -n ${FAKE_CUT_LOG:-} ]] || echo "level=INFO msg=drained epoch=e1 seq=7" ;;
  *"logs -n voip-ns2 relay-2 -c relay"*) [[ -z ${FAKE_PEER2:-} ]] || echo "Confirmed peer address as $FAKE_PEER2:4000" ;;
  *"logs -n kamailio deploy/kamailio -c executor"*) echo 'dravoip-event {"kind": "fence-ack"}' ;;
  *"jsonpath={.metadata.uid}"*) echo "pod-uid" ;;
  *"auth whoami"*) echo "admin" ;;
  # FAKE_SERVING=N: the first N reads after the call have no ended epoch,
  # unless there is a RelayDrain.
  *"get relayepochs -o json"*)
    p=Ended
    if [[ -n ${FAKE_SERVING:-} && -e $T/called ]] && ! grep -q RelayDrain "$T/created"; then
      echo >>"$T/reads"
      (($(wc -l <"$T/reads") > FAKE_SERVING)) || p=Serving
    fi
    [[ -z ${FAKE_STUCK:-} ]] || p=Draining
    echo '{"items": [{"spec": {"claimUID": "uid-relay-1", "node": "worker-a", "block": "b0", "epoch": "e1"}},
      {"spec": {"claimUID": "uid-relay-2", "node": "worker-b", "block": "b0", "epoch": "e2"}}]}' |
      jq --arg p "$p" '.items[].status.node.phase = $p' ;;
  *"get resourceclaims -A -o json"*) echo '{"items": [{"metadata": {"uid": "uid-relay-1"}}]}' ;;
  *"--field-selector spec.nodeName="*) echo "pod/node-a" ;;
  *"logs -n dra-voip-system pod/node-a"*)
    for m in Serving:Draining Draining:Cleaning Cleaning:Cooling ${FAKE_COOLING:-Cooling:Available}; do
      echo "dravoip-event {\"kind\": \"block-state\", \"data\": {\"block\": \"b0\", \"from\": \"${m%:*}\", \"to\": \"${m#*:}\"}}"
    done ;;
  *"range .items"*) echo "node-a worker-a" ;;
  *"logs -n dra-voip-system node-a --all-containers"*)
    echo 'dravoip-event {"kind": "node-start"}'
    [[ -z ${FAKE_CUT_NODE_LOG:-} ]] || exit 1 ;;
  *"get pod -n dra-voip-system node-a -o json"*) echo '{"metadata": {"name": "node-a"}}' ;;
  *"get pods -n kamailio -l app.kubernetes.io/name=kamailio -o json"*)
    jq -n --argjson n "${FAKE_KAMAILIO_PODS:-1}" '{items: [range($n) | {metadata: {name: "kamailio-\(.)"}}]}' ;;
  *"get blockquarantines -o json"*) [[ -z ${FAKE_NO_QUARANTINE:-} ]] || { echo '{"items": []}'; exit 0; }; echo '{"items": [{"spec": {"node": "worker-a", "block": "b0", "reason": "UnplannedEnd"}}]}' ;;
  *"-o json"*) echo '{"items": []}' ;;
  esac
  ;;
esac
exit 0
SH
sed -i "2a T=$T" "$T/bin/fake"
chmod +x "$T/bin/fake"
# shellcheck disable=SC2016 # the fakes' own expansions
printf '#!/bin/sh\ncase $1 in lab-ualist) echo "1 10.77.0.21 32 5060" ;; lab-call) touch "%s/called"; exit ${FAKE_CALL_RC:-0} ;; cfg-reads) echo "$*" >"%s/cfg-reads.args" ;; judge) echo "$*" >"%s/judge.args"; echo "path: PASS" ;; esac\n' "$T" "$T" "$T" >"$T/stage/bin/path"
printf '#!/bin/sh\necho "kind: EndpointOwnership"\n' >"$T/stage/bin/manifests"
# shellcheck source=hack/lab/fakeprobes.sh
source "$root/hack/lab/fakeprobes.sh"
fake_probes "$T/bin/sleep" "$T/stage/bin/probe" "$T/probe.args"
# shellcheck disable=SC2016
printf '#!/bin/sh\ncat >/dev/null\necho "table inet dravoip { comment \\"$2\\" }"\n' >"$T/stage/bin/nftrules"
chmod +x "$T/stage/bin/"*
printf 'NODE=localhost/dra-voip/dra-voip-node:t\nCONTROLLER=localhost/dra-voip/voip-controller:t\nRELAY=localhost/dra-voip/voip-relay:t\nEXECUTOR=localhost/dra-voip/voip-kamailio-executor:t\nPOSTGRES=localhost/dra-voip/postgres:t\n' >"$T/stage/images.env"
touch "$T/stage/images/x.oci.tar"
# The chart's template drops g2.cfg's final newline: the Pod runs "cfg".
printf 'cfg\n' >"$T/stage/chart/files/g2.cfg"
echo c0ffee >"$T/stage/commit"
echo '{"imageID": "sha256:1"}' >"$T/stage/voip-relay.json"

# A run that passes: each nft of a worker reads the whole batch, run.json
# keeps the seed, the lab is marked to revert and its QUIET goes. A
# remote job of another home does not hold it back.
mkdir -p "$T/other/dra-voip-remote/jobs/j"
(cd "$T/other/dra-voip-remote/jobs/j" && exec timeout -k 5 300 tail -f /dev/null) &
holder=$!
: >"$T/helm.args"
: >"$T/kubectl.args"
: >"$T/seq.log"
: >"$T/probe.args"
DEMO_SEED=7 g2path "$T/stage" "$T/ok"
cmp "$T/stage/voip-relay.json" "$T/ok/image-records/voip-relay.json" || fail "OUT lacks the image's build record"
kill "$holder"
wait "$holder" || true
holder=
((rc == 0)) || fail "a passing run: exit $rc, $(tail -5 "$T/out")"
grep -q '"kind": "RelayDrain"' "$T/created" || fail "a passing run: no RelayDrain"
for w in worker-a worker-b; do
  batch=$(sha256sum <"$T/ok/nft-$w.batch" | cut -c1-64)
  n=$(grep -cE " $batch sudo nft (-c )?-f -$" "$T/ssh.log" || true)
  ((n == 2)) || fail "$w: $n nft calls read the whole batch, want 2: $(grep nft "$T/ssh.log")"
done
# The relays' logs after they ended, and the executor's events.
for p in relay-1 relay-2; do
  [[ -e $T/ok/summary/relay-$p-end.log ]] || fail "no log of $p after its end"
done
grep -q 'msg=drained epoch=e1' "$T/ok/summary/relay-relay-1-end.log" || fail "relay-1's log after its end: $(cat "$T/ok/summary/relay-relay-1-end.log")"
[[ $(cat "$T/ok/summary/kamailio-executor-events.jsonl") == '{"kind": "fence-ack"}' ]] ||
  fail "executor events: $(cat "$T/ok/summary/kamailio-executor-events.jsonl")"
[[ $(jq -r .metadata.name "$T/ok/summary/node-worker-a-pod.json") == node-a ]] || fail "dra-voip-node's Pod on worker-a: $(cat "$T/ok/summary/node-worker-a-pod.json")"
# Each worker's state.db, after the last API read, with kubelet and then
# dra-voip-node stopped, and the VM's SHA-256 read after the copy.
for ip in 10.78.0.11 10.78.0.12; do
  steps=$(grep "^ssh dravoip@$ip .*\(stop kubelet\|crictl stop\|state.db\)" "$T/seq.log" |
    sed -E 's/.* (stop kubelet|crictl stop|cat|sha256sum)( .*)?$/\1/' | uniq | tr '\n' ' ' || true)
  [[ $steps == "stop kubelet crictl stop cat sha256sum " ]] || fail "$ip's state.db: $steps"
done
last=$(grep -n '^kubectl ' "$T/seq.log" | tail -1 | cut -d: -f1)
first=$(grep -n 'stop kubelet' "$T/seq.log" | head -1 | cut -d: -f1)
((first > last)) || fail "kubelet stopped at line $first of seq.log, before the last kubectl call at $last"
for w in worker-a worker-b; do
  [[ $(cat "$T/ok/state-$w.db") == db && $(cat "$T/ok/state-$w.db.sha256") == $(printf db | sha256sum | cut -c1-64) ]] ||
    fail "no state.db of $w"
done
if grep -q 'state.db\|differs' "$T/ok/steps.txt"; then fail "state.db: $(grep 'state.db\|differs' "$T/ok/steps.txt")"; fi
# Clock probes to each VM, then their sleep 10, as g2_record takes.
want="10.78.0.21 9500 2000 $T/ok/clock/probe-ua-1.txt
10.78.0.22 9500 2000 $T/ok/clock/probe-ua-2.txt
ip-cp 9500 2000 $T/ok/clock/probe-cp.txt
ip-worker-a 9500 2000 $T/ok/clock/probe-worker-a.txt
ip-worker-b 9500 2000 $T/ok/clock/probe-worker-b.txt
10"
[[ $(head -5 "$T/probe.args" | sort; tail -n +6 "$T/probe.args") == "$want" ]] || fail "clock probes: $(cat "$T/probe.args")"
if grep -q 'clock probe' "$T/ok/steps.txt"; then fail "clock probes: $(grep 'clock probe' "$T/ok/steps.txt")"; fi
jq -e --arg cfg "$(printf cfg | sha256sum | cut -d' ' -f1)" \
  '.seed == 7 and .callExit == 0 and .allocation.claimUID == "uid-relay-1" and .g2cfgSHA256 == $cfg' "$T/ok/run.json" >/dev/null ||
  fail "run.json: $(cat "$T/ok/run.json")"
# The install: the chart's values, the namespaces and objects before it,
# the sets before the blocks, and one Relay on each worker.
d=localhost/dra-voip
want="install dra-voip $T/stage/chart --kubeconfig $T/state/builds/b1/kubeconfig --namespace dra-voip-system --create-namespace"
want+=" --wait --timeout 5m --set witness.source=kamailio --set relay.protocol=2 --set managedNamespaces={voip-ns1,voip-ns2}"
want+=" --set images.node=$d/dra-voip-node@sha256:0123 --set images.controller=$d/voip-controller@sha256:c0c0"
want+=" --set-json controller.nodeSelector={\"node-role.kubernetes.io/control-plane\": \"\"}"
want+=" --set-json controller.tolerations=[{\"key\": \"node-role.kubernetes.io/control-plane\", \"operator\": \"Exists\", \"effect\": \"NoSchedule\"}]"
want+=" --set images.executor=$d/voip-kamailio-executor@sha256:c0c0 --set images.postgres=$d/postgres@sha256:c0c0"
want+=" --set relay.image=$d/voip-relay@sha256:0123 --set relay.rtpengineImage=$d/rtpengine@sha256:0123"
want+=" --set kamailio.listen=10.77.0.10:5060 --set-file kamailio.uaList=$T/ok/ua.list"
[[ $(cat "$T/helm.args") == "$want" ]] || fail "helm: $(cat "$T/helm.args")"
steps=$(grep -E 'create namespace|apply -f|create -f -' "$T/kubectl.args" | sed 's/.*--request-timeout=6m //')
want_steps="create namespace kamailio
create namespace voip-ns1
create namespace voip-ns2
apply -f $T/ok/sets.yaml
apply -f $T/ok/manifests.yaml
create -f -
create -f -
create -f -"
[[ $steps == "$want_steps" ]] || fail "kubectl steps: $steps"
jq -e -s '[.[] | select(.kind == "Relay") | [.metadata.namespace, .metadata.name, .spec.nodeNames[0]]] ==
  [["voip-ns1", "relay-1", "worker-a"], ["voip-ns2", "relay-2", "worker-b"]]' "$T/created" >/dev/null ||
  fail "relays: $(cat "$T/created")"
# The drained relay's journal and the other relay's, each from its worker.
# Each is whole, and its zeros are holes.
for j in "ng.journal uid-relay-1 10.78.0.11" "ng-relay-2.journal uid-relay-2 10.78.0.12"; do
  read -r f u ip <<<"$j"
  want="journal of $u on dravoip@$ip"
  [[ $(head -1 "$T/ok/$f") == "$want" && $(stat -c %s "$T/ok/$f") == $((${#want} + 1 + 1048576)) ]] ||
    fail "$f: $(head -1 "$T/ok/$f"), $(stat -c %s "$T/ok/$f") bytes"
  (($(stat -c '%b * %B' "$T/ok/$f") < 1048576)) || fail "$f: $(stat -c '%b blocks of %B' "$T/ok/$f"), not sparse"
done
[[ ! -e $T/ok/ng-relay-1.journal ]] || fail "the drained relay's journal kept twice"
jq -e '.metadata.name == "kamailio-0"' "$T/ok/kamailio-pod-at-call.json" >/dev/null || fail "kamailio-pod-at-call.json: $(cat "$T/ok/kamailio-pod-at-call.json")"
jq -e '.runID == "g2path-7" and .schema == 1' "$T/state/builds/b1/needs-revert" >/dev/null || fail "no needs-revert mark"
# The allocation at the call, which the evidence after the drain does not keep.
jq -e '.items[0].spec.claimUID == "uid-relay-1"' "$T/ok/relayepochs-at-call.json" >/dev/null || fail "no RelayEpochs at the call"
jq -e '.items[0].metadata.uid == "uid-relay-1"' "$T/ok/resourceclaims-at-call.json" >/dev/null || fail "no ResourceClaims at the call"
drain=$(grep -n -m1 'auth whoami' "$T/seq.log" | cut -d: -f1)
for get in 'get relayepochs -o json' 'get resourceclaims -A -o json'; do
  at=$(grep -n -m1 -- "$get" "$T/seq.log" | cut -d: -f1)
  if [[ -z $at ]] || ((at > drain)); then
    fail "no $get before the drain"
  fi
done
[[ ! -e $H/dra-voip-remote/QUIET ]] || fail "a passing run left its QUIET"
# g2.cfg's settings, read before the blocks and after the drain.
at=$(grep -nE 'cat /cfg/g2.cfg|apply -f .*/manifests.yaml|auth whoami' "$T/seq.log" | sed -E 's/.*(cat|apply|auth) .*/\1/' | tr '\n' ' ')
[[ $at == "cat apply auth cat " ]] || fail "g2.cfg read back: $at"
[[ $(cat "$T/cfg-reads.args") == "cfg-reads $T/ok" ]] || fail "path $(cat "$T/cfg-reads.args")"

# A read that fails at the end is for path judge to void.
rm "$T/judge.args"
DEMO_SEED=32 FAKE_NO_CFG=1 g2path "$T/stage" "$T/no-cfg"
((rc == 0)) || fail "no g2.cfg at the end: exit $rc, $(tail -5 "$T/out")"
grep -q 'g2.cfg was not read back at the end' "$T/no-cfg/steps.txt" || fail "no g2.cfg at the end: no step says so"
[[ -s $T/judge.args && ! -e $T/no-cfg/record/g2/kamailio/cfg-get.txt ]] || fail "no g2.cfg at the end: not judged, or its settings kept"

# A log cut before the relay's last line does not count as its end log.
DEMO_SEED=21 FAKE_CUT_LOG=1 g2path "$T/stage" "$T/cut"
((rc == 0)) || fail "a cut log: exit $rc, $(tail -5 "$T/out")"
grep -q 'the log of relay-1 was not read to its end' "$T/cut/steps.txt" || fail "a cut log: no step says so"
[[ ! -s $T/cut/summary/relay-relay-1-end.log && -s $T/cut/summary/relay-relay-1-end.log.cut ]] || fail "a cut log kept as the end log"

# Nor does a node's log that kubectl could not read to its end, and the run is judged.
DEMO_SEED=22 FAKE_CUT_NODE_LOG=1 g2path "$T/stage" "$T/cutnode"
((rc == 0)) || fail "a cut node log: exit $rc, $(tail -5 "$T/out")"
grep -q 'the log of worker-a was not read to its end' "$T/cutnode/steps.txt" || fail "a cut node log: no step says so"
[[ $(cat "$T/judge.args") == "judge $T/cutnode" ]] || fail "a cut node log: path $(cat "$T/judge.args")"
[[ ! -e $T/cutnode/summary/node-worker-a.log && -s $T/cutnode/summary/node-worker-a.log.cut &&
  $(cat "$T/cutnode/summary/node-worker-a-events.jsonl") == '{"kind": "node-start"}' ]] || fail "a cut node log: kept $(ls "$T/cutnode/summary")"

# A failed call fails the run, and QUIET that another set stays.
touch "$H/dra-voip-remote/QUIET"
DEMO_SEED=8 FAKE_CALL_RC=3 g2path "$T/stage" "$T/call"
((rc == 1)) || fail "a failed call: exit $rc"
jq -e '.callExit == 3' "$T/call/run.json" >/dev/null || fail "a failed call: run.json $(cat "$T/call/run.json")"
[[ -e $H/dra-voip-remote/QUIET ]] || fail "a run removed QUIET that another set"
rm "$H/dra-voip-remote/QUIET"

DEMO_SEED=10 FAKE_PEER2=10.77.0.21 g2path "$T/stage" "$T/both"
((rc == 1)) || fail "a call by both relays: exit $rc"
grep -q 'both relays carried media of the one call' "$T/out" || fail "a call by both relays: $(tail -5 "$T/out")"

# A relay that does not end or a block that does not get free is for path
# judge to fail: the run keeps the journals and run.json.
for f in FAKE_STUCK=1 FAKE_COOLING=Cooling:Cooling; do
  d=$T/${f%=*}
  export G2PATH_WAIT=1 DEMO_SEED=30 "${f?}"
  g2path "$T/stage" "$d"
  unset G2PATH_WAIT DEMO_SEED "${f%=*}"
  ((rc == 0)) || fail "$f: exit $rc, $(tail -5 "$T/out")"
  grep -q 'not within 1 s: ' "$d/steps.txt" || fail "$f: no step says which wait ended"
  for j in ng.journal ng-relay-2.journal relayepoch.json; do
    [[ -s $d/$j ]] || fail "$f: no $j"
  done
  jq -e '.judge == "path judge" and .allocation.relay == "relay-1"' "$d/run.json" >/dev/null || fail "$f: run.json $(cat "$d/run.json")"
done

# With bin/g0run, g0run places the call as M01, or with G0RUN_VARIANT as
# the item its words name.
# shellcheck disable=SC2016 # the fake's own expansion
printf '#!/bin/sh\necho "$@" >>"%s/g0run.args"\necho g0run >>"%s/fork.args"\ntouch "%s/called"\n' "$T" "$T" "$T" >"$T/stage/bin/g0run"
# FAKE_TRIES: the tries of ua-a's call that the run keeps. FAKE_STOP: its
# record of the stop of a relay.
cat >>"$T/stage/bin/g0run" <<'SH'
while [ "$1" != -out ]; do shift; done
[ -z "${FAKE_TRIES:-}" ] || { mkdir -p "$2/lab" && echo "$FAKE_TRIES" >"$2/lab/first-call.json"; }
[ -z "${FAKE_STOP:-}" ] || { mkdir -p "$2/injections" && echo "$FAKE_STOP" >"$2/injections/injections.json"; }
SH
chmod +x "$T/stage/bin/g0run"
DEMO_SEED=11 g2path "$T/stage" "$T/m01"
DEMO_SEED=12 G0RUN_VARIANT='-case M01 -purpose formal' g2path "$T/stage" "$T/variant"
# A formal run on a stage that is not as SHA256SUMS lists it stops before
# the revert; a check goes on.
mkdir -p "$T/stage/chart/templates" "$T/stage/chart/closed"
for w in "images/x.oci.tar|images/x.oci.tar: FAILED" "images/y.oci.tar|images/y.oci.tar" \
  "bin/new|bin/new" "new.json|new.json" "chart/templates/new.yaml|chart/templates/new.yaml" \
  "chart/closed/hidden.yaml|chart/closed" "|SHA256SUMS: No such file"; do
  IFS='|' read -r f want <<<"$w"
  stage_sums
  if [[ -n $f ]]; then echo other >"$T/stage/$f"; else rm "$T/stage/SHA256SUMS"; fi
  [[ $f != chart/closed/* ]] || chmod 0 "$T/stage/chart/closed" # find cannot read it
  : >"$H/reverts"
  KEEP_SUMS=1 DEMO_SEED=44 G0RUN_VARIANT='-case N01 -variant preserve -purpose formal' g2path "$T/stage" "$T/stage-formal${f##*/}"
  if ((rc != 1)) || [[ -s $H/reverts ]] || ! grep -qF "$want" "$T/out" || ! grep -q 'the stage does not match its SHA256SUMS' "$T/stage-formal${f##*/}/steps.txt"; then
    fail "formal, stage with another ${f:-SHA256SUMS}: exit $rc, $(tail -5 "$T/out")"
  fi
  chmod 700 "$T/stage/chart/closed"
  [[ -z $f ]] || rm "$T/stage/$f"
  : >"$T/stage/images/x.oci.tar"
done
KEEP_SUMS=1 DEMO_SEED=45 g2path "$T/stage" "$T/stage-check"
((rc == 0)) || fail "a check of a stage without SHA256SUMS: exit $rc, $(tail -5 "$T/out")"
# M20's stop-relay ended relay-1 in the call: no drain, no claim read
# after the call, path judge -stopped, and OUT keeps the Pod and the
# block's quarantine.
: >"$T/created" && : >"$T/kubectl.args"
DEMO_SEED=13 FAKE_PEER2=10.77.0.23 G0RUN_VARIANT='--case=M20 -variant=stop-relay -purpose formal' g2path "$T/stage" "$T/stop"
((rc == 0)) || fail "stop-relay: exit $rc, $(tail -5 "$T/out")"
[[ $(cat "$T/judge.args") == "judge -stopped $T/stop" ]] || fail "stop-relay: path $(cat "$T/judge.args")"
jq -e --arg uid uid-relay-1 '.allocation.claimUID == $uid and .judge == "path judge -stopped"' "$T/stop/run.json" >/dev/null ||
  fail "stop-relay: run.json $(cat "$T/stop/run.json")"
# freed alone looks up a node's Pod by its node.
if grep -q RelayDrain "$T/created" || grep -q -- '--field-selector spec.nodeName=' "$T/kubectl.args"; then
  fail "stop-relay: drained or waited for the drain"
fi
jq -e '.spec.reason == "UnplannedEnd"' "$T/stop/blockquarantine.json" >/dev/null || fail "stop-relay: no quarantine record"
[[ -s $T/stop/relay-pod.json ]] || fail "stop-relay: no Pod record"
[[ -s $T/stop/ng-relay-2.journal ]] || fail "stop-relay: no journal of relay-2"
# No quarantine of the stopped relay's block is for path judge to fail too.
DEMO_SEED=31 G2PATH_WAIT=1 FAKE_NO_QUARANTINE=1 G0RUN_VARIANT='-case M20 -variant stop-relay -purpose formal' g2path "$T/stage" "$T/no-quarantine"
((rc == 0)) || fail "stop-relay, no quarantine: exit $rc, $(tail -5 "$T/out")"
[[ -s $T/no-quarantine/ng.journal && ! -e $T/no-quarantine/blockquarantine.json ]] || fail "stop-relay, no quarantine: $(ls "$T/no-quarantine")"
jq -e '.judge == "path judge -stopped"' "$T/no-quarantine/run.json" >/dev/null || fail "stop-relay, no quarantine: run.json $(cat "$T/no-quarantine/run.json")"
# The run recorded the stop, but the epoch ends after the script looks.
: >"$T/created"
DEMO_SEED=28 FAKE_SERVING=2 FAKE_STOP='[{"id": "stop", "kind": "stop-relay", "observed": true}]' \
  G0RUN_VARIANT='-case M20 -variant stop-relay -purpose formal' g2path "$T/stage" "$T/stop-late"
((rc == 0)) || fail "stop-relay, a late end: exit $rc, $(tail -5 "$T/out")"
if grep -q RelayDrain "$T/created"; then fail "stop-relay, a late end: drained"; fi
# The run stopped no relay, as when its second call never connects:
# relay-1 drains.
: >"$T/created"
DEMO_SEED=29 FAKE_SERVING=999 FAKE_TRIES='[{"callId": "a1", "relay": "relay-1"}]' \
  G0RUN_VARIANT='-case M20 -variant stop-relay -purpose formal' g2path "$T/stage" "$T/no-stop"
((rc == 0)) || fail "stop-relay, no stop: exit $rc, $(tail -5 "$T/out")"
grep -q '"name": "relay-1"' "$T/created" || fail "stop-relay, no stop: no RelayDrain of relay-1"
jq -e '.judge == "path judge" and .allocation.relay == "relay-1" and (.firstCallTries | length) == 1' "$T/no-stop/run.json" >/dev/null ||
  fail "stop-relay, no stop: run.json $(cat "$T/no-stop/run.json")"
# M20's port-block leaves the relay running: it drains as after M01.
: >"$T/created"
DEMO_SEED=14 G0RUN_VARIANT='--case=M20 -variant=port-block -purpose formal' g2path "$T/stage" "$T/block"
((rc == 0)) || fail "port-block: exit $rc, $(tail -5 "$T/out")"
grep -q '"kind": "RelayDrain"' "$T/created" || fail "port-block: no RelayDrain"
[[ $(cat "$T/judge.args") == "judge -blocked $T/block" ]] || fail "port-block: path $(cat "$T/judge.args")"
jq -e 'has("firstCallTries") | not' "$T/block/run.json" >/dev/null || fail "port-block: tries without a record: $(cat "$T/block/run.json")"
# Its call got relay-1 on the second try: relay-2 has media of the first.
DEMO_SEED=26 FAKE_PEER2=10.77.0.21 FAKE_TRIES='[{"callId": "a1", "relay": "relay-2"}, {"callId": "a2", "relay": "relay-1"}]' \
  G0RUN_VARIANT='-case M20 -variant port-block -purpose formal' g2path "$T/stage" "$T/tries"
((rc == 0)) || fail "port-block, second try: exit $rc, $(tail -5 "$T/out")"
jq -e '.allocation.claimUID == "uid-relay-1" and [.firstCallTries[].relay] == ["relay-2", "relay-1"]' "$T/tries/run.json" >/dev/null ||
  fail "port-block, second try: run.json $(cat "$T/tries/run.json")"
[[ -s $T/tries/summary/relay-relay-2.log ]] || fail "port-block, second try: no log of relay-2"
# With no try by relay-1 the run stopped no relay: relay-2 drains.
: >"$T/created"
DEMO_SEED=27 FAKE_SERVING=999 FAKE_PEER2=10.77.0.21 FAKE_TRIES='[{"callId": "a1", "relay": "relay-2"}]' \
  G0RUN_VARIANT='-case M20 -variant stop-relay -purpose formal' g2path "$T/stage" "$T/other-relay"
((rc == 0)) || fail "stop-relay, no try by relay-1: exit $rc, $(tail -5 "$T/out")"
grep -q '"name": "relay-2"' "$T/created" || fail "stop-relay, no try by relay-1: no RelayDrain of relay-2"
jq -e '.judge == "path judge" and .allocation.relay == "relay-2" and (.firstCallTries | length) == 1' "$T/other-relay/run.json" >/dev/null ||
  fail "stop-relay, no try by relay-1: run.json $(cat "$T/other-relay/run.json")"
# Only X01 runs Kamailio with WITH_FORK and writes the fork entry, which
# it reads back before the call.
grep -q natAlias "$T/helm.args" && fail "a run that is not N01 set kamailio.natAlias: $(grep natAlias "$T/helm.args")"
grep -q updateRefresh "$T/helm.args" && fail "a run before X01 set kamailio.updateRefresh"
grep -q fork "$T/helm.args" && fail "a run that is not X01 set kamailio.fork: $(grep fork "$T/helm.args")"
grep -q dtls "$T/helm.args" && fail "a run before M01-DTLS, such as M01, set kamailio.dtls: $(grep dtls "$T/helm.args")"
grep -v g0run "$T/fork.args" && fail "a run that is not X01 wrote the htable fork"
: >"$T/helm.args" && : >"$T/fork.args"
DEMO_SEED=18 G0RUN_VARIANT='-case X01 -variant second -purpose check' g2path "$T/stage" "$T/x01"
((rc == 0)) || fail "X01: exit $rc, $(tail -5 "$T/out")"
[[ $(cat "$T/helm.args") == *" --set kamailio.fork=true" ]] || fail "X01: helm $(cat "$T/helm.args")"
want="htable.sets fork s:sip:ua-b@10.77.0.22 s:sip:ua-d@10.77.0.24
htable.get fork s:sip:ua-b@10.77.0.22
g0run"
[[ $(cat "$T/fork.args") == "$want" ]] || fail "X01: fork entry and call $(cat "$T/fork.args")"
[[ $(cat "$T/judge.args") == "judge -callee ua-d $T/x01" ]] || fail "X01: path $(cat "$T/judge.args")"
jq -e '.judge == "path judge -callee ua-d"' "$T/x01/run.json" >/dev/null || fail "X01: run.json $(cat "$T/x01/run.json")"
DEMO_SEED=20 G0RUN_VARIANT='-case X01 -variant first -purpose check' g2path "$T/stage" "$T/x01-first"
[[ $(cat "$T/judge.args") == "judge $T/x01-first" ]] || fail "X01 first: exit $rc, path $(cat "$T/judge.args")"
: >"$T/fork.args"
for f in refused lost; do
  DEMO_SEED=19 FAKE_FORK=$f G0RUN_VARIANT='-case X01 -variant first -purpose check' g2path "$T/stage" "$T/x01-$f"
  if ((rc != 1)) || ! grep -q 'no fork entry for ua-b' "$T/x01-$f/steps.txt"; then fail "X01, fork entry $f: exit $rc"; fi
  grep -q g0run "$T/fork.args" && fail "X01, fork entry $f: the call was placed"
done
# Only N01 and N02 run Kamailio with WITH_NAT_ALIAS.
grep -q natAlias "$T/helm.args" && fail "X01 set kamailio.natAlias: $(grep natAlias "$T/helm.args")"
: >"$T/helm.args"
DEMO_SEED=21 G0RUN_VARIANT='-case N01 -variant preserve -purpose formal' g2path "$T/stage" "$T/n01"
((rc == 0)) || fail "N01: exit $rc, $(tail -5 "$T/out")"
[[ $(cat "$T/helm.args") == *" --set kamailio.natAlias=true" ]] || fail "N01: helm $(cat "$T/helm.args")"
[[ $(cat "$T/judge.args") == "judge $T/n01" ]] || fail "N01: path $(cat "$T/judge.args")"
[[ $(cat "$T/n01/ua.list") == "1 10.77.0.21 32 5060" ]] || fail "N01: UA list $(cat "$T/n01/ua.list")"
# Only M15-P2 runs Kamailio with WITH_UPDATE_REFRESH.
grep -q updateRefresh "$T/helm.args" && fail "a run that is not M15-P2 set kamailio.updateRefresh"
: >"$T/helm.args"
DEMO_SEED=30 G0RUN_VARIANT='-case M15-P2 -variant update -purpose check' g2path "$T/stage" "$T/m15p2"
((rc == 0)) || fail "M15-P2: exit $rc, $(tail -5 "$T/out")"
[[ $(cat "$T/helm.args") == *" --set kamailio.updateRefresh=true" ]] || fail "M15-P2: helm $(cat "$T/helm.args")"
[[ $(cat "$T/judge.args") == "judge -refreshed $T/m15p2" ]] || fail "M15-P2: path $(cat "$T/judge.args")"
# N02's rewrite is judged as N01, and its return-dropped without what ua-a hears.
for w in "rewrite judge" "return-dropped judge -blocked"; do
  read -r v want <<<"$w"
  : >"$T/helm.args"
  DEMO_SEED=31 G0RUN_VARIANT="-case N02 -variant $v -purpose formal" g2path "$T/stage" "$T/n02-$v"
  ((rc == 0)) || fail "N02 $v: exit $rc, $(tail -5 "$T/out")"
  [[ $(cat "$T/helm.args") == *" --set kamailio.natAlias=true" ]] || fail "N02 $v: helm $(cat "$T/helm.args")"
  [[ $(cat "$T/judge.args") == "$want $T/n02-$v" ]] || fail "N02 $v: path $(cat "$T/judge.args")"
  [[ $(cat "$T/n02-$v/ua.list") == "1 10.77.0.21 32 5060"$'\n'"1 10.77.0.21 32 0" ]] || fail "N02 $v: UA list $(cat "$T/n02-$v/ua.list")"
done
# Only F05 runs Kamailio with WITH_SRTP.
grep -q srtp "$T/helm.args" && fail "N02 set kamailio.srtp: $(grep srtp "$T/helm.args")"
: >"$T/helm.args"
DEMO_SEED=41 G0RUN_VARIANT='-case F05 -variant replay -purpose formal' g2path "$T/stage" "$T/f05"
((rc == 0)) || fail "F05: exit $rc, $(tail -5 "$T/out")"
[[ $(cat "$T/helm.args") == *" --set kamailio.srtp=true" ]] || fail "F05: helm $(cat "$T/helm.args")"
[[ $(cat "$T/judge.args") == "judge $T/f05" ]] || fail "F05: path $(cat "$T/judge.args")"
# Only M01-DTLS runs it with WITH_DTLS, and not with WITH_SRTP.
grep -q dtls "$T/helm.args" && fail "F05 set kamailio.dtls: $(grep dtls "$T/helm.args")"
: >"$T/helm.args"
DEMO_SEED=42 G0RUN_VARIANT='-case M01-DTLS -purpose formal' g2path "$T/stage" "$T/dtls"
((rc == 0)) || fail "M01-DTLS: exit $rc, $(tail -5 "$T/out")"
[[ $(cat "$T/helm.args") == *" --set kamailio.dtls=true" && $(cat "$T/helm.args") != *kamailio.srtp* ]] || fail "M01-DTLS: helm $(cat "$T/helm.args")"
[[ $(cat "$T/judge.args") == "judge $T/dtls" ]] || fail "M01-DTLS: path $(cat "$T/judge.args")"
grep -q -e rollback -e codecChange "$T/helm.args" && fail "M01-DTLS: helm $(cat "$T/helm.args")"
# The dtls of M19 and of NG15 needs a lab build with RTPengine 26.3, which its
# relays then run.
seed=43
# A tee that starts on the script's stderr 0.3 s late.
# shellcheck disable=SC2016 # the fake's own expansions
printf '#!/bin/bash\n[[ $* != *stderr.txt ]] || sleep 0.3\nexec %s "$@"\n' "$(command -v tee)" >"$T/bin/tee"
chmod +x "$T/bin/tee"
for id in M19 NG15; do
  : >"$T/ssh.log"
  for images in "" '{"images": [{"name": "rtpengine", "ref": "localhost/dra-voip/rtpengine:mr26.0.1.33"}]}'; do
    echo "$images" >"$T/state/builds/b1/images.json"
    DEMO_SEED=$seed G0RUN_VARIANT="-case $id -variant dtls -purpose formal" g2path "$T/stage" "$T/$id-none"
    if ((rc != 1)) || ! grep -q 'the lab build has no rtpengine-26.3' "$T/out" || [[ -s $T/ssh.log || -e $T/$id-none/revert.txt ]]; then
      fail "$id without RTPengine 26.3: exit $rc, $(tail -5 "$T/out")"
    fi
  done
  echo '{"images": [{"name": "rtpengine", "ref": "localhost/dra-voip/rtpengine:mr26.0.1.33"}, {"name": "rtpengine-26.3", "ref": "localhost/dra-voip/rtpengine-26.3:t"}]}' \
    >"$T/state/builds/b1/images.json"
  : >"$T/helm.args"
  DEMO_SEED=$((seed + 1)) G0RUN_VARIANT="-case $id -variant dtls -purpose formal" g2path "$T/stage" "$T/$id"
  ((rc == 0)) || fail "$id: exit $rc, $(tail -5 "$T/out")"
  [[ $(cat "$T/helm.args") == *"relay.rtpengineImage=localhost/dra-voip/rtpengine-26.3@sha256:0123 "*" --set kamailio.dtls=true --set kamailio.rollback=true --set kamailio.codecChange=true" ]] ||
    fail "$id: helm $(cat "$T/helm.args")"
  [[ $(cat "$T/judge.args") == "judge $T/$id" ]] || fail "$id: path $(cat "$T/judge.args")"
  ((seed += 2))
done
rm "$T/bin/tee"
# The flags in the other forms that g0run takes.
for w in "-case=M15-P2 -variant=update -purpose=formal|updateRefresh|judge -refreshed" \
  "--purpose=formal --variant second --case  X01|fork|judge -callee ua-d" \
  "-case=N02 -variant=return-dropped -purpose=formal|natAlias|judge -blocked" \
  "-case=F05 -variant=replay -purpose=formal|srtp|judge" \
  "-case=M01-DTLS -purpose=formal|dtls|judge" \
  $'-purpose formal -case M15-P2\t|updateRefresh|judge -refreshed' \
  $'-purpose formal\t-variant replay \t-case F05\t|srtp|judge' \
  "-case=M19 -variant=dtls -purpose=formal|codecChange|judge"; do
  IFS='|' read -r words set want <<<"$w"
  : >"$T/helm.args"
  dir=$T/form-${words//[^a-zA-Z0-9]/}
  DEMO_SEED=32 G0RUN_VARIANT=$words g2path "$T/stage" "$dir"
  ((rc == 0)) || fail "$words: exit $rc, $(tail -5 "$T/out")"
  [[ $(cat "$T/helm.args") == *" --set kamailio.$set=true" ]] || fail "$words: helm $(cat "$T/helm.args")"
  [[ $(cat "$T/judge.args") == "$want $dir" ]] || fail "$words: path $(cat "$T/judge.args")"
  list="1 10.77.0.21 32 5060"
  [[ $set != natAlias ]] || list+=$'\n'"1 10.77.0.21 32 0"
  [[ $(cat "$dir/ua.list") == "$list" ]] || fail "$words: UA list $(cat "$dir/ua.list")"
  jq -e '.purpose == "formal"' "$dir/run.json" >/dev/null || fail "$words: run.json $(cat "$dir/run.json")"
done
rm "$T/stage/bin/g0run"
# Every case's run has the settings of both reads.
for d in ok m01 variant stop block x01 n01 m15p2; do
  for at in g2-start g2; do
    [[ $(cat "$T/$d/record/$at/kamailio/cfg-get.txt") == "core.debug"$'\t2 ' ]] || fail "$d: no settings in $at"
  done
done
for w in "m01 -state $T/state -out $T/m01/m01 -lock-fd 9 -g2 $T/m01 -g2-mark g2path-11" \
  "variant -case M01 -purpose formal -seed 12 -state $T/state -out $T/variant/m01 -lock-fd 9 -g2 $T/variant -g2-mark g2path-12"; do
  grep -qxF "lab $w" "$T/g0run.args" || fail "g0run lab $w: not in $(cat "$T/g0run.args")"
done
# run.json has the case, variant and purpose of G0RUN_VARIANT, or M01, none
# and check.
for w in "m01 M01 null check" "variant M01 null formal" "x01 X01 second check" "stop M20 stop-relay formal" "form-caseM01DTLSpurposeformal M01-DTLS null formal"; do
  read -r d want <<<"$w"
  got=$(jq -r '"\(.case) \(.variant) \(.purpose)"' "$T/$d/run.json")
  [[ $got == "$want" ]] || fail "$d: run.json has $got, want $want"
done

# Kamailio's label must match one Pod. The run.json of a run that stops
# there has the variant's case and purpose too.
for n in 0 2; do
  DEMO_SEED=$((20 + n)) FAKE_KAMAILIO_PODS=$n G0RUN_VARIANT='-case N01 -variant preserve -purpose formal' g2path "$T/stage" "$T/pods$n"
  ((rc == 1)) || fail "$n Kamailio Pods: exit $rc"
  grep -q "app.kubernetes.io/name=kamailio matches $n Pods in kamailio" "$T/pods$n/steps.txt" || fail "$n Kamailio Pods: no step says so"
  [[ ! -e $T/pods$n/kamailio-pod-at-call.json ]] || fail "$n Kamailio Pods: a Pod file kept"
  jq -e '.case == "N01" and .purpose == "formal"' "$T/pods$n/run.json" >/dev/null || fail "$n Kamailio Pods: run.json $(cat "$T/pods$n/run.json")"
done

# A failed journal read leaves no file of it, nor an earlier run's.
mkdir "$T/jfail" && touch "$T/jfail/ng-relay-2.journal"
DEMO_SEED=23 FAKE_JOURNAL_FAIL=1 g2path "$T/stage" "$T/jfail"
((rc != 0)) || fail "a failed journal read: exit 0"
[[ -s $T/jfail/ng.journal ]] || fail "a failed journal read: no ng.journal"
if compgen -G "$T/jfail/ng-relay-2.journal*" >/dev/null; then fail "a failed journal read left $(cd "$T/jfail" && echo ng-relay-2.journal*)"; fi

# A TERM while helm hangs: the lab was marked to revert before the
# install, and the run's QUIET is gone within seconds.
rm -f "$T/state/builds/b1/needs-revert"
rm -f "$T/called" "$T/drained"
DEMO_SEED=9 FAKE_HELM_HANG=1 FAKE_KUBECTL_HANG=1 PATH=$T/bin:$PATH "$root/hack/lab/g2path.sh" "$T/stage" "$T/hang" >"$T/out" 2>&1 </dev/null &
g=$!
for _ in $(seq 200); do
  [[ -s $T/helm.pid ]] && break
  sleep 0.1
done
jq -e '.runID == "g2path-9"' "$T/state/builds/b1/needs-revert" >/dev/null || fail "hang: no needs-revert mark before the install"
kill -TERM "$g"
for _ in $(seq 50); do
  [[ -e $H/dra-voip-remote/QUIET ]] || break
  sleep 0.1
done
[[ ! -e $H/dra-voip-remote/QUIET ]] || fail "hang: QUIET left 5 s after a TERM while kubectl hangs"
for _ in $(seq 100); do
  [[ -s $T/kubectl.pid ]] && break
  sleep 0.1
done
kill "$(cat "$T/helm.pid")" "$(cat "$T/kubectl.pid")"
wait "$g" || true
n=$(grep -cv -- '--request-timeout=' "$T/kubectl.args" || true)
((n == 0)) || fail "$n kubectl calls without --request-timeout"

# A copy that fails is logged, and one whose state.db changed after the
# copy is logged and kept; neither stops the verdict.
FAKE_STATE_FAIL=1 DEMO_SEED=16 g2path "$T/stage" "$T/state"
((rc == 0)) || fail "state.db faults: exit $rc, $(tail -5 "$T/out")"
grep -q "worker-a's state.db was not copied" "$T/state/steps.txt" || fail "no log of worker-a's failed copy: $(cat "$T/state/steps.txt")"
grep -q "state-worker-b.db differs" "$T/state/steps.txt" || fail "no log of worker-b's changed state.db"
[[ $(cat "$T/state/state-worker-b.db") == db ]] || fail "worker-b's copy is not kept"
# A step that fails stops worker-a's copy and is logged; worker-b with
# no node container to stop is still copied.
grep -q "^ssh dravoip@10.78.0.11 sudo crictl stop c1 c2$" "$T/seq.log" || fail "worker-a's containers not stopped in one crictl stop"
for step in "stop kubelet" "crictl ps" "crictl stop" sha256sum; do
  : >"$T/seq.log"
  FAKE_FAIL_STEP=$step FAKE_NO_NODE=1 DEMO_SEED=17 g2path "$T/stage" "$T/step"
  ((rc == 0)) || fail "$step fails: exit $rc, $(tail -5 "$T/out")"
  grep -q "worker-a's state.db was not copied" "$T/step/steps.txt" || fail "$step fails: no log of worker-a's failed copy"
  if [[ $step != sha256sum ]] && grep -q "dravoip@10.78.0.11 sudo cat /var/lib/dra-voip/state.db" "$T/seq.log"; then
    fail "$step fails: worker-a's state.db copied anyway"
  fi
  [[ $(cat "$T/step/state-worker-b.db") == db ]] || fail "$step fails: no copy of worker-b without a node container"
  if grep -q "dravoip@10.78.0.12 .*crictl stop" "$T/seq.log"; then fail "crictl stop on worker-b without a node container"; fi
  rm -r "$T/step"
done

# A lab host without dra-voip-remote gets it.
rm -r "$H/dra-voip-remote"
DEMO_SEED=15 g2path "$T/stage" "$T/fresh"
((rc == 0)) || fail "no dra-voip-remote: exit $rc, $(tail -5 "$T/out")"

# A remote job of this home holds the run back, also when HOME is a link
# to it, and QUIET removed meanwhile comes back, twice; once the job
# ends, the run goes on.
ln -s "$H" "$T/link"
mkdir -p "$H/dra-voip-remote/jobs/j"
(cd "$H/dra-voip-remote/jobs/j" && exec timeout -k 5 120 tail -f /dev/null) &
holder=$!
rm -f "$T/called" "$T/drained"
DEMO_SEED=10 HOME=$T/link PATH=$T/bin:$PATH timeout -k 5 180 "$root/hack/lab/g2path.sh" "$T/stage" "$T/own" >"$T/out" 2>&1 </dev/null &
g=$!
for _ in $(seq 100); do
  grep -qs 'QUIET set' "$T/own/steps.txt" && break
  sleep 0.1
done
for i in 1 2; do
  rm -f "$H/dra-voip-remote/QUIET"
  for _ in $(seq 300); do
    [[ ! -e $H/dra-voip-remote/QUIET ]] || break
    sleep 0.1
  done
  [[ -e $H/dra-voip-remote/QUIET ]] || fail "own job: QUIET not set again in 30 s, time $i"
done
if grep -q 'remote jobs drained' "$T/own/steps.txt"; then fail "own job: drained while it runs"; fi
kill "$holder" || true
wait "$holder" || true
holder=
rc=0
wait "$g" || rc=$?
((rc == 0)) || fail "own job: exit $rc, $(tail -5 "$T/out")"
grep -q 'remote jobs drained' "$T/own/steps.txt" || fail "own job: no drain logged: $(cat "$T/own/steps.txt")"
((fails == 0)) && echo "g2path_test.sh: ok"
