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

# Usage: hack/kind/cluster.sh create|delete NAME DIR
#
# Creates or deletes the G1 kind cluster NAME, which must start with
# dravoip-g1-, on rootless podman from hack/kind/cluster.yaml and the node
# image KIND_NODE_IMAGE, by default the one hack/kind/build-node-image.sh
# builds. The cluster has a podman network of its own name, and its
# kubeconfig is DIR/kubeconfig, not the user's. A failed create deletes what
# it left. podman can fail to stop a node, so deleting is retried three times;
# then any container, network or volume of the cluster left is listed.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
image=${KIND_NODE_IMAGE:-localhost/dra-voip/kind-node:v1.37.3}
export KIND_EXPERIMENTAL_PROVIDER=podman

create() { # NAME DIR
  if ! (cd "$root" && KIND_EXPERIMENTAL_PODMAN_NETWORK=$1 kind create cluster --name "$1" \
    --config hack/kind/cluster.yaml --image "$image" --kubeconfig "$2/kubeconfig" --wait 300s); then
    echo "cluster.sh: creating $1 failed; deleting it" >&2
    delete "$1" "$2" || true
    return 1
  fi
}

# residue NAME prints the containers, network and volumes of cluster NAME.
# kind labels a node's volume with the node's name.
residue() {
  podman ps -a --filter "label=io.x-k8s.kind.cluster=$1" --format 'container {{.Names}} {{.Status}}'
  if podman network exists "$1"; then echo "network $1"; fi
  podman volume ls --format json | jq -r --arg re "^$1-(control-plane|worker)[0-9]*\$" \
    '.[] | select(.Labels // {} | keys | any(test($re))) | "volume \(.Name)"'
}

delete() { # NAME DIR
  local try left vol
  for try in 1 2 3 4; do
    if kind delete cluster --name "$1" --kubeconfig "$2/kubeconfig"; then break; fi
    echo "cluster.sh: deleting $1 failed, attempt $try of 4" >&2
    if ((try < 4)); then sleep 10; fi
  done
  # kind removes a node's volume after the node, so a create that failed
  # after removing some nodes leaves their volumes.
  for vol in $(residue "$1" | sed -n 's/^volume //p'); do
    podman volume rm "$vol" >/dev/null || true
  done
  if podman network exists "$1"; then podman network rm "$1" >/dev/null || true; fi
  left=$(residue "$1")
  if [[ -n $left ]]; then
    printf 'cluster.sh: left after deleting %s:\n%s\n' "$1" "$left" >&2
    return 1
  fi
  rm -f "$2/kubeconfig"
}

if (($# != 3)) || [[ $1 != create && $1 != delete ]]; then
  echo "usage: $0 create|delete NAME DIR" >&2
  exit 2
fi
if [[ ! $2 =~ ^dravoip-g1-[a-z0-9-]+$ ]]; then
  echo "cluster.sh: cluster name $2 does not start with dravoip-g1-" >&2
  exit 2
fi
mkdir -p "$3"
"$1" "$2" "$(cd "$3" && pwd)"
