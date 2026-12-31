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

# Usage: hack/kind/kept-images.sh keep|take DIR
#
# The kind node image and the RTPengine image change only with the files
# that build them, so a host that runs the G1 cases often can keep both.
# keep builds them from HEAD with hack/kind/build-node-image.sh and
# hack/build-images.sh and saves them in DIR: kind-node/node-image.json and
# the image's archive, rtpengine/rtpengine.json and rtpengine.tar, and
# inputs, a line "NAME SHA256 RUNTIME" for each: the hash of git ls-tree of
# the files that build NAME, and the runtime that built and saved it. keep
# refuses a tree with a change or an untracked file among those files. It
# also puts the pinned Helm in DIR/helm, for DRAVOIP_HELM of
# hack/fetch-helm.sh, which checks the binaries itself.
# take loads from DIR each image whose line in inputs is the one HEAD and
# the runtime give, and prints its name, kind-node or rtpengine: a runtime
# loads an image under the ID it had only from its own archive. A node
# archive with an archiveSHA256 in its record must have it, and after the
# load the runtime's image ID must be the record's imageID, or the image is
# removed again. For kind-node, set KIND_NODE_IMAGE_RECORD to
# DIR/kind-node/node-image.json; rtpengine's record is copied to
# _output/images. An image take does not print is built as without DIR:
# take fails only on a wrong usage. CONTAINER_RUNTIME selects podman
# (default) or docker.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
runtime=${CONTAINER_RUNTIME:-podman}

# files NAME sets paths to the files that build NAME.
files() {
  paths=(hack/kind/build-node-image.sh)
  if [[ $1 == rtpengine ]]; then paths=(images/rtpengine hack/build-images.sh hack/build-inputs_test.sh); fi
}

# inputs NAME prints the hash of the files of HEAD that build NAME.
inputs() {
  local tree
  files "$1"
  tree=$(git -C "$root" ls-tree -r HEAD -- "${paths[@]}") && [[ -n $tree ]] || return 1
  sha256sum <<<"$tree" | cut -d' ' -f1
}

# save IMAGE FILE saves IMAGE as a docker archive.
save() {
  if [[ $runtime == podman ]]; then
    podman save --format docker-archive --output "$2" "$1"
  else
    docker save --output "$2" "$1"
  fi
}

keep() {
  local name dirty lines=()
  for name in kind-node rtpengine; do
    files "$name"
    dirty=$(git -C "$root" status --porcelain -- "${paths[@]}")
    if [[ -n $dirty ]]; then
      printf 'kept-images.sh: %s would not be built from HEAD:\n%s\n' "$name" "$dirty" >&2
      exit 1
    fi
    lines+=("$name $(inputs "$name") $runtime")
  done
  "$root/hack/fetch-helm.sh" "$1/helm" >/dev/null
  # The builds below replace the images an older inputs line vouches for.
  rm -f "$1/inputs"
  mkdir -p "$1/kind-node" "$1/rtpengine"
  "$root/hack/kind/build-node-image.sh" "$1/kind-node"
  # With docker the build keeps no archive.
  if [[ $(jq -r '.archive // empty' "$1/kind-node/node-image.json") == '' ]]; then
    save "$(jq -er .image "$1/kind-node/node-image.json")" "$1/kind-node/kind-node.tar"
  fi
  "$root/hack/build-images.sh" rtpengine
  cp "$root/_output/images/rtpengine.json" "$1/rtpengine/"
  save "$(jq -er .image "$1/rtpengine/rtpengine.json")" "$1/rtpengine/rtpengine.tar"
  printf '%s\n' "${lines[@]}" >"$1/inputs"
}

# loaded RECORD ARCHIVE loads ARCHIVE and checks that the image RECORD
# names then has the ID it records; if not, it removes the image.
loaded() {
  local image id
  image=$(jq -er .image "$1") && "$runtime" load --input "$2" >&2 || return 1
  id=$("$runtime" image inspect --format '{{.Id}}' "$image") || id=unknown
  if [[ ${id#sha256:} != "$(jq -r '.imageID | ltrimstr("sha256:")' "$1")" ]]; then
    echo "kept-images.sh: $2 loads $image as ${id#sha256:}, not the imageID of $1; removing it" >&2
    "$runtime" rmi "$image" >&2 || true
    return 1
  fi
}

take() {
  local name rec tar sum want hash
  for name in kind-node rtpengine; do
    if ! hash=$(inputs "$name") || ! grep -qxF "$name $hash $runtime" "$1/inputs" 2>/dev/null; then
      echo "kept-images.sh: $1 has no $name that $runtime built from the files of HEAD" >&2
      continue
    fi
    if [[ $name == kind-node ]]; then
      rec=$1/kind-node/node-image.json
      # A record a refresh left missing or cut short skips the node image.
      tar=$1/kind-node/$(jq -r '.archive // "kind-node.tar"' "$rec") || continue
      sum=$(sha256sum <"$tar") || continue
      want=$(jq -r '.archiveSHA256 // empty' "$rec")
      if [[ -n $want && $want != "${sum%% *}" ]]; then
        echo "kept-images.sh: the archive of $rec has SHA-256 ${sum%% *}, not its archiveSHA256" >&2
        continue
      fi
      loaded "$rec" "$tar" || continue
    else
      loaded "$1/rtpengine/rtpengine.json" "$1/rtpengine/rtpengine.tar" || continue
      mkdir -p "$root/_output/images"
      cp "$1/rtpengine/rtpengine.json" "$root/_output/images/"
    fi
    echo "$name"
  done
}

if (($# != 2)) || [[ $1 != keep && $1 != take ]]; then
  echo "usage: $0 keep|take DIR" >&2
  exit 2
fi
if [[ $runtime != podman && $runtime != docker ]]; then
  echo "kept-images.sh: CONTAINER_RUNTIME must be podman or docker, not $runtime" >&2
  exit 2
fi
"$1" "$2"
