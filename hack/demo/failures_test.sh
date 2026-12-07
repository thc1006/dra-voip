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
# needed. FAKE_RELAY_LOG is the relay's log, FAKE_EPOCHS the number of
# RelayEpochs and FAKE_DEVICE the device the worker's slice lists. Set
# VERBOSE=1 to print passing checks too.

# The fakes' bodies are expanded when the fakes run.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 rc=0 err=
export FAKE_LOG=$tmp/log
refused='level=INFO msg="second AuthorizeStart" result=AlreadyAuthorized detail="epoch held" err=<nil>'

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
  "get relayepochs") jq -n --argjson n "$FAKE_EPOCHS" "{items: [range(\$n) | {}]}" ;;
  "get endpointownerships") echo "{\"items\": [{\"spec\": {\"blocks\": [{\"name\": \"dev-a\"}]}}]}" ;;
  "get resourceslices") echo "{\"items\": [{\"spec\": {\"nodeName\": \"dravoip-g1-demo-worker\", \"devices\": [{\"name\": \"$FAKE_DEVICE\"}]}}]}" ;;
  "logs -n") [[ $6 != relay-1 ]] || echo "$FAKE_RELAY_LOG" ;;
esac'

run() { # ARGS...
  rm -rf "$tmp/log" "$tmp/out"
  mkdir -p "$tmp/log" "$tmp/out/cluster"
  printf '    command:\n    - /opt/voip-relay/voip-relay\n    - run\n    - --demo-media\n' >"$tmp/out/manifests.yaml"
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

FAKE_RELAY_LOG=$refused FAKE_EPOCHS=1 FAKE_DEVICE=dev-b run "$tmp/out"
check "both failures are stopped" test "$rc" -eq 0
check "the relay asks for a second epoch" grep -qx -- '    - --demo-authorize-twice' "$tmp/out/twice.yaml"
check "the second request follows the demo media" test "$(sed -n 5p "$tmp/out/twice.yaml")" == '    - --demo-authorize-twice'
check "the node leaves the worker" logged kubectl '"nodeSelector":{"dra.voip/demo":"away"}'
check "the worker loses state.db" logged podman "exec dravoip-g1-demo-worker rm /var/lib/dra-voip/state.db"
check "the node comes back" logged kubectl '"path":"/spec/template/spec/nodeSelector/dra.voip~1demo"'
check "the end is written down" test "$(tail -1 "$tmp/out/failures.txt")" == "failures: done"
check "the relay is in voip-ns1" logged kubectl "wait -n voip-ns1 --for=condition=Ready pod/relay-1"
check "the cluster is deleted" logged cluster.sh "delete dravoip-g1-demo $tmp/out/cluster"

FAKE_RELAY_LOG='level=INFO msg="second AuthorizeStart" result=OK' FAKE_EPOCHS=1 FAKE_DEVICE=dev-b run "$tmp/out"
check "a second epoch granted fails" has "the second AuthorizeStart was not refused with AlreadyAuthorized"

FAKE_RELAY_LOG=$refused FAKE_EPOCHS=2 FAKE_DEVICE=dev-b run "$tmp/out"
check "two RelayEpochs fail" has "2 RelayEpochs, want 1"

FAKE_RELAY_LOG=$refused FAKE_EPOCHS=1 FAKE_DEVICE=dev-a run "$tmp/out"
check "a block published again fails" has "dravoip-g1-demo-worker publishes dev-a again after losing its records"
check "a failure still deletes the cluster" logged cluster.sh "delete dravoip-g1-demo"

run "$tmp/none"
check "a directory without a demo run is a usage error" test "$rc" -eq 2

if ((fails)); then
  echo "failures_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "failures_test: $passes checks passed"
