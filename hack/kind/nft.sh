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

# Usage: hack/kind/nft.sh NODE MANIFESTS
#
# Installs table inet dravoip into the kind node container NODE in one nft
# batch, with a counter media-<device name> for each block of the
# EndpointOwnerships in MANIFESTS that NODE owns, and prints the table.
# nft -c checks the batch in NODE first, never on the host. Rerunning it
# keeps the counters' values. CONTAINER_RUNTIME selects podman (default)
# or docker.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
runtime=${CONTAINER_RUNTIME:-podman}

if (($# != 2)); then
  echo "usage: $0 NODE MANIFESTS" >&2
  exit 2
fi
in=$(realpath -e "$2")
# kind names a node's container after the node.
rules=$(cd "$root" && go run ./hack/kind/nftrules -node "$1" <"$in")
"$runtime" exec -i "$1" nft -c -f - <<<"$rules"
"$runtime" exec -i "$1" nft -f - <<<"$rules"
"$runtime" exec "$1" nft list table inet dravoip
