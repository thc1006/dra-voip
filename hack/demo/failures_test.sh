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
# needed. FAKE_RELAY_LOG is the log of the relay container, FAKE_AGAIN_LOG
# that of the container again, FAKE_EPOCHS the number of RelayEpochs of
# the relay's claim c-1, besides one of an older claim,
# FAKE_STOPPED the termination message of dra-voip-node on the worker,
# none if empty, and FAKE_SLICE what becomes of the worker's slice, which
# lists dev-a as Cleaning before the node leaves: same, rewritten, free or
# gone. Set
# VERBOSE=1 to print passing checks too.

# The fakes' bodies are expanded when the fakes run.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 rc=0 err=
export FAKE_LOG=$tmp/log
replayed='level=INFO msg="holding an epoch" claim=c-1 device=dev-b epoch=e1
level=INFO msg="second AuthorizeStart" result=OK epoch=e1 detail="" err=<nil>'
refused='level=INFO msg=AuthorizeStart result=AlreadyAuthorized epoch="" detail=""'
export FAKE_SLICE=same FAKE_STOPPED='record rec-1: reconcile row 9 is not handled yet'

fake() { # DIR NAME BODY
  printf '#!/usr/bin/env bash\necho "$*" >>"$FAKE_LOG/%s"\n%s\n' "${2##*/}" "$3" >"$1/$2"
  chmod +x "$1/$2"
}

r=$tmp/root
mkdir -p "$r/hack/demo" "$r/hack/kind" "$tmp/bin"
cp "$hack/failures.sh" "$r/hack/demo/"
fake "$r" hack/kind/cluster.sh ''
fake "$tmp/bin" podman ''
fake "$tmp/bin" sleep ''
fake "$tmp/bin" kubectl 'case "$3 $4" in
  "create --dry-run=client")
    echo "{\"kind\": \"EndpointOwnership\"}"
    echo "{\"kind\": \"Pod\", \"spec\": {\"containers\": [{\"name\": \"relay\", \"command\": [\"/opt/voip-relay/voip-relay\", \"run\", \"--demo-media\"], \"readinessProbe\": {}, \"resources\": {\"claims\": [{\"name\": \"endpoint\"}]}}]}}"
    ;;
  "get relayepochs") jq -n --argjson n "$FAKE_EPOCHS" "{items: ([{spec: {claimUID: \"c-0\"}}] + [range(\$n) | {spec: {claimUID: \"c-1\"}}])}" ;;
  "get endpointownerships") echo "{\"items\": [{\"metadata\": {\"name\": \"rec-1\"}, \"spec\": {\"blocks\": [{\"name\": \"dev-a\"}]}}]}" ;;
  "get pods")
    jq -n --arg m "$FAKE_STOPPED" "{items: [{spec: {nodeName: \"dravoip-g1-demo-worker\"}, status: {containerStatuses: [
      if \$m == \"\" then {state: {waiting: {reason: \"ContainerCreating\"}}}
      else {state: {waiting: {reason: \"CrashLoopBackOff\"}}, lastState: {terminated: {reason: \"Error\", message: \$m}}} end]}}]}"
    ;;
  "get resourceslices")
    rv=1 taints="[{\"key\": \"dra.voip/state\", \"value\": \"Cleaning\", \"effect\": \"NoSchedule\"}]"
    if (($(grep -c "get resourceslices" "$FAKE_LOG/kubectl") > 1)); then
      case $FAKE_SLICE in
        rewritten) rv=2 ;;
        free) rv=2 taints="[]" ;;
        gone) echo "{\"items\": []}" && exit ;;
      esac
    fi
    echo "{\"items\": [{\"metadata\": {\"name\": \"s-1\", \"resourceVersion\": \"$rv\"}, \"spec\": {\"nodeName\": \"dravoip-g1-demo-worker\",
      \"devices\": [{\"name\": \"dev-b\"}, {\"name\": \"dev-a\", \"taints\": $taints}]}}]}"
    ;;
  "logs -n")
    case "$6 $8" in
      "relay-1 relay") echo "$FAKE_RELAY_LOG" ;;
      "relay-1 again") echo "$FAKE_AGAIN_LOG" ;;
    esac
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

pod() { jq -e "$1" "$tmp/out/twice.json" >/dev/null; }

FAKE_RELAY_LOG=$replayed FAKE_AGAIN_LOG=$refused FAKE_EPOCHS=1 run "$tmp/out"
check "both failures are stopped" test "$rc" -eq 0
check "an older claim's RelayEpoch is not counted" test "$rc" -eq 0
check "the relay Pod alone is in twice.json" test "$(jq -sc 'map(.kind)' "$tmp/out/twice.json")" == '["Pod"]'
check "twice.json is applied" logged kubectl "apply -f $tmp/out/twice.json"
check "the relay asks again from its own process" pod '.spec.containers[0].command[-2:] == ["--demo-media", "--demo-authorize-twice"]'
check "a second container asks for the same claim" pod '.spec.containers[1] | .name == "again" and .resources.claims == [{"name": "endpoint"}]'
check "the second container needs no readiness" pod '.spec.containers[1].readinessProbe == null'
# The node answers only PID 1 of a container.
check "voip-relay is PID 1 when it asks" pod '.spec.containers[1].command[2] | endswith("; exec /opt/voip-relay/voip-relay authorize")'
check "the second process asks once the relay is ready" pod '.spec.containers[1].command[2] | startswith("until /opt/voip-relay/voip-relay probe;")'
check "the node leaves the worker" logged kubectl '"nodeSelector":{"dra.voip/demo":"away"}'
check "the worker loses state.db" logged podman "exec dravoip-g1-demo-worker rm /var/lib/dra-voip/state.db"
check "the node comes back" logged kubectl '"path":"/spec/template/spec/nodeSelector/dra.voip~1demo"'
check "the slice before the loss is written down" test "$(jq -c 'map(.name, .resourceVersion, .device.name)' "$tmp/out/slices-before-loss.json")" == '["s-1","1","dev-a"]'
check "the slice after the loss is written down" test -s "$tmp/out/slices-after-loss.json"
check "the end is written down" test "$(tail -1 "$tmp/out/failures.txt")" == "failures: done"
check "the relay is in voip-ns1" logged kubectl "logs -n voip-ns1 relay-1 -c again"
check "the cluster is deleted" logged cluster.sh "delete dravoip-g1-demo $tmp/out/cluster"

FAKE_RELAY_LOG=$replayed FAKE_AGAIN_LOG='level=INFO msg=AuthorizeStart result=OK epoch=e2' FAKE_EPOCHS=1 run "$tmp/out"
check "a second epoch granted fails" has "the second process was not refused with AlreadyAuthorized"

FAKE_RELAY_LOG='level=INFO msg="second AuthorizeStart" result=AlreadyAuthorized' FAKE_AGAIN_LOG=$refused FAKE_EPOCHS=1 run "$tmp/out"
check "a replay refused fails" has "the relay's own second AuthorizeStart did not get OK"

FAKE_RELAY_LOG=$replayed FAKE_AGAIN_LOG='' FAKE_EPOCHS=1 run "$tmp/out"
check "no answer to the second process fails" has "the container again did not ask within 300 s"

FAKE_RELAY_LOG=$replayed FAKE_AGAIN_LOG=$refused FAKE_EPOCHS=2 run "$tmp/out"
check "two RelayEpochs fail" has "2 RelayEpochs of claim c-1, want 1"

FAKE_RELAY_LOG='level=INFO msg="second AuthorizeStart" result=OK' FAKE_AGAIN_LOG=$refused FAKE_EPOCHS=1 run "$tmp/out"
check "a relay log without its claim fails" has "the relay logged no claim"

FAKE_RELAY_LOG=$replayed FAKE_AGAIN_LOG=$refused FAKE_EPOCHS=1 FAKE_STOPPED='' run "$tmp/out"
check "a node that never comes back fails" has "dra-voip-node did not come back on dravoip-g1-demo-worker and stop within 120 s"

FAKE_RELAY_LOG=$replayed FAKE_AGAIN_LOG=$refused FAKE_EPOCHS=1 FAKE_STOPPED='panic: nil map' run "$tmp/out"
check "a node stopped for another reason fails" has 'dra-voip-node stopped with "panic: nil map", not "record rec-1: reconcile row 9 is not handled yet"'

FAKE_RELAY_LOG=$replayed FAKE_AGAIN_LOG=$refused FAKE_EPOCHS=1 FAKE_SLICE=rewritten run "$tmp/out"
check "a slice written again fails" has "dravoip-g1-demo-worker publishes dev-a again after losing its records"

FAKE_RELAY_LOG=$replayed FAKE_AGAIN_LOG=$refused FAKE_EPOCHS=1 FAKE_SLICE=free run "$tmp/out"
check "a block shown as free fails" has "dravoip-g1-demo-worker shows dev-a without the taints it had"
check "a failure still deletes the cluster" logged cluster.sh "delete dravoip-g1-demo"

FAKE_RELAY_LOG=$replayed FAKE_AGAIN_LOG=$refused FAKE_EPOCHS=1 FAKE_SLICE=gone run "$tmp/out"
check "a slice deleted after the node left is no new write" test "$rc" -eq 0

run "$tmp/none"
check "a directory without a demo run is a usage error" test "$rc" -eq 2

if ((fails)); then
  echo "failures_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "failures_test: $passes checks passed"
