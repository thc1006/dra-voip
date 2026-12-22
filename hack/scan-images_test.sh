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

# Usage: hack/scan-images_test.sh
#
# Runs hack/scan-images.sh with a fake trivy, container runtime and download,
# so it needs no network and no images. Set VERBOSE=1 to print passing checks
# too.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script=$hack/scan-images.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 rc=0 err='' out=''
root=$tmp/root

# The fake trivy logs its arguments, and finds a vulnerability in an image
# whose ID is in FAKE_VULN; the fake runtime saves an image as its ID.
mkdir -p "$tmp/fake/pkg" "$tmp/bin"
cat >"$tmp/fake/pkg/trivy" <<'TRIVY'
#!/usr/bin/env bash
echo "$*" >>"$FAKE_LOG"
case $1 in
  version) echo '{"Version":"0.77.0","VulnerabilityDB":{"UpdatedAt":"2026-12-21T19:15:13Z"}}' ;;
  image) for a; do [[ $prev == --input ]] && [[ " $FAKE_VULN " == *" $(<"$a") "* ]] && exit 1; prev=$a; done ;;
esac
exit 0
TRIVY
chmod +x "$tmp/fake/pkg/trivy"
tar -czf "$tmp/fake/trivy.tar.gz" -C "$tmp/fake/pkg" trivy
cat >"$tmp/bin/fakeruntime" <<'RUNTIME'
#!/usr/bin/env bash
[[ $1 == save && $2 == -o ]] && echo "$4" >"$3"
RUNTIME
chmod +x "$tmp/bin/fakeruntime"
sum() { sha256sum "$1" | cut -d' ' -f1; }
tgz=$(sum "$tmp/fake/trivy.tar.gz") bin=$(sum "$tmp/fake/pkg/trivy")

cat >"$tmp/driver.sh" <<'DRIVER'
source "$SCRIPT"
root=$FAKE_ROOT runtime=fakeruntime tgz_sum=$FAKE_TGZ bin_sum=$FAKE_BIN bin=$FAKE_ROOT/_output/bin/trivy-$version
host() { echo "$FAKE_HOST"; }
curl() {
  echo "${*: -1}" >>"$FAKE_FETCH"
  [[ -z ${FAKE_CURL_FAIL:-} ]] && cp "$FAKE_TARBALL" "${*: -2:1}"
}
main "$@"
DRIVER

record() { # NAME ID
  mkdir -p "$root/_output/images"
  echo "{\"imageID\": \"$2\"}" >"$root/_output/images/$1.json"
}
# run [VAR=VALUE...] -- NAME...: runs the script with every sum matching
# unless overridden, as in "run FAKE_BIN=0 -- voip-relay".
run() {
  local vars=()
  while [[ $1 != -- ]]; do vars+=("$1"); shift; done
  shift
  rm -f "$tmp/trivy.log" "$tmp/fetch.log"
  rc=0
  env PATH="$tmp/bin:$PATH" SCRIPT="$script" FAKE_ROOT="$root" FAKE_HOST=Linux/x86_64 \
    FAKE_LOG="$tmp/trivy.log" FAKE_FETCH="$tmp/fetch.log" FAKE_TARBALL="$tmp/fake/trivy.tar.gz" \
    FAKE_TGZ="$tgz" FAKE_BIN="$bin" FAKE_VULN= "${vars[@]}" \
    bash "$tmp/driver.sh" "$@" >"$tmp/out" 2>"$tmp/err" || rc=$?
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
has() { grep -qF -- "$1" <<<"$2"; }
lines() { [[ ! -f $1 && $2 == 0 ]] || [[ -f $1 && $(wc -l <"$1") -eq $2 ]]; }

pins=$(
  # shellcheck source=/dev/null
  source "$script"
  [[ ${version:-} =~ ^[0-9]+\.[0-9]+\.[0-9]+$ && ${tgz_sum:-} =~ ^[0-9a-f]{64}$ && ${bin_sum:-} =~ ^[0-9a-f]{64}$ ]] && echo ok
)
check "pins a Trivy version with two sha256" test "$pins" == ok

record voip-relay sha256:relay
record voip-controller sha256:controller

run --
check "no NAME is a usage error" test "$rc" -eq 2

run FAKE_HOST=Darwin/arm64 -- voip-relay
check "other host fails" test "$rc" -ne 0
check "other host downloads nothing" lines "$tmp/fetch.log" 0

run FAKE_TGZ=0 -- voip-relay
check "tarball mismatch fails" test "$rc" -ne 0
check "tarball mismatch is reported" has "sha256 mismatch for trivy_0.77.0_Linux-64bit.tar.gz" "$err"
check "tarball mismatch installs nothing" test ! -e "$root/_output/bin/trivy-0.77.0"

run FAKE_CURL_FAIL=1 -- voip-relay
check "failed download fails" test "$rc" -ne 0
check "failed download is not reported as a mismatch" test "${err/sha256 mismatch/}" == "$err"
check "failed download installs nothing" test ! -e "$root/_output/bin/trivy-0.77.0"

run FAKE_BIN=0 -- voip-relay
check "binary mismatch fails" test "$rc" -ne 0
check "binary mismatch is reported" has "sha256 mismatch for trivy:" "$err"
check "binary mismatch installs nothing" test ! -e "$root/_output/bin/trivy-0.77.0"

run -- voip-relay voip-controller
check "clean images pass" test "$rc" -eq 0
check "download is the release tarball" test "$(<"$tmp/fetch.log")" == \
  "https://github.com/aquasecurity/trivy/releases/download/v0.77.0/trivy_0.77.0_Linux-64bit.tar.gz"
check "trivy is installed" test -x "$root/_output/bin/trivy-0.77.0"
check "version and database time are printed" has "Trivy 0.77.0, vulnerability database of 2026-12-21T19:15:13Z" "$out"
scans=$(grep -c -- '--input' "$tmp/trivy.log" || true)
check "each image is scanned" test "$scans" -eq 2
for flag in "--severity HIGH,CRITICAL" --ignore-unfixed "--ignorefile $root/.trivyignore.yaml" "--exit-code 1" --skip-db-update; do
  check "scan sets $flag" has "$flag" "$(grep -- --input "$tmp/trivy.log")"
done

run FAKE_VULN=sha256:relay -- voip-relay voip-controller
check "a finding fails" test "$rc" -eq 1
check "a finding does not stop the other scans" test "$(grep -c -- '--input' "$tmp/trivy.log")" -eq 2
check "the image with the finding is named" has "in: voip-relay" "$err"
check "an installed trivy is reused" lines "$tmp/fetch.log" 0

echo tampered >"$root/_output/bin/trivy-0.77.0"
run -- voip-relay
check "a changed trivy is downloaded again" lines "$tmp/fetch.log" 1
check "a changed trivy is replaced" test "$(sum "$root/_output/bin/trivy-0.77.0")" == "$bin"

run -- sipp
check "a missing record fails" test "$rc" -ne 0

if ((fails)); then
  echo "scan-images_test.sh: $fails failed, $passes passed" >&2
  exit 1
fi
echo "scan-images_test.sh: $passes passed"
