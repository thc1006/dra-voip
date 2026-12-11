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

# Usage: hack/build-inputs_test.sh [NAME IMAGE [CONTAINER]]
#
# Checks that the build inputs an image records in
# /usr/share/dra-voip/build-inputs match its labels: sbom.txt hashes to
# dra-voip.sbom.sha256 and, in pjsua, flush-patch.txt to
# dra-voip.upstream.patch.sha256 and jb-patch.txt to
# dra-voip.upstream.jb-patch.sha256. Each file is read with cat in a container
# and hashed here, not by the image's own sha256sum. Without arguments it
# checks the tagged pjsua, rtpengine and nft-helper images. Each read runs
# in a container named CONTAINER, by default dravoip-verify-inputs-NAME-PID,
# so that concurrent runs do not collide. hack/build-images.sh runs it on each
# of those it builds, with the name of the attempt's smoke container.
# CONTAINER_RUNTIME selects podman (default) or docker; CI runs only podman.

set -o errexit -o nounset -o pipefail

runtime=${CONTAINER_RUNTIME:-podman}
dir=/usr/share/dra-voip/build-inputs

# same NAME IMAGE FILE LABEL: FILE in IMAGE hashes to label dra-voip.LABEL.
same() {
  local want got
  want=$("$runtime" image inspect --format "{{index .Config.Labels \"dra-voip.$4\"}}" "$2")
  if ! got=$("$runtime" run --rm --name "$ctr" --memory=16g \
    --memory-swap=16g --network none "$2" cat "$dir/$3" | sha256sum); then
    echo "FAIL: $1: cannot read $dir/$3" >&2
    return 1
  fi
  got=${got%% *}
  if [[ $got != "$want" ]]; then
    echo "FAIL: $1: $3 has sha256 $got, label dra-voip.$4 is $want" >&2
    return 1
  fi
  echo "PASS: $1: $3 matches dra-voip.$4"
}

# check NAME IMAGE [CONTAINER]
check() {
  ctr=${3:-dravoip-verify-inputs-$1-$$}
  same "$1" "$2" sbom.txt sbom.sha256
  if [[ $1 == pjsua ]]; then
    same "$1" "$2" flush-patch.txt upstream.patch.sha256
    same "$1" "$2" jb-patch.txt upstream.jb-patch.sha256
  fi
}

case $# in
  0)
    check pjsua localhost/dra-voip/pjsua:2.18-9-g1ddb4e0f
    check rtpengine localhost/dra-voip/rtpengine:mr26.0.1.30
    check nft-helper localhost/dra-voip/nft-helper:0.1
    ;;
  2 | 3) check "$@" ;;
  *)
    echo "usage: $0 [NAME IMAGE [CONTAINER]]" >&2
    exit 2
    ;;
esac
