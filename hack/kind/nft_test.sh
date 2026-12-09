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

# Usage: hack/kind/nft_test.sh
#
# Runs hack/kind/nft.sh with a fake podman that keeps the batch it is given
# and, with FAKE_BAD set, refuses it in nft -c, so no container is called.
# Set VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 rc=0 err=
export FAKE_LOG=$tmp/log
# nft.sh would run it instead of the fake podman.
unset CONTAINER_RUNTIME
mkdir "$tmp/bin" "$FAKE_LOG"
cat >"$tmp/bin/podman" <<'FAKE'
#!/usr/bin/env bash
echo "$*" >>"$FAKE_LOG/calls"
case $* in
  'exec -i dravoip-g1-demo-worker nft -c -f -')
    cat >"$FAKE_LOG/checked"
    if [[ -n ${FAKE_BAD:-} ]]; then echo "Error: syntax error" >&2 && exit 1; fi
    ;;
  'exec -i dravoip-g1-demo-worker nft -f -') cat >"$FAKE_LOG/batch" ;;
esac
FAKE
chmod +x "$tmp/bin/podman"

cat >"$tmp/eo.yaml" <<'EOF2'
---
apiVersion: dra.voip/v1alpha1
kind: EndpointOwnership
metadata:
  name: demo.10.89.0.3
spec:
  realm: demo
  localIP: 10.89.0.3
  blocks:
  - name: ep-f61a6f48406132a702f67b14
    advertisedIP: 10.89.0.3
    mediaFirst: 20000
    mediaLast: 20255
    gateIngress: {transport: UDP, bindIP: 10.89.0.3, port: 25001}
    relayBackend: {transport: TCP, bindIP: 127.0.0.1, port: 26001}
    kamailioSetID: 1
    authority: dra
  owners:
  - {machineUUID: 6c1e0f0a, nodeName: dravoip-g1-demo-worker, incarnation: 1, reason: enroll, at: "2026-12-09T00:00:00Z"}
---
apiVersion: dra.voip/v1alpha1
kind: EndpointOwnership
metadata:
  name: demo.10.89.0.4
spec:
  realm: demo
  localIP: 10.89.0.4
  blocks:
  - name: ep-000000000000000000000000
  owners:
  - {machineUUID: 7d2f1a1b, nodeName: dravoip-g1-demo-worker2, incarnation: 1, reason: enroll, at: "2026-12-09T00:00:00Z"}
EOF2

run() { # MANIFESTS
  rc=0
  rm -f "$FAKE_LOG"/*
  PATH=$tmp/bin:$PATH "$hack/nft.sh" dravoip-g1-demo-worker "$1" >"$tmp/out" 2>&1 || rc=$?
  err=$(<"$tmp/out")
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

run "$tmp/eo.yaml"
check "install: exit 0" test "$rc" = 0
check "install: one batch with the counter" \
  grep -qxF 'add counter inet dravoip media-ep-f61a6f48406132a702f67b14' "$FAKE_LOG/batch"
check "install: no counter of another node's block" test "$(grep -c '^add counter' "$FAKE_LOG/batch")" = 1
check "install: checks the same batch first" cmp -s "$FAKE_LOG/checked" "$FAKE_LOG/batch"
check "install: check before install" test "$(head -n 2 "$FAKE_LOG/calls")" == \
  "$(printf 'exec -i dravoip-g1-demo-worker nft %s\n' '-c -f -' '-f -')"
check "install: then lists the table" \
  grep -qxF 'exec dravoip-g1-demo-worker nft list table inet dravoip' "$FAKE_LOG/calls"

FAKE_BAD=1 run "$tmp/eo.yaml"
check "batch nft refuses: fails" test "$rc" != 0
check "batch nft refuses: says why" grep -qF 'syntax error' <<<"$err"
check "batch nft refuses: nothing installed" test ! -e "$FAKE_LOG/batch"

printf -- '---\napiVersion: v1\nkind: Pod\nmetadata:\n  name: relay-1\n' >"$tmp/pod.yaml"
run "$tmp/pod.yaml"
check "no blocks: fails" test "$rc" != 0
check "no blocks: says so" grep -qF 'no blocks of node dravoip-g1-demo-worker in the input' <<<"$err"
check "no blocks: node untouched" test ! -e "$FAKE_LOG/calls"

# Only the second record, which dravoip-g1-demo-worker2 owns.
awk 'NR > 1 && /^---$/ {p = 1} p' "$tmp/eo.yaml" >"$tmp/other.yaml"
run "$tmp/other.yaml"
check "another node's block only: fails" test "$rc" != 0
check "another node's block only: node untouched" test ! -e "$FAKE_LOG/calls"

run "$tmp/missing.yaml"
check "no manifests: fails" test "$rc" != 0
check "no manifests: node untouched" test ! -e "$FAKE_LOG/calls"

if ((fails)); then
  echo "nft_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "nft_test: $passes checks passed"
