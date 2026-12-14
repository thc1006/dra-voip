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

# Usage: hack/release/spdx_test.sh
#
# Runs hack/release/spdx.sh on a made-up binary and go version -m. Set
# VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

script=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/spdx.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 rc=0 err=''

run() { # ARGS...
  rc=0
  "$script" "$@" >/dev/null 2>"$tmp/err" || rc=$?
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
is() { [[ $(jq -c "$1" "$tmp/a/node.spdx.json") == "$2" ]]; } # FILTER JSON

mkdir "$tmp/a"
echo binary >"$tmp/a/node"
printf '%s\n' 'node: go1.26.12' $'\tpath\texample.com/x/cmd/node' $'\tmod\texample.com/x\t(devel)\t' \
  $'\tdep\texample.com/y\tv1.2.3\th1:abc=' $'\tbuild\tCGO_ENABLED=0' >"$tmp/a/node.sbom.txt"

run "$tmp/a" node v0.1.0 2026-12-14T00:00:00Z
check "exit 0" [ "$rc" -eq 0 ]
check "version" is .spdxVersion '"SPDX-2.3"'
check "namespace" is .documentNamespace '"https://github.com/thc1006/dra-voip/releases/download/v0.1.0/node.spdx.json"'
check "created" is .creationInfo.created '"2026-12-14T00:00:00Z"'
check "binary" is '.packages[0] | [.name, .versionInfo, .checksums[0].checksumValue]' \
  "[\"node\",\"v0.1.0\",\"$(sha256sum <"$tmp/a/node" | cut -d' ' -f1)\"]"
check "packages" is '[.packages[1:][].externalRefs[0].referenceLocator]' \
  '["pkg:golang/stdlib@1.26.12","pkg:golang/example.com/x@v0.1.0","pkg:golang/example.com/y@v1.2.3"]'
check "relationships" is '[.relationships[] | [.spdxElementId, .relationshipType, .relatedSpdxElement] | join(" ")]' \
  '["SPDXRef-DOCUMENT DESCRIBES SPDXRef-Binary","SPDXRef-Binary DEPENDS_ON SPDXRef-Package-0","SPDXRef-Binary DEPENDS_ON SPDXRef-Package-1","SPDXRef-Binary DEPENDS_ON SPDXRef-Package-2"]'
cp "$tmp/a/node.spdx.json" "$tmp/first"
run "$tmp/a" node v0.1.0 2026-12-14T00:00:00Z
check "same inputs, same file" cmp -s "$tmp/first" "$tmp/a/node.spdx.json"

printf '\t=>\texample.com/z\tv0.0.1\th1:def=\n' >>"$tmp/a/node.sbom.txt"
run "$tmp/a" node v0.1.0 2026-12-14T00:00:00Z
check "replaced module: exit 1" [ "$rc" -eq 1 ]
check "replaced module: says so" grep -qF "has a replaced module" <<<"$err"
run "$tmp/a" node v0.1.0
check "three arguments: exit 2" [ "$rc" -eq 2 ]

if ((fails)); then
  echo "spdx_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "spdx_test: $passes checks passed"
