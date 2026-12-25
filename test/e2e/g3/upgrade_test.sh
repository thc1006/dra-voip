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

# Usage: test/e2e/g3/upgrade_test.sh
#
# Checks, in a shell that sources test/e2e/g3/upgrade.sh, that its three
# steps run with a fake helm and kubectl and no cluster, and scrape the
# metrics after each, and that a failed helm fails
# the run, but for a rollback past HEAD's state schema; and that reads and
# writes find the schemas in this tree's internal/state/schema.go and in
# one with other numbers. Set VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0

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

# steps SCHEMAS FAILING: the steps of a run whose schemas.txt is SCHEMAS,
# with a helm that fails in step FAILING, 1 to 3, or 0 for none. It sets rc
# to the run's exit status.
steps() {
  rm -rf "$tmp/out" && mkdir "$tmp/out"
  echo "$1" >"$tmp/out/schemas.txt"
  rc=0
  # shellcheck disable=SC2016 # expanded by the inner shell
  env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER bash -c '
    set -o errexit -o nounset -o pipefail
    failing=$3
    . "$1" "$2"
    helm=fake_helm n=0 kubectl=(fake_kubectl)
    fake_helm() { n=$((n + 1)); [[ $n != "$failing" ]]; }
    fake_kubectl() {
      if [[ $2 == --raw ]]; then echo "$3"; else printf "%s\n" "n1 dra-voip-node w1" "c1 voip-controller w2"; fi
    }
    confirmations() { echo 0; }
    media_after() { :; }
    call() { :; }
    mark() { :; }
    cluster_state() { :; }
    make() { :; }
    during upgrade upgrade dra-voip
    during rollback rollback dra-voip 1
    during upgrade-2 upgrade dra-voip
    check_steps' upgrade "$here/upgrade.sh" "$tmp/out" "$2" >/dev/null 2>&1 || rc=$?
}

steps "3 3" 0
check "a run whose helm passes passes" test "$rc" -eq 0
check "each step writes its helm's exit code" test "$(cat "$tmp/out"/helm-{upgrade,rollback,upgrade-2}-rc.txt)" == $'0\n0\n0'
check "each step keeps a scrape of dra-voip-node and voip-controller" test \
  "$(cat "$tmp/out"/metrics-{upgrade,rollback,upgrade-2}/{dra-voip-node-w1,voip-controller-w2}.txt | sort -u)" == \
  $'/api/v1/namespaces/dra-voip-system/pods/c1:9400/proxy/metrics\n/api/v1/namespaces/dra-voip-system/pods/n1:29400/proxy/metrics'
steps "3 3" 2
check "a failed rollback fails the run" test "$rc" -eq 1
steps "2 3" 2
check "a failed rollback past HEAD's schema passes the run" test "$rc" -eq 0
check "the judge still gets the failed rollback's exit code" test "$(cat "$tmp/out/helm-rollback-rc.txt")" == 1
steps "2 3" 1
check "a failed upgrade fails a run past HEAD's schema" test "$rc" -eq 1
steps "2 3" 3
check "a failed second upgrade fails a run past HEAD's schema" test "$rc" -eq 1

# schemas TREE prints what reads and writes print for TREE.
schemas() {
  # shellcheck disable=SC2016 # expanded by the inner shell
  env -u CONTAINER_RUNTIME -u DRAVOIP_DEMO_CLUSTER bash -c '
    set -o errexit -o nounset -o pipefail
    . "$1" "$2"
    echo "$(reads "$3") $(writes "$3")"' schemas "$here/upgrade.sh" "$tmp/out" "$1" 2>&1
}

read -r r w <<<"$(schemas "${here%/test/e2e/g3}")"
check "this tree's schema.go gives one schema read and one written" test "$w" -gt 0 -a "$r" -ge "$w"
mkdir -p "$tmp/tree/internal/state"
sed -e 's/^const TargetSchema = .*/const TargetSchema = 10/' -e 's/^var SupportedSchemas = .*/var SupportedSchemas = []uint32{2, 10, 9}/' \
  "${here%/test/e2e/g3}/internal/state/schema.go" >"$tmp/tree/internal/state/schema.go"
check "the highest schema read is taken as a number" test "$(schemas "$tmp/tree")" == "10 10"

if ((fails)); then
  echo "upgrade_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "upgrade_test: $passes checks passed"
