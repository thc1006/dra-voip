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
fails=0 passes=0 rc=0 err='' out=''
dir=$tmp/helm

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

# run [VAR=VALUE...]: runs the script on DIR with every sum matching unless
# overridden, as in "run FAKE_TGZ4=0".
run() {
  rm -f "$tmp/fetch.log"
  rc=0
  env SCRIPT="$script" FAKE="$tmp/fake" FAKE_LOG="$tmp/fetch.log" FAKE_HOST=Linux/x86_64 \
    FAKE_REL4="$tgz4" FAKE_REL3="$tgz3" FAKE_TGZ4="$tgz4" FAKE_TGZ3="$tgz3" FAKE_BIN4="$bin4" FAKE_BIN3="$bin3" \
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

echo changed >"$dir/v3.22.2/helm"
run
check "changed binary is fetched again, alone" fetches 2
check "changed binary is replaced" test "$(<"$dir/v3.22.2/helm")" == "helm v3.22.2"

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
  echo "fetch-helm_test.sh: $fails failed, $passes passed" >&2
  exit 1
fi
echo "fetch-helm_test.sh: $passes passed"
