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

# Usage: hack/kind/cluster_test.sh
#
# Runs hack/kind/cluster.sh with fake kind, podman and sleep on PATH, so no
# cluster or container is made. The fake podman keeps a cluster's nodes,
# network and volumes in files, and the fake kind deletes them after failing
# FAKE_DELETE_FAILS times. Set VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 rc=0 err=
name=dravoip-g1-t
export FAKE_LOG=$tmp/log FAKE_STATE=$tmp/state FAKE_FAIL='' FAKE_DELETE_FAILS=0

mkdir "$tmp/bin"
cat >"$tmp/bin/kind" <<'EOF'
#!/usr/bin/env bash
echo "$* in $PWD with ${KIND_EXPERIMENTAL_PROVIDER:-} ${KIND_EXPERIMENTAL_PODMAN_NETWORK:-}" >>"$FAKE_LOG/kind"
case $1 in
  create)
    : >"$FAKE_STATE/network"
    # The control plane's extraMounts path is relative to the working dir.
    [[ -f hack/kind/pod-security.yaml && $FAKE_FAIL != create ]] ||
      { echo 'create failed' >&2 && exit 1; }
    ;;
  delete)
    echo >>"$FAKE_LOG/deletes"
    if (($(wc -l <"$FAKE_LOG/deletes") <= FAKE_DELETE_FAILS)); then
      echo 'given PID did not die within timeout' >&2
      exit 1
    fi
    rm -f "$FAKE_STATE/containers"
    [[ $FAKE_FAIL == volumes ]] || rm -f "$FAKE_STATE/volumes"
    ;;
esac
EOF
cat >"$tmp/bin/podman" <<'EOF'
#!/usr/bin/env bash
echo "$*" >>"$FAKE_LOG/podman"
case "$1 $2" in
  'ps -a') cat "$FAKE_STATE/containers" 2>/dev/null || true ;;
  'network exists') [[ -e $FAKE_STATE/network ]] ;;
  'network rm') [[ -e $FAKE_STATE/containers ]] || rm "$FAKE_STATE/network" ;;
  'volume ls') cat "$FAKE_STATE/volumes" 2>/dev/null || echo '[]' ;;
  # Like podman, refuses a volume that a container uses.
  'volume rm')
    [[ ! -e $FAKE_STATE/containers ]] &&
      jq --arg v "$3" 'map(select(.Name != $v))' "$FAKE_STATE/volumes" >"$FAKE_STATE/v" &&
      mv "$FAKE_STATE/v" "$FAKE_STATE/volumes"
    ;;
esac
EOF
cat >"$tmp/bin/sleep" <<'EOF'
#!/usr/bin/env bash
echo "$*" >>"$FAKE_LOG/sleep"
EOF
chmod +x "$tmp"/bin/*

# cluster: the state of a cluster left on the host, with an anonymous volume
# of another cluster whose name starts the same.
cluster() {
  rm -rf "$tmp/state"
  mkdir "$tmp/state"
  printf 'container %s Exited (137)\n' "$name-control-plane" "$name-worker" >"$tmp/state/containers"
  : >"$tmp/state/network"
  cat >"$tmp/state/volumes" <<EOF
[{"Name": "v1", "Labels": {"$name-worker": "true"}}, {"Name": "v2", "Labels": {}},
 {"Name": "v3", "Labels": {"$name-x-worker": "true"}}, {"Name": "v4", "Labels": null}]
EOF
}
run() { # ARGS...
  rm -rf "$tmp/log" "$tmp/out"
  mkdir "$tmp/log" "$tmp/out"
  : >"$tmp/out/kubeconfig"
  rc=0
  (cd / && PATH=$tmp/bin:$PATH "$hack/cluster.sh" "$@") >/dev/null 2>"$tmp/err" || rc=$?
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
lacks() { ! grep -qF -- "$1" <<<"$err"; }
calls() { [[ $(grep -c -- "$2" "$tmp/log/$1" 2>/dev/null) -eq $3 ]]; }
root=$(cd "$hack/../.." && pwd)

cluster
run create "$name" "$tmp/out"
check "create succeeds" test "$rc" -eq 0
check "create uses the G1 config, image and own kubeconfig" grep -qxF \
  "create cluster --name $name --config hack/kind/cluster.yaml --image localhost/dra-voip/kind-node:v1.37.3 --kubeconfig $tmp/out/kubeconfig --wait 300s in $root with podman $name" \
  "$tmp/log/kind"

cluster
FAKE_FAIL=create run create "$name" "$tmp/out"
check "failed create fails" test "$rc" -ne 0
check "failed create deletes the cluster" calls kind "^delete cluster --name $name " 1
check "failed create removes the network" test ! -e "$tmp/state/network"

# Delete retries and reports residue.
cluster
FAKE_DELETE_FAILS=1 run delete "$name" "$tmp/out"
check "delete retries after a failure" test "$rc" -eq 0
check "delete uses the cluster's kubeconfig" calls kind \
  "^delete cluster --name $name --kubeconfig $tmp/out/kubeconfig " 2
check "delete waits before retrying" calls sleep '^10$' 1
check "delete removes the network" calls podman "^network rm $name\$" 1
check "delete removes the kubeconfig" test ! -e "$tmp/out/kubeconfig"
check "nothing left is reported" lacks "left after deleting"

cluster
FAKE_FAIL=volumes run delete "$name" "$tmp/out"
check "delete removes the volumes kind left" calls podman '^volume rm ' 1
check "delete removes the cluster's volume" calls podman '^volume rm v1$' 1
check "volumes kind left are not reported" test "$rc" -eq 0

cluster
FAKE_DELETE_FAILS=9 run delete "$name" "$tmp/out"
check "failed delete fails" test "$rc" -ne 0
check "failed delete tries four times" calls kind '^delete cluster' 4
check "failed delete reports the nodes" has "container $name-worker Exited (137)"
check "failed delete reports the network" has "network $name"
check "failed delete reports the cluster's volume" has "volume v1"
check "failed delete reports no other volume" lacks "volume v3"
check "failed delete keeps the kubeconfig" test -e "$tmp/out/kubeconfig"

run delete kind "$tmp/out"
check "other cluster name refused" test "$rc" -eq 2
check "other cluster name is reported" has "does not start with dravoip-g1-"
check "other cluster name runs nothing" test ! -e "$tmp/log/kind"

if ((fails)); then
  echo "cluster_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "cluster_test: $passes checks passed"
