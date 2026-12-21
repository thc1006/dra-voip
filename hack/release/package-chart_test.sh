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

# Usage: hack/release/package-chart_test.sh
#
# Runs hack/release/package-chart.sh on the repository's chart with a stub
# helm that keeps the values.yaml it was to package. Set VERBOSE=1 to print
# passing checks too.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 rc=0 err=''
values=$root/deployments/helm/dra-voip/values.yaml
version=$(sed -n 's/^version: //p' "$root/deployments/helm/dra-voip/Chart.yaml")

cat >"$tmp/helm" <<EOS
#!/usr/bin/env bash
echo "\$*" >"$tmp/log"
cp "\$2/values.yaml" "$tmp/values"
cp "\$2/Chart.yaml" "$tmp/chart"
EOS
chmod +x "$tmp/helm"

run() { # VERSION IMAGES
  rc=0
  rm -f "$tmp/log" "$tmp/values"
  (cd "$root" && HELM=$tmp/helm hack/release/package-chart.sh "$1" "$2" "$tmp/out") >/dev/null 2>"$tmp/err" || rc=$?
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

node=ghcr.io/o/r/dra-voip-node@sha256:$(printf '1%.0s' {1..64})
controller=ghcr.io/o/r/voip-controller@sha256:$(printf '2%.0s' {1..64})
relay=ghcr.io/o/r/voip-relay@sha256:$(printf '3%.0s' {1..64})
executor=ghcr.io/o/r/voip-kamailio-executor@sha256:$(printf '4%.0s' {1..64})
printf '%s\n' "$node" "$controller" "$relay" "$executor" >"$tmp/images.txt"

run "$version" "$tmp/images.txt"
check "images: exit 0" [ "$rc" -eq 0 ]
check "images: helm packages the copy" grep -qE "^package /.*/dra-voip --destination $tmp/out\$" "$tmp/log"
check "images: only the three values change" [ "$(diff "$values" "$tmp/values" | grep '^[<>]')" == "<   node: \"\"
<   controller: \"\"
<   executor: \"\"
>   node: \"$node\"
>   controller: \"$controller\"
>   executor: \"$executor\"" ]
check "images: none left empty" [ -z "$(sed -n '/^images:$/,/^$/p' "$tmp/values" | grep ': ""$')" ]
check "images: the chart itself unchanged" grep -qx '  node: ""' "$values"

check "images: version and appVersion as in the chart" [ "$(grep -E '^(version|appVersion):' "$tmp/chart")" == "$(grep -E '^(version|appVersion):' "$root/deployments/helm/dra-voip/Chart.yaml")" ]

app=$(sed -n 's/^appVersion: "\(.*\)"$/\1/p' "$root/deployments/helm/dra-voip/Chart.yaml")
run "$version-rc.2" "$tmp/images.txt"
check "release candidate: exit 0" [ "$rc" -eq 0 ]
check "release candidate: version and appVersion get -rc.2" [ "$(grep -E '^(version|appVersion):' "$tmp/chart")" == "version: $version-rc.2
appVersion: \"$app-rc.2\"" ]
check "release candidate: the chart itself unchanged" grep -qx "version: $version" "$root/deployments/helm/dra-voip/Chart.yaml"

for v in "" "-rc.1" "$version-rc.x" "$version-rcx1" "$version-rc." "$version-rc.01" "$version-beta.1" "$version.1" "9.9.9-rc.0"; do
  run "$v" "$tmp/images.txt"
  check "version $v: exit 1" [ "$rc" -eq 1 ]
  check "version $v: no package" [ ! -e "$tmp/log" ]
done

run 9.9.9 "$tmp/images.txt"
check "other version: exit 1" [ "$rc" -eq 1 ]
check "other version: says so" has "has version $version, not 9.9.9"
check "other version: no package" [ ! -e "$tmp/log" ]

grep -v voip-controller "$tmp/images.txt" >"$tmp/no-controller.txt"
run "$version" "$tmp/no-controller.txt"
check "no controller: exit 1" [ "$rc" -eq 1 ]
check "no controller: says so" has "has no voip-controller image by digest"

grep -v voip-kamailio-executor "$tmp/images.txt" >"$tmp/no-executor.txt"
run "$version" "$tmp/no-executor.txt"
check "no executor: exit 1" [ "$rc" -eq 1 ]
check "no executor: says so" has "has no voip-kamailio-executor image by digest"

if ((fails)); then
  echo "package-chart_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "package-chart_test: $passes checks passed"
