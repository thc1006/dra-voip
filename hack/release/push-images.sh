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

# Usage: hack/release/push-images.sh DIR REPOSITORY TAG
#
# Pushes the Go images hack/build-images.sh built from HEAD with podman to
# REPOSITORY/<name>:TAG, after checking that each is labeled with TAG as its
# version, and that the binary and sbom.txt in it are the files
# build-binary.sh wrote to DIR, so the release's binaries are its images'
# binaries. It checks every image before it pushes any, and writes each
# pushed image by digest, REPOSITORY/<name>@sha256:..., to DIR/images.txt.

set -o errexit -o nounset -o pipefail

if (($# != 3)); then
  echo "usage: $0 DIR REPOSITORY TAG" >&2
  exit 2
fi
dir=$1 repo=$2 tag=$3
names=(dra-voip-node voip-controller voip-relay voip-kamailio-executor)
commit=$(git rev-parse HEAD)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

declare -A ids
for name in "${names[@]}"; do
  record=_output/images/$name.json
  if [[ $(jq -r .upstream.commit "$record") != "$commit" ]]; then
    echo "push-images.sh: $record is not of HEAD $commit" >&2
    exit 1
  fi
  version=$(jq -r .upstream.version "$record")
  if [[ $version != "$tag" ]]; then
    echo "push-images.sh: the image in $record is labeled version $version, not $tag" >&2
    exit 1
  fi
  ids[$name]=$(jq -r .imageID "$record")
  ctr=$(podman create "${ids[$name]}")
  podman cp "$ctr:/usr/local/bin/$name" "$tmp/$name"
  podman cp "$ctr:/usr/share/dra-voip/build-inputs/sbom.txt" "$tmp/$name.sbom.txt"
  podman rm "$ctr" >/dev/null
  for f in "$name" "$name.sbom.txt"; do
    if ! cmp -s "$tmp/$f" "$dir/$f"; then
      echo "push-images.sh: $f in image ${ids[$name]} differs from $dir/$f" >&2
      exit 1
    fi
  done
done
: >"$dir/images.txt"
for name in "${names[@]}"; do
  podman push --digestfile "$tmp/$name.digest" "${ids[$name]}" "docker://$repo/$name:$tag"
  echo "$repo/$name@$(<"$tmp/$name.digest")" >>"$dir/images.txt"
done
cat "$dir/images.txt"
