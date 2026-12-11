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

# Usage: hack/registry-mirror.sh
#
# For CI's runners: has the container runtime pull docker.io images from
# mirror.gcr.io first and from Docker Hub when the mirror fails, so that a
# Docker Hub outage does not fail a pull the mirror can serve. Every
# docker.io image here is pinned by digest, which the runtime checks
# whichever registry serves it; podman takes only digests from the mirror.
# docker has no mode that limits a mirror to digests, and no CI job pulls a
# docker.io image by tag. CONTAINER_RUNTIME selects podman (default),
# configured for the user, or docker, whose daemon.json gets the mirror,
# keeps its other settings and is printed, and which is then restarted.

set -o errexit -o nounset -o pipefail

mirror=mirror.gcr.io
runtime=${CONTAINER_RUNTIME:-podman}
daemon=/etc/docker/daemon.json
registries=$HOME/.config/containers/registries.conf.d/50-docker-io-mirror.conf

main() {
  local conf new mirrors
  case $runtime in
    podman)
      mkdir -p "${registries%/*}"
      cat >"$registries" <<EOF
[[registry]]
prefix = "docker.io"
location = "docker.io"

[[registry.mirror]]
location = "$mirror"
pull-from-mirror = "digest-only"
EOF
      ;;
    docker)
      # A daemon.json that exists but cannot be read stops the script.
      conf='{}'
      if sudo test -e "$daemon"; then conf=$(sudo cat "$daemon"); fi
      new=$(jq --arg m "https://$mirror" '."registry-mirrors" = [$m]' <<<"$conf")
      sudo tee "$daemon" <<<"$new"
      sudo systemctl restart docker
      mirrors=$(docker info --format '{{range .RegistryConfig.Mirrors}}{{println .}}{{end}}')
      if ! grep -qxE "https://$mirror/?" <<<"$mirrors"; then
        echo "registry-mirror.sh: docker does not list $mirror as its mirror" >&2
        exit 1
      fi
      ;;
    *)
      echo "registry-mirror.sh: CONTAINER_RUNTIME must be podman or docker, not $runtime" >&2
      exit 2
      ;;
  esac
}

# Sourcing defines the functions only, for registry-mirror_test.sh.
if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  main "$@"
fi
