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

# Usage: hack/fetch-control-plane_test.sh
#
# Runs hack/fetch-control-plane.sh with a stubbed host and download, so it
# needs no network. Set VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script=$hack/fetch-control-plane.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 rc=0 err='' out=''
dir=$tmp/cp

# Fake release files: an apiserver, and an etcd tarball with a README that
# must not be extracted.
mkdir -p "$tmp/fake/etcd-v3.7.0-linux-amd64"
echo apiserver >"$tmp/fake/kube-apiserver"
echo etcd >"$tmp/fake/etcd-v3.7.0-linux-amd64/etcd"
echo readme >"$tmp/fake/etcd-v3.7.0-linux-amd64/README.md"
tar -czf "$tmp/fake/etcd.tar.gz" -C "$tmp/fake" etcd-v3.7.0-linux-amd64
sum() { sha256sum "$1" | cut -d' ' -f1; }
api_sum=$(sum "$tmp/fake/kube-apiserver")
tgz_sum=$(sum "$tmp/fake/etcd.tar.gz")
etcd_sum=$(sum "$tmp/fake/etcd-v3.7.0-linux-amd64/etcd")

cat >"$tmp/driver.sh" <<'EOF'
source "$SCRIPT"
host() { echo "$FAKE_HOST"; }
fetch() {
  echo "$1" >>"$FAKE_LOG"
  case $1 in
    */kube-apiserver) cp "$FAKE/kube-apiserver" "$2" ;;
    */kube-apiserver.sha256) printf '%s\n' "$FAKE_API_RELEASE" >"$2" ;;
    */etcd-v3.7.0-linux-amd64.tar.gz) cp "$FAKE/etcd.tar.gz" "$2" ;;
    */SHA256SUMS) printf '%s\n' "$FAKE_SUMS" >"$2" ;;
    *) return 1 ;;
  esac
}
apiserver_sum=$FAKE_API_PIN etcd_sum=$FAKE_TGZ_PIN etcd_binary_sum=$FAKE_ETCD_PIN
main "$@"
EOF

# run [VAR=VALUE...]: runs the script on DIR with every sum matching unless
# overridden, as in "run FAKE_API_PIN=0".
run() {
  rm -f "$tmp/fetch.log"
  rc=0
  env SCRIPT="$script" FAKE="$tmp/fake" FAKE_LOG="$tmp/fetch.log" FAKE_HOST=Linux/x86_64 \
    FAKE_API_RELEASE="$api_sum" FAKE_API_PIN="$api_sum" FAKE_TGZ_PIN="$tgz_sum" \
    FAKE_ETCD_PIN="$etcd_sum" FAKE_SUMS="$tgz_sum  etcd-v3.7.0-linux-amd64.tar.gz" \
    "$@" bash "$tmp/driver.sh" "$dir" >"$tmp/out" 2>"$tmp/err" || rc=$?
  out=$(<"$tmp/out") err=$(<"$tmp/err")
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
fetches() {
  local n=0
  if [[ -f $tmp/fetch.log ]]; then n=$(wc -l <"$tmp/fetch.log"); fi
  [[ $n -eq $1 ]]
}
has() { grep -qF "$1" <<<"$err"; }
files() { [[ $(find "$dir" -mindepth 1 -maxdepth 1 -printf '%f\n' | sort | tr '\n' ' ') == "$1" ]]; }
fresh() { rm -rf "$dir"; }

pins=$(
  # shellcheck source=/dev/null
  source "$script"
  echo "${kube_version:-} ${etcd_version:-}"
  for s in "${apiserver_sum:-}" "${etcd_sum:-}" "${etcd_binary_sum:-}"; do
    [[ $s =~ ^[0-9a-f]{64}$ ]] && echo ok
  done
)
check "pins Kubernetes v1.37.4, etcd v3.7.0 and three sha256" test "$pins" == "v1.37.4 v3.7.0
ok
ok
ok"

fresh
run FAKE_HOST=Darwin/arm64
check "other host fails" test "$rc" -ne 0
check "other host is reported" has "linux amd64 only, not Darwin/arm64"
check "other host downloads nothing" fetches 0

run
check "match succeeds" test "$rc" -eq 0
check "match fetches the official URLs" test "$(<"$tmp/fetch.log")" == "https://dl.k8s.io/v1.37.4/bin/linux/amd64/kube-apiserver
https://dl.k8s.io/v1.37.4/bin/linux/amd64/kube-apiserver.sha256
https://github.com/etcd-io/etcd/releases/download/v3.7.0/etcd-v3.7.0-linux-amd64.tar.gz
https://github.com/etcd-io/etcd/releases/download/v3.7.0/SHA256SUMS"
check "match installs only the two binaries" files "etcd kube-apiserver "
check "match installs executables" test -x "$dir/etcd" -a -x "$dir/kube-apiserver"
check "match installs the downloaded etcd" test "$(<"$dir/etcd")" == etcd
check "match prints the directory" test "$out" == "$dir"

run
check "installed binaries are reused" test "$rc" -eq 0
check "reuse downloads nothing" fetches 0

echo changed >"$dir/kube-apiserver"
run
check "changed binary is fetched again" fetches 4
check "changed binary is replaced" test "$(<"$dir/kube-apiserver")" == apiserver

# NAME, then the override that breaks one sum.
for c in "kube-apiserver FAKE_API_PIN=$tgz_sum" \
  "kube-apiserver FAKE_API_RELEASE=$tgz_sum" \
  "etcd-v3.7.0-linux-amd64.tar.gz FAKE_TGZ_PIN=$api_sum" \
  "etcd-v3.7.0-linux-amd64.tar.gz FAKE_SUMS=$tgz_sum  etcd-v3.7.0-linux-arm64.tar.gz" \
  "etcd-v3.7.0-linux-amd64/etcd FAKE_ETCD_PIN=$api_sum"; do
  name=${c%% *} set=${c#* }
  fresh
  run "$set"
  check "${set%%=*} fails" test "$rc" -ne 0
  check "${set%%=*} is reported" has "sha256 mismatch for $name"
  check "${set%%=*} installs nothing" files ""
done

# A curl that answers HTTP 403, as GitHub's downloads sometimes do, unless
# it would retry that error.
mkdir -p "$tmp/stub"
cat >"$tmp/stub/curl" <<'EOF'
#!/usr/bin/env bash
if [[ " $* " != *" --retry-all-errors "* || " $* " != *" --retry "[1-9]* ]]; then
  echo "curl: (22) The requested URL returned error: 403" >&2
  exit 22
fi
while [[ $1 != -o ]]; do shift; done
echo release >"$2"
EOF
chmod +x "$tmp/stub/curl"
rc=0
# shellcheck source=/dev/null
err=$( (source "$script" && PATH=$tmp/stub:$PATH fetch "https://github.com/x" "$tmp/fetched") 2>&1) || rc=$?
check "a 403 on the first try is retried" test "$rc" -eq 0 -a "$(cat "$tmp/fetched" 2>/dev/null)" == release

if ((fails)); then
  echo "fetch-control-plane_test.sh: $fails failed, $passes passed" >&2
  exit 1
fi
echo "fetch-control-plane_test.sh: $passes passed"
