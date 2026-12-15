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

# Usage: hack/demo/failures_test.sh
#
# Runs hack/demo/failures.sh in a copy of the repository with a fake
# cluster.sh, and fake kubectl, podman, docker and sleep on PATH, so no
# cluster is needed. Some cases run with CONTAINER_RUNTIME=docker.
# FAKE_TAINT2 is the dra.voip/state taint of dev-z, worker2's device,
# FAKE_BQS the number of its BlockQuarantines, FAKE_EXIT2 the exit
# code of relay-2, none if empty, FAKE_RELAY4 the PodScheduled reason of
# relay-4, all after the bind. FAKE_BEFORE names what is wrong before the
# bind, none if empty: the device is quarantined, it has a quarantine (a
# BlockQuarantine), or relay-2 has ended. FAKE_DENIAL is the error of
# the server's dry run of the Pod
# with a second container, none if empty, FAKE_ADMIN_DENIAL that of the
# administrator's dry run of relay-3's copy, FAKE_RELAY_LOG the log of
# relay-3, FAKE_EPOCHS the number of RelayEpochs of its claim
# c-1, besides one of an older claim, FAKE_LOSS_BQS the number of
# BlockQuarantines of dev-a once the worker lost state.db, and FAKE_SLICE
# what becomes of the worker's slice, which lists dev-a as Cleaning before
# the node leaves: quarantined (written again with that taint), same,
# free or gone. FAKE_CONTEXT is the cluster of the kubeconfig, by default
# the one DRAVOIP_DEMO_CLUSTER names, and none when it has none. FAKE_PREPARE names what the repeated
# Prepare of relay-3's claim c-1 gets wrong, none if empty: the second
# reply, the checkpoint's CDI device, the record's generation, the claim's
# files or a grant; restart has dra-voip-node restart before them, its
# new process numbering from 1 again with a block-state event. Set
# VERBOSE=1 to print passing checks too.

# The fakes' bodies are expanded when the fakes run.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 rc=0 err=
export FAKE_LOG=$tmp/log
denial='The Pod "relay-1" is invalid: ValidatingAdmissionPolicy '"'"'relay-pods.dra.voip'"'"' with binding '"'"'relay-pods.dra.voip'"'"' denied request: exactly one container of a relay Pod, init containers included, uses a claim'
admin_denial='The Pod "relay-twice" is invalid: ValidatingAdmissionPolicy '"'"'relay-pods.dra.voip'"'"' with binding '"'"'relay-pods.dra.voip'"'"' denied request: only voip-controller creates Pods in a relay namespace'
export FAKE_PREPARE='' FAKE_SLICE=quarantined FAKE_LOSS_BQS=1 FAKE_DENIAL=$denial FAKE_EPOCHS=1
export FAKE_ADMIN_DENIAL=$admin_denial
export FAKE_RELAY_LOG='level=INFO msg="holding an epoch" claim=c-1 device=dev-a epoch=e1'
export FAKE_TAINT2=Quarantined FAKE_BQS=1 FAKE_EXIT2=137 FAKE_RELAY4=Unschedulable FAKE_BEFORE=''

fake() { # DIR NAME BODY
  printf '#!/usr/bin/env bash\necho "$*" >>"$FAKE_LOG/%s"\n%s\n' "${2##*/}" "$3" >"$1/$2"
  chmod +x "$1/$2"
}

r=$tmp/root
mkdir -p "$r/hack/demo" "$r/hack/kind" "$tmp/bin"
cp "$hack/failures.sh" "$r/hack/demo/"
fake "$r" hack/kind/cluster.sh ''
fake "$tmp/bin" go ''
# prepared: dravoip-prepare ran, as often as the first argument says if any.
fake "$tmp/bin" prepared '(($(grep -c "timeout 60 dravoip-prepare" "$FAKE_LOG/${CONTAINER_RUNTIME:-podman}" 2>/dev/null) >= ${1:-1}))'
runtime='cdi=dra.voip/endpoint=claim-c-1 hash=h1
case "$3 $4" in
  "timeout 60")
    if [[ $FAKE_PREPARE == reply ]] && prepared 2; then cdi=other; fi
    echo "{\"claims\":{\"c-1\":{\"devices\":[{\"cdi_device_ids\":[\"$cdi\"]}]}}}" ;;
  "cat /var/lib/kubelet/dra_manager_state")
    if [[ $FAKE_PREPARE == checkpoint ]]; then cdi=other; fi
    jq -n --arg c "$cdi" "{Data: ({ClaimInfoStateList: [{ClaimUID: \"c-1\", DriverState: {\"dra.voip\": {Devices: [{CDIDeviceIDs: [\$c]}]}}}]} | tojson)}" ;;
  "sha256sum /var/run/cdi/dra.voip-claim-c-1.json")
    if [[ $FAKE_PREPARE == files ]] && prepared; then hash=h2; fi
    echo "$hash  $4" ;;
esac'
fake "$tmp/bin" podman "$runtime"
fake "$tmp/bin" docker "$runtime"
# bound: the perl process bound worker2's port.
fake "$tmp/bin" bound 'grep -q perl "$FAKE_LOG/${CONTAINER_RUNTIME:-podman}" 2>/dev/null'
fake "$tmp/bin" sleep ''
fake "$tmp/bin" kubectl 'c=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-demo}
case "$3 $4" in
  "config current-context") [[ $FAKE_CONTEXT != none ]] && echo "kind-${FAKE_CONTEXT:-$c}" ;;
  "get pod")
    case $5 in
      relay-2)
        e=$FAKE_EXIT2
        if ! bound; then
          e=
          if [[ $FAKE_BEFORE == ended ]]; then e=137; fi
        fi
        jq -n --arg e "$e" "{status: {containerStatuses: [{name: \"relay\",
        state: (if \$e == \"\" then {running: {}} else {terminated: {exitCode: (\$e | tonumber)}} end)}]}}" ;;
      relay-4) jq -n --arg r "$FAKE_RELAY4" "{spec: {}, status: {conditions: [{type: \"PodScheduled\", reason: \$r,
        message: \"0/3 nodes are available: 1 cannot allocate all claims.\"}]}}" ;;
    esac
    ;;
  "get blockquarantines")
    n=$FAKE_BQS
    if ! bound; then
      n=0
      if [[ $FAKE_BEFORE == quarantine ]]; then n=1; fi
    fi
    l=0
    if grep -q "rm /var/lib/dra-voip/state.db" "$FAKE_LOG/${CONTAINER_RUNTIME:-podman}"; then l=$FAKE_LOSS_BQS; fi
    jq -n --argjson n "$n" --argjson l "$l" "{items: ([range(\$n) |
    {spec: {node: \"$c-worker2\", block: \"dev-z\", reason: \"ForeignSocket\"}}] + [range(\$l) |
    {spec: {node: \"$c-worker\", block: \"dev-a\", reason: \"LocalStateStale\"}}])}" ;;
  "get -n")
    if [[ $6 == resourceclaim ]]; then echo "{\"metadata\": {\"uid\": \"c-1\"}}"; exit; fi
    echo "{\"apiVersion\": \"v1\", \"kind\": \"Pod\", \"metadata\": {\"name\": \"relay-3\", \"namespace\": \"voip-ns1\", \"uid\": \"p-3\"},
      \"spec\": {\"nodeName\": \"$c-worker\", \"priority\": 0, \"containers\": [{\"name\": \"relay\",
        \"command\": [\"/opt/voip-relay/voip-relay\", \"run\", \"--demo-media\"], \"readinessProbe\": {}, \"resources\": {\"claims\": [{\"name\": \"endpoint\"}]}}]},
      \"status\": {\"phase\": \"Running\", \"resourceClaimStatuses\": [{\"name\": \"endpoint\", \"resourceClaimName\": \"relay-3-endpoint-x\"}]}}"
    ;;
  "create --dry-run=server")
    d=$FAKE_ADMIN_DENIAL
    if [[ $5 == --as=* ]]; then d=$FAKE_DENIAL; fi
    [[ -z $d ]] || { echo "$d" >&2; exit 1; }
    ;;
  "logs -n")
    if [[ $5 != dra-voip-system ]]; then echo "$FAKE_RELAY_LOG" && exit; fi
    echo started
    p=p1
    if [[ $FAKE_PREPARE == restart ]] && prepared; then p=p2; fi
    echo "dravoip-event {\"seq\": 1, \"process\": \"$p\", \"kind\": \"block-state\"}"
    if prepared; then
      printf "dravoip-event {\"seq\": %s, \"process\": \"$p\", \"kind\": \"%s\"}\n" 2 prepare 3 prepare-result 4 prepare 5 prepare-result
      if [[ $FAKE_PREPARE == grant ]]; then echo "dravoip-event {\"seq\": 6, \"process\": \"$p\", \"kind\": \"block-state\"}"; fi
    fi
    ;;
  "get relayepochs") jq -n --argjson n "$FAKE_EPOCHS" "{items: ([{spec: {claimUID: \"c-0\"}}] + [range(\$n) | {spec: {claimUID: \"c-1\"}}])}" ;;
  # The record of the other worker comes first.
  "get endpointownerships")
    gen=7
    if [[ $FAKE_PREPARE == generation ]] && prepared; then gen=8; fi
    echo "{\"items\": [
    {\"metadata\": {\"name\": \"rec-0\"}, \"spec\": {\"localIP\": \"10.0.0.2\", \"blocks\": [{\"name\": \"dev-z\", \"mediaLast\": 20255}],
      \"owners\": [{\"nodeName\": \"$c-worker2\"}]}},
    {\"metadata\": {\"name\": \"rec-1\"}, \"spec\": {\"blocks\": [{\"name\": \"dev-a\"}], \"owners\": [{\"nodeName\": \"$c-worker\"}]},
      \"status\": {\"generation\": $gen}}]}" ;;
  "get pods") echo pod/node-a ;;
  "get resourceslices")
    if [[ $5 == --field-selector ]]; then
      t=$FAKE_TAINT2
      if ! bound; then
        t=Starting
        if [[ $FAKE_BEFORE == quarantined ]]; then t=Quarantined; fi
      fi
      echo "{\"items\": [{\"spec\": {\"devices\": [{\"name\": \"dev-z\", \"taints\": [{\"key\": \"dra.voip/state\", \"value\": \"$t\"}]}]}}]}"
      exit
    fi
    rv=1 taints="[{\"key\": \"dra.voip/state\", \"value\": \"Cleaning\", \"effect\": \"NoSchedule\"}]"
    if (($(grep -c "get resourceslices -o json" "$FAKE_LOG/kubectl") > 1)); then
      case $FAKE_SLICE in
        quarantined) rv=2 taints="[{\"key\": \"dra.voip/state\", \"value\": \"Quarantined\", \"effect\": \"NoSchedule\"}]" ;;
        free) rv=2 taints="[]" ;;
        gone) echo "{\"items\": []}" && exit ;;
      esac
    fi
    echo "{\"items\": [{\"metadata\": {\"name\": \"s-1\", \"resourceVersion\": \"$rv\"}, \"spec\": {\"nodeName\": \"$c-worker\",
      \"devices\": [{\"name\": \"dev-b\"}, {\"name\": \"dev-a\", \"taints\": $taints}]}}]}"
    ;;
esac'

run() { # ARGS...
  rm -rf "$tmp/log" "$tmp/out"
  mkdir -p "$tmp/log" "$tmp/out/cluster"
  : >"$tmp/out/manifests.yaml"
  rc=0
  PATH=$tmp/bin:$PATH "$r/hack/demo/failures.sh" "$@" >/dev/null 2>"$tmp/err" || rc=$?
  err=$(<"$tmp/err")
}
check() { # NAME COMMAND...
  local name=$1
  shift
  if "$@"; then
    passes=$((passes + 1))
    if [[ ${VERBOSE:-} == 1 ]]; then echo "PASS $name"; fi
  else
    fails=$((fails + 1))
    echo "FAIL $name (rc=$rc)"
    printf '%s\n' "$err" | sed 's/^/    /'
  fi
}
has() { grep -qF -- "$1" <<<"$err"; }
logged() { grep -qF -- "$2" "$tmp/log/$1" 2>/dev/null; }
# before A B: kubectl was called with A before B.
before() {
  local a b
  a=$(grep -nF -- "$1" "$tmp/log/kubectl" | head -n 1 | cut -d: -f1)
  b=$(grep -nF -- "$2" "$tmp/log/kubectl" | head -n 1 | cut -d: -f1)
  [[ -n $a && -n $b ]] && ((a < b))
}

pod() { jq -e "$1" "$tmp/out/twice.json" >/dev/null; }

run "$tmp/out"
check "all failures are stopped" test "$rc" -eq 0
check "a process of worker2's node binds the block's last media port" logged podman \
  "exec -d dravoip-g1-demo-worker2 perl -MIO::Socket::INET -e"
# A socket held in no variable is closed at once.
check "the process keeps its socket" logged podman 'my $s = IO::Socket::INET->new'
check "the bound address is worker2's" logged podman "10.0.0.2:20255"
check "the BlockQuarantines are written down" test -s "$tmp/out/blockquarantines.json"
check "relay-2 is deleted once it was killed" before "get pod relay-2" "delete -n voip-ns2 pod/relay-2"
check "voip-controller is asked for relay-4 on worker2" test "$(jq -c '[.metadata.name, .spec.nodeNames]' "$tmp/out/relays/relay-4.json")" == \
  '["relay-4",["dravoip-g1-demo-worker2"]]'
check "relay-4 is asked for after relay-2 is gone" before "delete -n voip-ns2 pod/relay-2" "create -f $tmp/out/relays/relay-4.json"
check "relay-4 is deleted" logged kubectl "delete -n voip-ns2 pod/relay-4"
check "the relay Pod alone is in twice.json" test "$(jq -sc 'map(.kind)' "$tmp/out/twice.json")" == '["Pod"]'
check "the server's admission decides on twice.json for voip-controller" logged kubectl \
  "create --dry-run=server --as=system:serviceaccount:dra-voip-system:voip-controller -f $tmp/out/twice.json"
check "the server's admission decides on relay.json for the administrator" logged kubectl \
  "create --dry-run=server -f $tmp/out/relay.json"
check "the relay is unchanged" pod '.spec.containers[0] | .name == "relay" and .command == ["/opt/voip-relay/voip-relay", "run", "--demo-media"]'
check "a second container is the relay, renamed" pod '.spec.containers[1] == (.spec.containers[0] | .name = "again")'
check "relay-2 is gone first" logged kubectl "delete -n voip-ns2 pod/relay-2 --ignore-not-found --wait=true"
check "the copy of relay-3 has a name of its own and no node" pod '.metadata == {name: "relay-twice", namespace: "voip-ns1"} and
  (.spec | has("nodeName") or has("priority") | not)'
check "relay-3 is read live" logged kubectl "get -n voip-ns1 pod relay-3 -o json"
bin=$(sed -n 's|^build -o \(.*\) ./hack/demo/prepare$|\1|p' "$tmp/log/go")
check "prepare is built outside the run directory" test -n "$bin" -a "${bin#"$tmp/out"}" == "$bin"
check "prepare goes into the worker" logged podman "cp $bin dravoip-g1-demo-worker:/usr/local/bin/dravoip-prepare"
check "the built prepare is removed" test ! -e "$(dirname "$bin")"
check "relay-3's claim is prepared twice more" test "$(grep -c "exec dravoip-g1-demo-worker timeout 60 dravoip-prepare -namespace voip-ns1 -name relay-3-endpoint-x -uid c-1" "$tmp/log/podman")" -eq 2
check "the events are read from the worker's node" logged kubectl "logs -n dra-voip-system pod/node-a"
check "relay-3 is deleted before the node leaves" before "delete -n voip-ns1 pod/relay-3 --wait=true" '"dra.voip/demo":"away"'
check "relay-3 is not deleted first" test "$(grep -c "delete -n voip-ns1 pod/relay-3" "$tmp/log/kubectl")" -eq 1
check "the node leaves the worker" logged kubectl '"nodeSelector":{"dra.voip/demo":"away"}'
check "the worker loses state.db" logged podman "exec dravoip-g1-demo-worker rm /var/lib/dra-voip/state.db"
check "the node comes back" logged kubectl '"path":"/spec/template/spec/nodeSelector/dra.voip~1demo"'
check "the slice before the loss is written down" test "$(jq -c 'map(.name, .resourceVersion, .device.name)' "$tmp/out/slices-before-loss.json")" == '["s-1","1","dev-a"]'
check "the slice after the loss is written down" test -s "$tmp/out/slices-after-loss.json"
check "the end is written down" test "$(tail -1 "$tmp/out/failures.txt")" == "failures: done"
check "the cluster is deleted" logged cluster.sh "delete dravoip-g1-demo $tmp/out/cluster"
check "failures with podman run no docker" test ! -e "$tmp/log/docker"

CONTAINER_RUNTIME=docker run "$tmp/out"
check "all failures are stopped with docker" test "$rc" -eq 0
check "failures with docker run no podman" test ! -e "$tmp/log/podman"
check "the worker loses state.db with docker" logged docker "exec dravoip-g1-demo-worker rm /var/lib/dra-voip/state.db"

FAKE_BEFORE=quarantined run "$tmp/out"
check "a block quarantined before the bind fails" has "dev-z is not Starting before the bind"

FAKE_BEFORE=quarantine run "$tmp/out"
check "a BlockQuarantine before the bind fails" has "dev-z has a BlockQuarantine before the bind"

FAKE_BEFORE=ended run "$tmp/out"
check "relay-2 ended before the bind fails" has "relay-2 does not run before the bind"

FAKE_TAINT2=Starting run "$tmp/out"
check "a block not quarantined fails" has "dev-z is not Quarantined 15 s after a socket was bound to 10.0.0.2:20255"
check "a block not quarantined writes down worker2's UDP sockets" logged podman "exec dravoip-g1-demo-worker2 cat /proc/net/udp"
check "a block not quarantined writes down worker2's node log" logged kubectl "logs -n dra-voip-system --tail=-1"

CONTAINER_RUNTIME=docker FAKE_TAINT2=Starting run "$tmp/out"
check "a block not quarantined with docker writes down worker2's UDP sockets" logged docker "exec dravoip-g1-demo-worker2 cat /proc/net/udp"

FAKE_BQS=0 run "$tmp/out"
check "no BlockQuarantine fails" has "0 BlockQuarantines of dev-z, want 1"

FAKE_BQS=2 run "$tmp/out"
check "two BlockQuarantines fail" has "2 BlockQuarantines of dev-z, want 1"

FAKE_EXIT2='' run "$tmp/out"
check "relay-2 still running fails" has "relay-2 was not killed within 30 s of the quarantine"

FAKE_EXIT2=0 run "$tmp/out"
check "relay-2 that ended by itself fails" has "relay-2 was not killed within 30 s of the quarantine"

FAKE_RELAY4=Scheduled run "$tmp/out"
check "relay-4 not found unschedulable fails" has "relay-4 was not found unschedulable within 60 s"

FAKE_DENIAL='' run "$tmp/out"
check "a second container admitted fails" has "admission let a second container use the relay's claim"

FAKE_DENIAL='The Pod "relay-1" is invalid: spec.containers[1].name: Duplicate value: "again"' run "$tmp/out"
check "a denial for another reason fails" has "the Pod was denied for another reason"

FAKE_ADMIN_DENIAL='' run "$tmp/out"
check "a relay Pod admitted from the administrator fails" has "admission let the administrator create a relay Pod"

FAKE_ADMIN_DENIAL=$denial run "$tmp/out"
check "the administrator's Pod denied for another reason fails" has "the administrator's Pod was denied for another reason"

for c in "reply:two Prepares of claim c-1 got different replies" \
  "checkpoint:the kubelet's DRA checkpoint does not hold dra.voip/endpoint=claim-c-1 for claim c-1" \
  "generation:a repeated Prepare changed the record's generation or the claim's files" \
  "files:a repeated Prepare changed the record's generation or the claim's files" \
  "grant:dra-voip-node did not answer the two Prepares without a grant"; do
  FAKE_PREPARE=${c%%:*} run "$tmp/out"
  check "a repeated Prepare that changes the ${c%%:*} fails" has "${c#*:}"
done
FAKE_PREPARE=restart run "$tmp/out"
check "a node restarted before the repeated Prepares fails" has "dra-voip-node did not answer the two Prepares without a grant"

FAKE_RELAY_LOG='level=INFO msg=started' run "$tmp/out"
check "a relay log without its claim fails" has "relay-3 logged no claim"

FAKE_EPOCHS=2 run "$tmp/out"
check "two RelayEpochs fail" has "2 RelayEpochs of claim c-1, want 1"

lost="dra-voip-node did not come back on dravoip-g1-demo-worker and Quarantine dev-a within 120 s"
FAKE_LOSS_BQS=0 run "$tmp/out"
check "a block lost without a new BlockQuarantine fails" has "$lost"
check "a failure still deletes the cluster" logged cluster.sh "delete dravoip-g1-demo"
for c in same free gone; do
  FAKE_SLICE=$c run "$tmp/out"
  check "a slice left $c after the loss fails" has "$lost"
done

DRAVOIP_DEMO_CLUSTER=dravoip-g1-demo-1 run "$tmp/out"
check "all failures are stopped on another cluster" test "$rc" -eq 0
check "the worker of another cluster loses state.db" logged podman "exec dravoip-g1-demo-1-worker rm /var/lib/dra-voip/state.db"
check "another cluster is deleted" logged cluster.sh "delete dravoip-g1-demo-1 $tmp/out/cluster"

FAKE_CONTEXT=dravoip-g1-demo-1 run "$tmp/out"
check "a demo run on another cluster is a usage error" test "$rc" -eq 2
check "a demo run on another cluster is named" has "set DRAVOIP_DEMO_CLUSTER as for its demo"
check "a demo run on another cluster deletes no cluster" test ! -e "$tmp/log/cluster.sh"

FAKE_CONTEXT=none run "$tmp/out"
check "a kubeconfig without a cluster is a usage error" has "kubeconfig is of no cluster, not kind-dravoip-g1-demo"

run "$tmp/none"
check "a directory without a demo run is a usage error" test "$rc" -eq 2

if ((fails)); then
  echo "failures_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "failures_test: $passes checks passed"
