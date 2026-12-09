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
# cluster.sh, and fake kubectl, podman and sleep on PATH, so no cluster is
# needed. FAKE_DENIAL is the error of the server's dry run of the Pod
# with a second container, none if empty, FAKE_RELAY_LOG the log of
# relay-3, FAKE_EPOCHS the number of RelayEpochs of its claim
# c-1, besides one of an older claim, FAKE_STOPPED the termination message
# of dra-voip-node on the worker, none if empty, and FAKE_SLICE what
# becomes of the worker's slice, which lists dev-a as Cleaning before the
# node leaves: same, rewritten, free or gone, or untainted when it lists
# dev-a without taints before. FAKE_PREPARE names what the repeated
# Prepare of relay-3's claim c-1 gets wrong, none if empty: the second
# reply, the checkpoint's CDI device, the record's generation, the claim's
# files or a grant. Set VERBOSE=1 to print passing checks too.

# The fakes' bodies are expanded when the fakes run.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 rc=0 err=
export FAKE_LOG=$tmp/log
denial='The Pod "relay-1" is invalid: ValidatingAdmissionPolicy '"'"'relay-pods.dra.voip'"'"' with binding '"'"'relay-pods.dra.voip'"'"' denied request: exactly one container of a relay Pod, init containers included, uses a claim'
export FAKE_PREPARE='' FAKE_SLICE=same FAKE_STOPPED='record rec-1: reconcile row 9 is not handled yet' FAKE_DENIAL=$denial FAKE_EPOCHS=1
export FAKE_RELAY_LOG='level=INFO msg="holding an epoch" claim=c-1 device=dev-a epoch=e1'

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
fake "$tmp/bin" prepared '(($(grep -c "timeout 60 dravoip-prepare" "$FAKE_LOG/podman" 2>/dev/null) >= ${1:-1}))'
fake "$tmp/bin" podman 'cdi=dra.voip/endpoint=claim-c-1 hash=h1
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
fake "$tmp/bin" sleep ''
fake "$tmp/bin" kubectl 'case "$3 $4" in
  "get -n")
    if [[ $6 == resourceclaim ]]; then echo "{\"metadata\": {\"uid\": \"c-1\"}}"; exit; fi
    echo "{\"apiVersion\": \"v1\", \"kind\": \"Pod\", \"metadata\": {\"name\": \"relay-3\", \"namespace\": \"voip-ns1\", \"uid\": \"p-3\"},
      \"spec\": {\"nodeName\": \"dravoip-g1-demo-worker\", \"priority\": 0, \"containers\": [{\"name\": \"relay\",
        \"command\": [\"/opt/voip-relay/voip-relay\", \"run\", \"--demo-media\"], \"readinessProbe\": {}, \"resources\": {\"claims\": [{\"name\": \"endpoint\"}]}}]},
      \"status\": {\"phase\": \"Running\", \"resourceClaimStatuses\": [{\"name\": \"endpoint\", \"resourceClaimName\": \"relay-3-endpoint-x\"}]}}"
    ;;
  "create --dry-run=server") [[ -z $FAKE_DENIAL ]] || { echo "$FAKE_DENIAL" >&2; exit 1; } ;;
  "logs -n")
    if [[ $5 != dra-voip-system ]]; then echo "$FAKE_RELAY_LOG" && exit; fi
    echo started
    echo "dravoip-event {\"seq\": 1, \"kind\": \"block-state\"}"
    if prepared; then
      printf "dravoip-event {\"seq\": %s, \"kind\": \"%s\"}\n" 2 prepare 3 prepare-result 4 prepare 5 prepare-result
      if [[ $FAKE_PREPARE == grant ]]; then echo "dravoip-event {\"seq\": 6, \"kind\": \"block-state\"}"; fi
    fi
    ;;
  "get relayepochs") jq -n --argjson n "$FAKE_EPOCHS" "{items: ([{spec: {claimUID: \"c-0\"}}] + [range(\$n) | {spec: {claimUID: \"c-1\"}}])}" ;;
  # The record of the other worker comes first.
  "get endpointownerships")
    gen=7
    if [[ $FAKE_PREPARE == generation ]] && prepared; then gen=8; fi
    echo "{\"items\": [
    {\"metadata\": {\"name\": \"rec-0\"}, \"spec\": {\"blocks\": [{\"name\": \"dev-z\"}], \"owners\": [{\"nodeName\": \"dravoip-g1-demo-worker2\"}]}},
    {\"metadata\": {\"name\": \"rec-1\"}, \"spec\": {\"blocks\": [{\"name\": \"dev-a\"}], \"owners\": [{\"nodeName\": \"dravoip-g1-demo-worker\"}]},
      \"status\": {\"generation\": $gen}}]}" ;;
  "get pods")
    if [[ $* == *" -o name" ]]; then echo pod/node-a && exit; fi
    jq -n --arg m "$FAKE_STOPPED" "{items: [{spec: {nodeName: \"dravoip-g1-demo-worker\"}, status: {containerStatuses: [
      if \$m == \"\" then {state: {waiting: {reason: \"ContainerCreating\"}}}
      else {state: {waiting: {reason: \"CrashLoopBackOff\"}}, lastState: {terminated: {reason: \"Error\", message: \$m}}} end]}}]}"
    ;;
  "get resourceslices")
    rv=1 taints="[{\"key\": \"dra.voip/state\", \"value\": \"Cleaning\", \"effect\": \"NoSchedule\"}]"
    if [[ $FAKE_SLICE == untainted ]]; then
      taints="[]"
    elif (($(grep -c "get resourceslices" "$FAKE_LOG/kubectl") > 1)); then
      case $FAKE_SLICE in
        rewritten) rv=2 ;;
        free) rv=2 taints="[]" ;;
        gone) echo "{\"items\": []}" && exit ;;
      esac
    fi
    echo "{\"items\": [{\"metadata\": {\"name\": \"s-1\", \"resourceVersion\": \"$rv\"}, \"spec\": {\"nodeName\": \"dravoip-g1-demo-worker\",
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
check "both failures are stopped" test "$rc" -eq 0
check "the relay Pod alone is in twice.json" test "$(jq -sc 'map(.kind)' "$tmp/out/twice.json")" == '["Pod"]'
check "the server's admission decides on twice.json for voip-controller" logged kubectl \
  "create --dry-run=server --as=system:serviceaccount:dra-voip-system:voip-controller -f $tmp/out/twice.json"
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

FAKE_DENIAL='' run "$tmp/out"
check "a second container admitted fails" has "admission let a second container use the relay's claim"

FAKE_DENIAL='The Pod "relay-1" is invalid: spec.containers[1].name: Duplicate value: "again"' run "$tmp/out"
check "a denial for another reason fails" has "the Pod was denied for another reason"

for c in "reply:two Prepares of claim c-1 got different replies" \
  "checkpoint:the kubelet's DRA checkpoint does not hold dra.voip/endpoint=claim-c-1 for claim c-1" \
  "generation:a repeated Prepare changed the record's generation or the claim's files" \
  "files:a repeated Prepare changed the record's generation or the claim's files" \
  "grant:dra-voip-node did not answer the two Prepares without a grant"; do
  FAKE_PREPARE=${c%%:*} run "$tmp/out"
  check "a repeated Prepare that changes the ${c%%:*} fails" has "${c#*:}"
done

FAKE_RELAY_LOG='level=INFO msg=started' run "$tmp/out"
check "a relay log without its claim fails" has "relay-3 logged no claim"

FAKE_EPOCHS=2 run "$tmp/out"
check "two RelayEpochs fail" has "2 RelayEpochs of claim c-1, want 1"

FAKE_SLICE=untainted run "$tmp/out"
check "an untainted block before the loss fails" has "dravoip-g1-demo-worker lists dev-a without taints before the loss"

FAKE_STOPPED='' run "$tmp/out"
check "a node that never comes back fails" has "dra-voip-node did not come back on dravoip-g1-demo-worker and stop within 120 s"

FAKE_STOPPED='panic: nil map' run "$tmp/out"
check "a node stopped for another reason fails" has 'dra-voip-node stopped with "panic: nil map", not "record rec-1: reconcile row 9 is not handled yet"'

FAKE_SLICE=rewritten run "$tmp/out"
check "a slice written again fails" has "dravoip-g1-demo-worker publishes dev-a again after losing its records"

FAKE_SLICE=free run "$tmp/out"
check "a block shown as free fails" has "dravoip-g1-demo-worker shows dev-a without the taints it had"
check "a failure still deletes the cluster" logged cluster.sh "delete dravoip-g1-demo"

FAKE_SLICE=gone run "$tmp/out"
check "a slice deleted after the node left is no new write" test "$rc" -eq 0

run "$tmp/none"
check "a directory without a demo run is a usage error" test "$rc" -eq 2

if ((fails)); then
  echo "failures_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "failures_test: $passes checks passed"
