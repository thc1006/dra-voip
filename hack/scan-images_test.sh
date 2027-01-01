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
# shellcheck source=hack/lib/selftest.sh
source "$hack/lib/selftest.sh"
rc=0 err='' out=''
root=$tmp/root

# The fake trivy logs its arguments, an empty one as '', fails the database
# download when FAKE_DB_FAIL is set, finds a vulnerability in an image whose
# ID is in FAKE_VULN, fails to scan one in FAKE_BROKEN, writes no report
# for one in FAKE_NONE, an empty one for one in FAKE_EMPTY and {} for one
# in FAKE_OBJECT, and with --format spdx-json writes an SPDX document named
# after --input; the fake runtime saves an image as its ID.
mkdir -p "$tmp/fake/pkg" "$tmp/bin"
cat >"$tmp/fake/pkg/trivy" <<'TRIVY'
#!/usr/bin/env bash
for a; do printf '%s ' "${a:-''}"; done >>"$FAKE_LOG"
echo >>"$FAKE_LOG"
[[ -n $FAKE_DB_FAIL && " $* " == *" --download-db-only "* ]] && exit 1
[[ $1 == version ]] && echo '{"Version":"0.77.0","VulnerabilityDB":{"UpdatedAt":"2026-12-21T19:15:13Z"}}'
id= output= code=0 vulns='[]' input= format=
while (($#)); do
  case $1 in
    --input) id=$(<"$2") input=$2 ;;
    --format) format=$2 ;;
    --output) output=$2 ;;
    --exit-code) code=$2 ;;
  esac
  shift
done
[[ -n $id && " $FAKE_BROKEN " == *" $id "* ]] && exit 2
[[ -n $id && " $FAKE_NONE " == *" $id "* ]] && exit 0
[[ -n $id && " $FAKE_EMPTY " == *" $id "* ]] && { : >"$output"; exit 0; }
[[ -n $id && " $FAKE_OBJECT " == *" $id "* ]] && { echo '{}' >"$output"; exit 0; }
[[ -n $id && " $FAKE_VULN " == *" $id "* ]] && vulns='[{"VulnerabilityID":"CVE-2026-0001","Severity":"LOW"}]'
[[ $format == spdx-json ]] && { echo "{\"spdxVersion\":\"SPDX-2.3\",\"name\":\"$input\",\"packages\":[{}]}" >"$output"; exit 0; }
[[ -n $output ]] && echo "{\"SchemaVersion\":2,\"Results\":[{\"Vulnerabilities\":$vulns}]}" >"$output"
[[ $vulns != '[]' ]] && exit "$code"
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
    FAKE_TGZ="$tgz" FAKE_BIN="$bin" FAKE_VULN= FAKE_BROKEN= FAKE_NONE= FAKE_EMPTY= FAKE_OBJECT= FAKE_DB_FAIL= TMPDIR="$tmp/scratch" "${vars[@]}" \
    bash "$tmp/driver.sh" "$@" >"$tmp/out" 2>"$tmp/err" || rc=$?
  out=$(<"$tmp/out") err=$(<"$tmp/err")
}
# detail: what check prints under a fail.
detail() { echo "rc=$rc"; printf '%s\n' "$err"; }
has() { grep -qF -- "$1" <<<"$2"; }
lines() { [[ ! -f $1 && $2 == 0 ]] || [[ -f $1 && $(wc -l <"$1") -eq $2 ]]; }

pins=$(
  # shellcheck source=/dev/null
  source "$script"
  [[ ${version:-} =~ ^[0-9]+\.[0-9]+\.[0-9]+$ && ${tgz_sum:-} =~ ^[0-9a-f]{64}$ && ${bin_sum:-} =~ ^[0-9a-f]{64}$ ]] && echo ok
)
check "pins a Trivy version with two sha256" test "$pins" == ok

mkdir "$tmp/scratch"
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
check "every command sets --config ''" test "$(grep -vc -- "--config ''" "$tmp/trivy.log")" -eq 0
both=(--skip-db-update "--scanners vuln" --cache-dir --disable-telemetry "--config ''")
for flag in "--severity HIGH,CRITICAL" --ignore-unfixed "--ignorefile $root/.trivyignore.yaml" "--exit-code 1" "${both[@]}"; do
  check "scan sets $flag" has "$flag" "$(grep -- --input "$tmp/trivy.log")"
done

run FAKE_VULN=sha256:relay -- voip-relay voip-controller
check "a finding fails" test "$rc" -eq 1
check "a finding does not stop the other scans" test "$(grep -c -- '--input' "$tmp/trivy.log")" -eq 2
check "the image with the finding is named" has "in: voip-relay" "$err"
check "an installed trivy is reused" lines "$tmp/fetch.log" 0

report=$tmp/report.json
run FAKE_VULN=sha256:relay -- --report "$report" voip-relay voip-controller
check "report: a finding passes" test "$rc" -eq 0
check "report: one entry per image, in order" test "$(jq -r '[.images[] | "\(.name)=\(.imageID)"] | join(" ")' "$report")" == \
  "voip-relay=sha256:relay voip-controller=sha256:controller"
check "report: keeps the finding" test "$(jq '.images[0].report.Results[0].Vulnerabilities | length' "$report")" -eq 1
check "report: names Trivy and its database" test "$(jq -r '"\(.trivy) \(.database)"' "$report")" == "0.77.0 2026-12-21T19:15:13Z"
check "report: counts the findings" has "vulnerabilities: 1" "$out"
for flag in "--format json" "--ignorefile ''" "${both[@]}"; do
  check "report: scan sets $flag" test "$(grep -- --input "$tmp/trivy.log" | grep -cF -- "$flag")" -eq 2
done
for flag in --severity --ignore-unfixed .trivyignore.yaml --exit-code; do
  check "report: no $flag" test "$(grep -- --input "$tmp/trivy.log" | grep -cF -- "$flag")" -eq 0
done
for bad in FAKE_NONE FAKE_EMPTY FAKE_OBJECT; do
  rm -f "$report"
  run $bad=sha256:relay -- --report "$report" voip-relay voip-controller
  check "report: a scan that exits 0 fails with $bad" test "$rc" -eq 1
  check "report: the image is named with $bad" has "failed for: voip-relay" "$err"
  check "report: the next image is scanned with $bad" test "$(grep -c -- --input "$tmp/trivy.log")" -eq 2
  check "report: no file with $bad" test ! -e "$report"
done

rm -f "$report"
run FAKE_BROKEN=sha256:controller -- --report "$report" voip-relay voip-controller
check "report: a failed scan fails" test "$rc" -eq 1
check "report: the failed image is named" has "failed for: voip-controller" "$err"
check "report: no file after a failed scan" test ! -e "$report"

run -- --report
check "--report without FILE is a usage error" test "$rc" -eq 2
check "--report without FILE prints the usage" has "usage:" "$err"
check "--report without FILE runs no trivy" lines "$tmp/trivy.log" 0
run -- --report "$report"
check "--report without NAME is a usage error" test "$rc" -eq 2

mkdir "$tmp/sboms"
run FAKE_DB_FAIL=1 -- --sbom "$tmp/sboms" voip-relay voip-controller
check "sbom: passes without the database" test "$rc" -eq 0
for name in voip-relay voip-controller; do
  check "sbom: $name's document is named after it" test "$(jq -r .name "$tmp/sboms/$name.image.spdx.json")" == "$name"
done
for flag in "--config ''" "--ignorefile ''" --disable-telemetry; do
  check "sbom: sets $flag" test "$(grep -cF -- "$flag" "$tmp/trivy.log")" -eq 2
done
for bad in FAKE_BROKEN FAKE_NONE FAKE_EMPTY FAKE_OBJECT; do
  rm -f "$tmp/sboms/voip-relay.image.spdx.json"
  run $bad=sha256:relay -- --sbom "$tmp/sboms" voip-relay
  check "sbom: fails with $bad" test "$rc" -ne 0
  check "sbom: no file with $bad" test ! -e "$tmp/sboms/voip-relay.image.spdx.json"
done
run -- --sbom "$tmp/sboms"
check "--sbom without NAME is a usage error" test "$rc" -eq 2

echo tampered >"$root/_output/bin/trivy-0.77.0"
run -- voip-relay
check "a changed trivy is downloaded again" lines "$tmp/fetch.log" 1
check "a changed trivy is replaced" test "$(sum "$root/_output/bin/trivy-0.77.0")" == "$bin"

run FAKE_DB_FAIL=1 -- voip-relay
check "a failed database download fails" test "$rc" -ne 0
check "a failed database download scans nothing" test "$(grep -c -- --input "$tmp/trivy.log")" -eq 0

run -- sipp
check "a missing record fails" test "$rc" -ne 0

check "no run leaves a temporary directory" test -z "$(ls -A "$tmp/scratch")"

if ((fails)); then
  echo "scan-images_test.sh: $fails failed, $passes passed" >&2
  exit 1
fi
echo "scan-images_test.sh: $passes passed"
