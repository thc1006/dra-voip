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

# Usage: hack/fetch-suite-artifacts_test.sh
#
# Runs hack/fetch-suite-artifacts.sh with a gh that writes two artifacts,
# each a suite with SHA256SUMS, and breaks one as FAKE_BREAK says.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0

mkdir "$tmp/bin"
cat >"$tmp/bin/gh" <<'FAKE'
#!/usr/bin/env bash
[[ "$*" == "run download 42 --dir "* ]] || exit 1
for a in baseline-evidence-42-1 baseline-evidence-42-2; do
  mkdir -p "$5/$a/r1/capture"
  echo run >"$5/$a/r1/run.json"
  echo pcap >"$5/$a/r1/capture/bridge.pcap"
  echo '{}' >"$5/$a/suite.json"
  (cd "$5/$a" && sha256sum r1/run.json r1/capture/bridge.pcap >SHA256SUMS)
done
a=$5/baseline-evidence-42-2
case ${FAKE_BREAK-} in
  missing) rm "$a/r1/capture/bridge.pcap" ;;
  changed) echo x >>"$a/r1/run.json" ;;
  nosums) rm "$a/SHA256SUMS" ;;
esac
FAKE
chmod +x "$tmp/bin/gh"

# check NAME WANT RUN SAYS [VAR=VALUE]...: fetches RUN into a new
# directory; it must exit WANT and say SAYS.
check() {
  local name=$1 want=$2 run=$3 says=$4 rc=0
  shift 4
  rm -rf "${tmp:?}/out"
  env PATH="$tmp/bin:$PATH" "$@" "$hack/fetch-suite-artifacts.sh" "$run" "$tmp/out" >"$tmp/log" 2>&1 || rc=$?
  if [[ $rc != "$want" ]] || ! grep -qF -- "$says" "$tmp/log"; then
    echo "FAIL $name: exit $rc, want $want and \"$says\"; output: $(<"$tmp/log")"
    fails=$((fails + 1))
  fi
}

check fetch 0 42 "fetched 2 artifacts of run 42"
check "missing file" 1 42 "r1/capture/bridge.pcap: FAILED open or read" FAKE_BREAK=missing
check "changed file" 1 42 "r1/run.json: FAILED" FAKE_BREAK=changed
check "no SHA256SUMS" 1 42 "baseline-evidence-42-2: no SHA256SUMS" FAKE_BREAK=nosums
check "gh fails" 1 43 "could not download the artifacts of run 43"
check "not a run ID" 1 '42;x' "is not a run ID"

mkdir -p "$tmp/full" && touch "$tmp/full/x"
rc=0
PATH="$tmp/bin:$PATH" "$hack/fetch-suite-artifacts.sh" 42 "$tmp/full" >/dev/null 2>"$tmp/err" || rc=$?
if [[ $rc != 1 ]] || [[ -e $tmp/full/baseline-evidence-42-1 ]]; then
  echo "FAIL not empty: exit $rc, $(ls "$tmp/full")"
  fails=$((fails + 1))
fi

((fails == 0)) || exit 1
echo "fetch-suite-artifacts: all checks pass"
