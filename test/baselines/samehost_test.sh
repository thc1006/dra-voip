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
# Checks sockets, grow and placed of test/baselines/samehost.sh with fake
# podman and kubectl on PATH: a KubeVoIP Pod runs on the first worker and
# none on the second, and replica relay-1 has Pods on both.
# Set VERBOSE=1 to print passing checks too.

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
  *instance=relay-1\ *) echo '{"items": [{"spec": {"nodeName": "$c-worker"}}, {"spec": {"nodeName": "$c-worker2"}}]}' ;;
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
env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER PATH="$tmp/bin:$PATH" FAKE_LOG="$tmp/podman.log" \
  bash -c '. "$1" "$2" && placed relay-1 "$worker2"' placed "$here/samehost.sh" "$tmp/out" >/dev/null 2>&1 || rc=$?
check "placed fails when a replica has Pods on two nodes" test "$rc" -ne 0

# kubevoip is replaced by a stub that logs its call and stops the run.
: >"$tmp/podman.log.kubectl"
env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER PATH="$tmp/bin:$PATH" FAKE_LOG="$tmp/podman.log" \
  bash -c '. "$1" "$2" && ips=(a b) && kubevoip() { echo kubevoip >>"$FAKE_LOG.kubectl"; exit 0; } && hostnetwork' \
  hostnetwork "$here/samehost.sh" "$tmp/out" >/dev/null 2>&1 || true
privileged='pod-security.kubernetes.io/enforce=privileged pod-security.kubernetes.io/audit=privileged pod-security.kubernetes.io/warn=privileged'
check "hostnetwork makes KubeVoIP's namespace privileged before the install" test \
  "$(grep -E '(namespace|^kubevoip)' "$tmp/podman.log.kubectl" | sed 's/^.*--kubeconfig [^ ]* //')" == \
  "$(printf '%s\n' "create namespace kubevoip" "label namespace kubevoip $privileged" kubevoip)"

if ((fails)); then
  echo "samehost_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "samehost_test: $passes checks passed"
