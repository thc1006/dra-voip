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

# Usage: hack/fetch-helm_test.sh
#
# Runs hack/fetch-helm.sh with a stubbed host and download, so it needs no
# network. Set VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script=$hack/fetch-helm.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# shellcheck source=hack/lib/selftest.sh
source "$hack/lib/selftest.sh"
rc=0 err='' out=''
dir=$tmp/helm
unset DRAVOIP_HELM

# A fake release per version, with a README that must not be extracted.
sum() { sha256sum "$1" | cut -d' ' -f1; }
for v in v4.3.3 v3.22.2; do
  mkdir -p "$tmp/fake/$v/linux-amd64"
  echo "helm $v" >"$tmp/fake/$v/linux-amd64/helm"
  echo readme >"$tmp/fake/$v/linux-amd64/README.md"
  tar -czf "$tmp/fake/$v.tar.gz" -C "$tmp/fake/$v" linux-amd64
done
tgz4=$(sum "$tmp/fake/v4.3.3.tar.gz") tgz3=$(sum "$tmp/fake/v3.22.2.tar.gz")
bin4=$(sum "$tmp/fake/v4.3.3/linux-amd64/helm") bin3=$(sum "$tmp/fake/v3.22.2/linux-amd64/helm")

cat >"$tmp/driver.sh" <<'DRIVER'
source "$SCRIPT"
host() { echo "$FAKE_HOST"; }
fetch() {
  echo "$1" >>"$FAKE_LOG"
  case $1 in
    */helm-v4.3.3-linux-amd64.tar.gz) cp "$FAKE/v4.3.3.tar.gz" "$2" ;;
    */helm-v3.22.2-linux-amd64.tar.gz) cp "$FAKE/v3.22.2.tar.gz" "$2" ;;
    */helm-v4.3.3-linux-amd64.tar.gz.sha256sum) printf '%s  helm-v4.3.3-linux-amd64.tar.gz\n' "$FAKE_REL4" >"$2" ;;
    */helm-v3.22.2-linux-amd64.tar.gz.sha256sum) printf '%s  helm-v3.22.2-linux-amd64.tar.gz\n' "$FAKE_REL3" >"$2" ;;
    *) return 1 ;;
  esac
}
tgz_sums=([v4.3.3]=$FAKE_TGZ4 [v3.22.2]=$FAKE_TGZ3)
bin_sums=([v4.3.3]=$FAKE_BIN4 [v3.22.2]=$FAKE_BIN3)
main "$@"
DRIVER

# run [VAR=VALUE...]: runs the script with $opts on DIR with every sum
# matching unless overridden, as in "run FAKE_TGZ4=0".
opts=()
run() {
  rm -f "$tmp/fetch.log"
  rc=0
  env SCRIPT="$script" FAKE="$tmp/fake" FAKE_LOG="$tmp/fetch.log" FAKE_HOST=Linux/x86_64 \
    FAKE_REL4="$tgz4" FAKE_REL3="$tgz3" FAKE_TGZ4="$tgz4" FAKE_TGZ3="$tgz3" FAKE_BIN4="$bin4" FAKE_BIN3="$bin3" \
    "$@" bash "$tmp/driver.sh" "${opts[@]}" "$dir" >"$tmp/out" 2>"$tmp/err" || rc=$?
  out=$(<"$tmp/out") err=$(<"$tmp/err")
}
# detail: what check prints under a fail.
detail() { echo "rc=$rc"; printf '%s\n' "$err"; }
fetches() {
  local n=0
  if [[ -f $tmp/fetch.log ]]; then n=$(wc -l <"$tmp/fetch.log"); fi
  [[ $n -eq $1 ]]
}
has() { grep -qF "$1" <<<"$err"; }
files() { [[ $(cd "$dir" 2>/dev/null && find . -mindepth 1 | sort | tr '\n' ' ') == "$1" ]]; }
fresh() { rm -rf "$dir"; }

pins=$(
  # shellcheck source=/dev/null
  source "$script"
  echo "${versions[*]:-}"
  for v in v4.3.3 v3.22.2; do
    [[ ${tgz_sums[$v]:-} =~ ^[0-9a-f]{64}$ && ${bin_sums[$v]:-} =~ ^[0-9a-f]{64}$ ]] && echo "$v ok"
  done
)
check "pins Helm v4.3.3 and v3.22.2 with two sha256 each" test "$pins" == "v4.3.3 v3.22.2
v4.3.3 ok
v3.22.2 ok"

fresh
run FAKE_HOST=Darwin/arm64
check "other host fails" test "$rc" -ne 0
check "other host is reported" has "linux amd64 only, not Darwin/arm64"
check "other host downloads nothing" fetches 0

run
check "match succeeds" test "$rc" -eq 0
check "match fetches the official URLs" test "$(<"$tmp/fetch.log")" == "https://get.helm.sh/helm-v4.3.3-linux-amd64.tar.gz
https://get.helm.sh/helm-v4.3.3-linux-amd64.tar.gz.sha256sum
https://get.helm.sh/helm-v3.22.2-linux-amd64.tar.gz
https://get.helm.sh/helm-v3.22.2-linux-amd64.tar.gz.sha256sum"
check "match installs only the two binaries" files "./v3.22.2 ./v3.22.2/helm ./v4.3.3 ./v4.3.3/helm "
check "match installs executables" test -x "$dir/v4.3.3/helm" -a -x "$dir/v3.22.2/helm"
check "match installs each version's binary" test "$(<"$dir/v3.22.2/helm")" == "helm v3.22.2"
check "match prints the directory" test "$out" == "$dir"

run
check "installed binaries are reused" test "$rc" -eq 0
check "reuse downloads nothing" fetches 0

opts=(-bin)
run
opts=()
check "-bin prints the first version's helm" test "$rc" -eq 0 -a "$out" == "$dir/v4.3.3/helm"
copies=$(cd "$hack/.." && grep -rlF --include='*.sh' --include='*.yml' --exclude='fetch-helm*.sh' v4.3.3 hack test .github) || true
check "no other script or workflow names that version: $copies" test -z "$copies"

echo changed >"$dir/v3.22.2/helm"
run
check "changed binary is fetched again, alone" fetches 2
check "changed binary is replaced" test "$(<"$dir/v3.22.2/helm")" == "helm v3.22.2"

# A host's own copy, of which one binary matches.
mkdir -p "$tmp/host/v4.3.3" "$tmp/host/v3.22.2"
cp "$tmp/fake/v4.3.3/linux-amd64/helm" "$tmp/host/v4.3.3/"
echo changed >"$tmp/host/v3.22.2/helm"
fresh
run DRAVOIP_HELM="$tmp/host"
check "a host's copy that matches is not fetched" test "$rc" -eq 0 -a "$(head -n 1 "$tmp/fetch.log")" == https://get.helm.sh/helm-v3.22.2-linux-amd64.tar.gz
check "a host's copy that does not match is fetched" fetches 2
check "DIR gets the pinned binaries" test "$(cat "$dir/v4.3.3/helm" "$dir/v3.22.2/helm")" == "helm v4.3.3
helm v3.22.2"
check "DIR gets executables" test -x "$dir/v4.3.3/helm" -a -x "$dir/v3.22.2/helm"
check "DIR gets nothing else" files "./v3.22.2 ./v3.22.2/helm ./v4.3.3 ./v4.3.3/helm "
check "the host's copy stays as it was" test "$(<"$tmp/host/v3.22.2/helm")" == changed
fresh
run DRAVOIP_HELM="$tmp/none"
check "a host without a copy fetches both" fetches 4

# NAME, the version it breaks, then the override that breaks one sum.
for c in "helm-v4.3.3-linux-amd64.tar.gz v4.3.3 FAKE_TGZ4=$tgz3" \
  "helm-v4.3.3-linux-amd64.tar.gz v4.3.3 FAKE_REL4=$tgz3" \
  "helm-v3.22.2-linux-amd64/helm v3.22.2 FAKE_BIN3=$bin4"; do
  read -r name v set <<<"$c"
  fresh
  run "$set"
  check "${set%%=*} fails" test "$rc" -ne 0
  check "${set%%=*} is reported" has "sha256 mismatch for $name"
  check "${set%%=*} installs no $v" test ! -e "$dir/$v/helm"
done

# fetched MISSES runs the script's own fetch, with a curl that cannot resolve
# the host MISSES times and a sleep that takes no time but counts toward the
# budget.
fetched() {
  misses=$1 rc=0
  rm -f "$tmp/curl.log"
  # shellcheck disable=SC2317 # fetch calls the fakes
  (
    # shellcheck source=/dev/null
    source "$script"
    timeout() { "${@:2}"; }
    curl() {
      echo curl >>"$tmp/curl.log"
      (($(wc -l <"$tmp/curl.log") > misses)) || return 6
    }
    sleep() { SECONDS=$((SECONDS + $1)); }
    SECONDS=0
    fetch https://get.helm.sh/x "$tmp/x"
  ) 2>"$tmp/err" || rc=$?
  err=$(<"$tmp/err")
}
tries() { [[ $(wc -l <"$tmp/curl.log") -eq $1 ]]; }
fetched 5
check "a name that resolves later is fetched" test "$rc" -eq 0
check "a name that resolves later takes six tries" tries 6
fetched 100
check "a name that never resolves fails" test "$rc" -eq 6
check "a name that never resolves is tried for the budget" tries 16

if ((fails)); then
  echo "fetch-helm_test.sh: $fails failed, $passes passed" >&2
  exit 1
fi
echo "fetch-helm_test.sh: $passes passed"
