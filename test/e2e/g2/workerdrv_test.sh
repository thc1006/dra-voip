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

# workerdrv_test.sh runs workerdrv.sh on kind and on the lab against
# fakes of the libraries it sources, and checks the commands each
# function gives kubectl and the files dry and dry_patch keep.

set -o errexit -o nounset -o pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
fails=0
fail() {
  echo "FAIL: $*" >&2
  fails=$((fails + 1))
}

mkdir -p "$T/root/test/e2e/g2" "$T/root/hack/lab" "$T/bin"
cp "$here/workerdrv.sh" "$T/root/test/e2e/g2/"
# The fake kubectl logs its argument count and arguments, and fails on a
# request named bad.
cat >"$T/bin/kubectl" <<'SH'
#!/bin/bash
echo "kubectl $#: $*" >>"$T/calls"
[[ $* != *bad* ]] || { echo "Error from server (Forbidden): denied" >&2; exit 1; }
echo '{"kind": "Pod"}'
SH
sed -i "2a T=$T" "$T/bin/kubectl"
chmod +x "$T/bin/kubectl"
cat >"$T/root/test/e2e/g2/lib.sh" <<'SH'
out=$1
kubectl=(kubectl --kubeconfig "$out/cluster/kubeconfig")
g2_up() { echo "g2_up $*" >>"$T/calls"; }
wait_for() { echo "wait_for $*" >>"$T/calls"; }
SH
cat >"$T/root/hack/lab/lib.sh" <<'SH'
k() { kubectl --kubeconfig lab "$@"; }
log() { echo "log $*" >>"$T/calls"; }
wait_for() { eval "$2" >/dev/null; }
SH
cat >"$T/driver.sh" <<'SH'
set -o errexit -o nounset -o pipefail
source "$T/root/test/e2e/g2/workerdrv.sh"
drv_up
kc get pods >/dev/null
echo '{"kind": "Pod"}' | dry good system:serviceaccount:x:y
echo '{}' | dry bad ""
dry_patch image "" voip-ns1 relay-1 '[{"op": "test"}]'
await 10 "a pod" kc get pod "relay 1"
SH

# drive ENV... runs the driver with ENV in a new OUT_DIR, $T/out.
drive() {
  rm -rf "$T/out" "$T/calls"
  mkdir "$T/out"
  env T="$T" PATH="$T/bin:$PATH" "$@" bash "$T/driver.sh" "$T/out" || fail "$*: exit $?"
}

drive STAGE=
grep -qx 'g2_up 2' "$T/calls" || fail "kind: no g2_up 2: $(cat "$T/calls")"
grep -qx "kubectl 4: --kubeconfig $T/out/cluster/kubeconfig get pods" "$T/calls" || fail "kind: kc: $(cat "$T/calls")"
grep -qx 'wait_for 10 a pod kc get pod relay 1' "$T/calls" || fail "kind: await: $(cat "$T/calls")"

drive STAGE=stage
if grep -q g2_up "$T/calls"; then fail "lab: drv_up made a cluster"; fi
grep -qx 'kubectl 4: --kubeconfig lab get pods' "$T/calls" || fail "lab: kc: $(cat "$T/calls")"
# The pod name keeps its space through the lab's eval.
grep -qx 'kubectl 5: --kubeconfig lab get pod relay 1' "$T/calls" || fail "lab: await: $(cat "$T/calls")"
grep -qx "kubectl 10: --kubeconfig lab create --dry-run=server -o json -f $T/out/requests/good.json --as system:serviceaccount:x:y" "$T/calls" ||
  fail "dry: $(cat "$T/calls")"
grep -qx "kubectl 8: --kubeconfig lab create --dry-run=server -o json -f $T/out/requests/bad.json" "$T/calls" ||
  fail "dry without a user: $(cat "$T/calls")"
grep -qx 'kubectl 13: --kubeconfig lab patch --dry-run=server -o json -n voip-ns1 pod relay-1 --type=json -p \[{"op": "test"}\]' "$T/calls" ||
  fail "dry_patch: $(cat "$T/calls")"
[[ $(cat "$T/out/requests/good.json") == '{"kind": "Pod"}' && $(cat "$T/out/replies/good.txt") == '{"kind": "Pod"}' ]] ||
  fail "dry admitted: $(cat "$T/out/requests/good.json" "$T/out/replies/good.txt")"
[[ $(cat "$T/out/replies/bad.txt") == 'Error from server (Forbidden): denied' ]] || fail "dry denied: $(cat "$T/out/replies/bad.txt")"
[[ $(cat "$T/out/requests/image.json") == '[{"op": "test"}]' ]] || fail "dry_patch request: $(cat "$T/out/requests/image.json")"

if ((fails)); then exit 1; fi
echo "workerdrv_test.sh: ok"
