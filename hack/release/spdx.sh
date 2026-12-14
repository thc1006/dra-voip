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

# Usage: hack/release/spdx.sh DIR NAME VERSION CREATED
#
# Writes DIR/NAME.spdx.json, an SPDX 2.3 document of the binary DIR/NAME
# made from DIR/NAME.sbom.txt, its go version -m, as build-binary.sh writes
# them: a package for the binary with its sha256, one for the Go standard
# library and one for each module it was built with, each with its purl.
# VERSION is the release, the main module's version, and CREATED the
# document's time, so that the same inputs give the same file.

set -o errexit -o nounset -o pipefail

if (($# != 4)); then
  echo "usage: $0 DIR NAME VERSION CREATED" >&2
  exit 2
fi
dir=$1 name=$2
if grep -q $'^\t=>\t' "$dir/$name.sbom.txt"; then
  echo "spdx.sh: $dir/$name.sbom.txt has a replaced module, which this script does not describe" >&2
  exit 1
fi
sum=$(sha256sum <"$dir/$name")
jq -R -s --arg name "$name" --arg version "$3" --arg created "$4" --arg sha256 "${sum%% *}" '
  [split("\n")[] | split("\t")] as $lines |
  ($lines[0][0] | sub("^[^:]*: go"; "")) as $go |
  [$lines[] | select(.[1] == "mod" or .[1] == "dep") |
    {path: .[2], version: (if .[3] == "(devel)" then $version else .[3] end)}] as $mods |
  [{path: "stdlib", version: $go}] + $mods | to_entries | map({
    SPDXID: "SPDXRef-Package-\(.key)",
    name: .value.path,
    versionInfo: .value.version,
    downloadLocation: "NOASSERTION",
    filesAnalyzed: false,
    externalRefs: [{
      referenceCategory: "PACKAGE-MANAGER",
      referenceType: "purl",
      referenceLocator: "pkg:golang/\(.value.path)@\(.value.version)"
    }]
  }) as $packages |
  {
    spdxVersion: "SPDX-2.3",
    dataLicense: "CC0-1.0",
    SPDXID: "SPDXRef-DOCUMENT",
    name: "\($name) \($version)",
    documentNamespace: "https://github.com/thc1006/dra-voip/releases/download/\($version)/\($name).spdx.json",
    creationInfo: {created: $created, creators: ["Tool: hack/release/spdx.sh"]},
    packages: ([{
      SPDXID: "SPDXRef-Binary",
      name: $name,
      versionInfo: $version,
      downloadLocation: "NOASSERTION",
      filesAnalyzed: false,
      checksums: [{algorithm: "SHA256", checksumValue: $sha256}]
    }] + $packages),
    relationships: ([{spdxElementId: "SPDXRef-DOCUMENT", relationshipType: "DESCRIBES", relatedSpdxElement: "SPDXRef-Binary"}] +
      [$packages[] | {spdxElementId: "SPDXRef-Binary", relationshipType: "DEPENDS_ON", relatedSpdxElement: .SPDXID}])
  }' "$dir/$name.sbom.txt" >"$dir/$name.spdx.json"
