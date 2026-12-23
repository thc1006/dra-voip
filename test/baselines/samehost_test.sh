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

# Usage: test/baselines/samehost_test.sh
#
# Checks sockets, grow, placed, scheduling and hostnetwork of
# test/baselines/samehost.sh with fake podman and kubectl on PATH: a
# KubeVoIP Pod runs on the first worker and none on the second, replica
# relay-1 runs on the second (on both with FAKE_TWO=1), and the events are
# those the test writes to events.json. Set VERBOSE=1 to print passing
# checks too.

# The fakes' bodies are expanded when the fakes run.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0
mkdir -p "$tmp/bin" "$tmp/out"
c=dravoip-g1-samehost

cat >"$tmp/bin/podman" <<'EOF'
#!/usr/bin/env bash
echo "$*" >>"$FAKE_LOG"
if [[ ${*:3} == "env PROC_ROOT=/proc ss -uanpH" ]]; then echo "node socket of $2"; else echo "pod socket of ${*: -1}"; fi
EOF
cat >"$tmp/bin/kubectl" <<EOF
#!/usr/bin/env bash
echo "\$*" >>"\$FAKE_LOG.kubectl"
case \$* in
  *spec.nodeName=$c-worker\ *) echo "relay-rtpengine-0-x containerd://c0" ;;
  *instance=relay-0\ *) echo '{"items": [{"spec": {"nodeName": "$c-worker"}}]}' ;;
  *instance=relay-1\ *)
    if [[ -n \${FAKE_TWO:-} ]]; then
      echo '{"items": [{"spec": {"nodeName": "$c-worker"}}, {"spec": {"nodeName": "$c-worker2"}}]}'
    else
      echo '{"items": [{"spec": {"nodeName": "$c-worker2"}}]}'
    fi ;;
  *\ events\ *) cat "$tmp/events.json" ;;
esac
EOF
chmod +x "$tmp/bin/podman" "$tmp/bin/kubectl"

check() { # NAME COMMAND...
  local name=$1
  shift
  if "$@"; then
    passes=$((passes + 1))
    if [[ ${VERBOSE:-} == 1 ]]; then echo "PASS $name"; fi
  else
    fails=$((fails + 1))
    echo "FAIL $name"
  fi
}

rc=0
env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER PATH="$tmp/bin:$PATH" FAKE_LOG="$tmp/podman.log" \
  bash -c '. "$1" "$2" && sockets before' sockets "$here/samehost.sh" "$tmp/out" >/dev/null 2>&1 || rc=$?
check "sockets succeeds" test "$rc" -eq 0
check "sockets lists the node's, then its KubeVoIP Pod's" test "$(cat "$tmp/out/sockets/$c-worker-before.txt")" == \
  "$(printf '%s\n' "# node $c-worker" "node socket of $c-worker" "# pod relay-rtpengine-0-x" "pod socket of c0")"
check "sockets lists only the node's where no KubeVoIP Pod runs" test "$(cat "$tmp/out/sockets/$c-worker2-before.txt")" == \
  "$(printf '%s\n' "# node $c-worker2" "node socket of $c-worker2")"
check "sockets reads the Pod's in its container's network namespace" grep -q "^exec $c-worker sh -c .*nsenter .* -n env PROC_ROOT=/proc ss -uanpH.* sh c0$" "$tmp/podman.log"

rc=0
env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER PATH="$tmp/bin:$PATH" FAKE_LOG="$tmp/podman.log" \
  bash -c '. "$1" "$2" && grow 3 22023 a b a && placed relay-0 "$worker"' grow "$here/samehost.sh" "$tmp/out" >/dev/null 2>&1 || rc=$?
check "grow and placed succeed" test "$rc" -eq 0
check "grow gives replica i the i-th address" grep -qF '"replicas": 3, "media": {"end": 22023}, "network": {"replicaOverrides": '\
'[{"replica":0,"externalAddress":"a"},{"replica":1,"externalAddress":"b"},{"replica":2,"externalAddress":"a"}]}' "$tmp/podman.log.kubectl"
rc=0
env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER PATH="$tmp/bin:$PATH" FAKE_LOG="$tmp/podman.log" FAKE_TWO=1 \
  bash -c '. "$1" "$2" && placed relay-1 "$worker2"' placed "$here/samehost.sh" "$tmp/out" >/dev/null 2>&1 || rc=$?
check "placed fails when a replica has Pods on two nodes" test "$rc" -ne 0

event() { echo "{\"reason\": \"FailedScheduling\", \"involvedObject\": {\"kind\": \"Pod\", \"name\": \"$1\"}}"; }
echo "{\"items\": [$(event relay-rtpengine-1-a-b), $(event relay-rtpengine-2-c-d)]}" >"$tmp/events.json"
env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER PATH="$tmp/bin:$PATH" FAKE_LOG="$tmp/podman.log" \
  bash -c '. "$1" "$2" && scheduling' scheduling "$here/samehost.sh" "$tmp/out" >/dev/null 2>&1 || true
check "scheduling records only replica 2's events" test "$(jq -c '[.items[].involvedObject.name]' "$tmp/out/scheduling.json")" == \
  '["relay-rtpengine-2-c-d"]'
echo "{\"items\": [$(event relay-rtpengine-1-a-b)]}" >"$tmp/events.json"
rc=0
env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER PATH="$tmp/bin:$PATH" FAKE_LOG="$tmp/podman.log" \
  bash -c '. "$1" "$2" && scheduling' scheduling "$here/samehost.sh" "$tmp/out" >/dev/null 2>&1 || rc=$?
check "scheduling fails while only replica 1 failed to schedule" test "$rc" -ne 0

# kubevoip is replaced by a stub that logs its call and the relay it would apply.
echo "{\"items\": [$(event relay-rtpengine-2-c-d)]}" >"$tmp/events.json"
: >"$tmp/podman.log.kubectl"
rc=0
env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER PATH="$tmp/bin:$PATH" FAKE_LOG="$tmp/podman.log" \
  bash -c '. "$1" "$2" && ips=(a b) && kubevoip() { echo "kubevoip $kv_relay" >>"$FAKE_LOG.kubectl"; } && hostnetwork' \
  hostnetwork "$here/samehost.sh" "$tmp/out" >/dev/null 2>&1 || rc=$?
check "hostnetwork succeeds" test "$rc" -eq 0
check "hostnetwork has replica 0 advertise the first worker's address" grep -qx '      externalAddress: a' "$tmp/out/relay-hostnetwork.yaml"
w=$c-worker2 p=pod-security.kubernetes.io
check "hostnetwork places replica 0, then replica 1, then waits for replica 2's events" test \
  "$(sed 's/^.*--kubeconfig [^ ]* //' "$tmp/podman.log.kubectl")" == "$(cat <<EOF
create namespace kubevoip
label namespace kubevoip $p/enforce=privileged $p/audit=privileged $p/warn=privileged
taint node $w dravoip.test/samehost=:NoSchedule
kubevoip $tmp/out/relay-hostnetwork.yaml
taint node $w dravoip.test/samehost:NoSchedule-
patch -n kubevoip mediarelay relay --type merge -p {"spec": {"replicas": 2, "media": {"end": 22015}, "network": {"replicaOverrides": [{"replica":0,"externalAddress":"a"},{"replica":1,"externalAddress":"b"}]}}}
get -n kubevoip deployment relay-rtpengine-1
rollout status -n kubevoip deployment/relay-rtpengine-1 --timeout=300s
get -n kubevoip pods -l app.kubernetes.io/instance=relay-0 -o json
get -n kubevoip pods -l app.kubernetes.io/instance=relay-1 -o json
patch -n kubevoip mediarelay relay --type merge -p {"spec": {"replicas": 3, "media": {"end": 22023}, "network": {"replicaOverrides": [{"replica":0,"externalAddress":"a"},{"replica":1,"externalAddress":"b"},{"replica":2,"externalAddress":"a"}]}}}
get -n kubevoip events --field-selector reason=FailedScheduling -o json
EOF
)"

if ((fails)); then
  echo "samehost_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "samehost_test: $passes checks passed"
