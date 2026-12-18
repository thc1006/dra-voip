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

# Usage: test/e2e/g2/gatefault-image.sh RELEASE_IMAGE OUT
#
# Builds voip-relay with the dravoip_faults tag into an image FROM
# RELEASE_IMAGE, the release voip-relay image, with the binary's own
# sbom.txt and labels, and prints the image's name. OUT keeps the binary
# and sbom.txt. The judge reads the binary's commit from its build info,
# so run it in a clean clone: Go records uncommitted and untracked files
# as vcs.modified, and stamps no commit in a git worktree or an export.
# A kind or lab install names the image only by digest, in relay.image.

set -o errexit -o nounset -o pipefail

[[ $# -eq 2 ]] || { echo "usage: $0 RELEASE_IMAGE OUT" >&2; exit 2; }
release=$1 out=$2
root=$(cd "$(dirname "$0")/../../.." && pwd)
runtime=${CONTAINER_RUNTIME:-podman}
mkdir -p "$out"
(cd "$root" && CGO_ENABLED=0 go build -tags dravoip_faults -trimpath -o "$out/voip-relay" ./cmd/voip-relay)
# As the release Containerfile writes it, so that the judge compares alike.
(cd "$out" && go version -m voip-relay >sbom.txt)
commit=$(git -C "$root" rev-parse HEAD)
for want in vcs.revision="$commit" vcs.modified=false; do
  grep -qxF "$(printf '\tbuild\t%s' "$want")" "$out/sbom.txt" || { echo "$0: the build has no $want" >&2; exit 1; }
done
sum=$(sha256sum <"$out/sbom.txt")
image=localhost/dra-voip/voip-relay-faults:${commit:0:12}
"$runtime" build -q -t "$image" -f - "$out" >/dev/null <<EOF
FROM $release
COPY voip-relay /usr/local/bin/voip-relay
COPY sbom.txt /usr/share/dra-voip/build-inputs/sbom.txt
LABEL dra-voip.sbom.sha256="${sum%% *}" dra-voip.faults="dravoip_faults"
EOF
echo "$image"
