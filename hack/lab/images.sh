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

# Usage: hack/lab/images.sh OUT_DIR
#
# Builds the RTPengine and pjsua images with podman, from a work tree with
# no changes, and writes into OUT_DIR what labctl up reads from
# dra-voip-lab/images on the lab host: rtpengine.tar and rtpengine-26.3.tar
# for the workers, pjsua.tar and pjsua-dtls.tar for the UA VMs and
# images.json, written last. OUT_DIR must not exist yet; a run that fails
# leaves it.

set -o errexit -o nounset -o pipefail

(($# == 1)) || {
  echo "usage: hack/lab/images.sh OUT_DIR" >&2
  exit 2
}
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
[[ -z $(git -C "$root" status --porcelain) ]] || {
  echo "images.sh: $root has changes; images.json names a commit" >&2
  exit 1
}
commit=$(git -C "$root" rev-parse HEAD)
mkdir "$1"
out=$(realpath -e "$1")

# entry NAME TARGET saves image NAME and prints its entry of images.json.
entry() {
  local ref id sum
  ref=$(jq -er .image "$root/_output/images/$1.json")
  podman save --format docker-archive -o "$out/$1.tar" "$ref" >&2
  id=$(podman image inspect --format '{{.Id}}' "$ref")
  sum=$(sha256sum "$out/$1.tar" | cut -d' ' -f1)
  jq -n --arg name "$1" --arg target "$2" --arg ref "$ref" --arg id "sha256:$id" --arg sum "$sum" \
    '{name: $name, ref: $ref, kind: "archive", configDigest: $id, archive: ($name + ".tar"), archiveSHA256: $sum, target: $target}'
}

CONTAINER_RUNTIME=podman "$root/hack/build-images.sh" rtpengine rtpengine-26.3 pjsua pjsua-dtls
{
  entry rtpengine worker
  entry rtpengine-26.3 worker
  entry pjsua ua
  entry pjsua-dtls ua
} | jq -s --arg commit "$commit" '{schema: 2, commit: $commit, images: .}' >"$out/images.json.tmp"
mv "$out/images.json.tmp" "$out/images.json"
