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

# Usage: hack/build-images.sh [pjsua|rtpengine|nft-helper|sipp|all]...
#
# Builds the G0 images from images/<name>/ one at a time, smoke-tests each in
# a dravoip-verify-<name> container, and writes its build inputs to
# _output/images/<name>.json and its build log to _output/images/<name>.log.
# CONTAINER_RUNTIME selects podman (default) or docker.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
runtime=${CONTAINER_RUNTIME:-podman}
out=$root/_output/images
all=(pjsua rtpengine nft-helper sipp)
declare -A tags=([pjsua]=2.18 [rtpengine]=mr26.0.1.30 [nft-helper]=0.1 [sipp]=v3.8.0)
limits=(--memory=16g --memory-swap=16g)

# apt_sources FILE prints the RUN step that writes the apt sources and retry
# setting, without the line continuation after its last line.
apt_sources() {
  sed -n '\|^RUN rm /etc/apt/sources.list.d/debian.sources|,\|> /etc/apt/apt.conf.d/80retries|p' "$1" |
    sed 's/ *\\$//'
}

# The images must share one base, one apt snapshot and one apt source text.
check_shared_inputs() {
  local name file ref='' got sources
  for name in "${all[@]}"; do
    file=$root/images/$name/Containerfile
    sources=$(apt_sources "$file")
    if [[ $sources != *'> /etc/apt/apt.conf.d/80retries' ]]; then
      echo "$file: no apt sources step ending in apt.conf.d/80retries" >&2
      exit 1
    fi
    got=$(grep -E '^ARG (BASE|DEBIAN_SNAPSHOT|SECURITY_SNAPSHOT)=' "$file")
    got+=$'\n'$sources
    if [[ -z $ref ]]; then
      ref=$got
    elif [[ $got != "$ref" ]]; then
      echo "$file: base, apt snapshot or apt sources differ from images/${all[0]}" >&2
      diff <(echo "$ref") <(echo "$got") >&2 || true
      exit 1
    fi
  done
}

# verify NAME smoke-tests the built image without a network.
verify() {
  local cmd
  # shellcheck disable=SC2016 # expanded by the container's shell
  case $1 in
    pjsua) cmd='ldd /usr/local/bin/pjsua > /tmp/ldd && ! grep "not found" /tmp/ldd && test -x /usr/local/bin/pjsua-wrapper && test "$(id -u)" = 10001' ;;
    rtpengine) cmd='rtpengine --version && ldd /usr/local/bin/rtpengine > /tmp/ldd && ! grep "not found" /tmp/ldd && grep libavcodec /tmp/ldd && test "$(id -u)" = 10001' ;;
    nft-helper) cmd='nft --version && ip -V' ;;
    # sipp -v exits 99 (EXIT_OTHER), so only grep decides.
    sipp) cmd='sipp -v | grep -F "SIPp v3.8.0"' ;;
  esac
  "$runtime" run --rm --name "dravoip-verify-$1" "${limits[@]}" --network none \
    "localhost/dra-voip/$1:${tags[$1]}" sh -c "$cmd"
}

label() {
  "$runtime" image inspect --format "{{index .Config.Labels \"dra-voip.$2\"}}" "$1"
}

# json_str VALUE prints VALUE as a JSON string, or null if it is empty.
json_str() {
  if [[ -z $1 || $1 == '<no value>' ]]; then echo null; else printf '"%s"' "$1"; fi
}

# record NAME writes the build inputs of the built image. Each value is read
# first, so a failed lookup stops the script instead of writing an empty one.
record() {
  local image=localhost/dra-voip/$1:${tags[$1]} id base deb sec ver commit patch
  id=$("$runtime" image inspect --format '{{.Id}}' "$image")
  base=$(label "$image" base)
  deb=$(label "$image" apt-snapshot.debian)
  sec=$(label "$image" apt-snapshot.debian-security)
  ver=$(label "$image" upstream.version)
  commit=$(label "$image" upstream.commit)
  patch=$(label "$image" upstream.patch)
  cat >"$out/$1.json" <<EOF
{
  "image": "$image",
  "imageID": "$id",
  "base": $(json_str "$base"),
  "aptSnapshot": {
    "debian": $(json_str "$deb"),
    "debianSecurity": $(json_str "$sec")
  },
  "upstream": {
    "version": $(json_str "$ver"),
    "commit": $(json_str "$commit"),
    "patch": $(json_str "$patch")
  }
}
EOF
}

build() {
  local name=$1 start=$SECONDS
  echo "building localhost/dra-voip/$name:${tags[$name]}" >&2
  "$runtime" build "${limits[@]}" --build-arg JOBS=8 \
    -t "localhost/dra-voip/$name:${tags[$name]}" \
    -f "$root/images/$name/Containerfile" "$root/images/$name" 2>&1 |
    tee "$out/$name.log" >&2
  verify "$name" 2>&1 | tee -a "$out/$name.log" >&2
  record "$name"
  echo "built $name in $((SECONDS - start))s, inputs in $out/$name.json" >&2
}

names=()
for arg in "${@:-all}"; do
  case $arg in
    all) names+=("${all[@]}") ;;
    pjsua | rtpengine | nft-helper | sipp) names+=("$arg") ;;
    *)
      echo "usage: $0 [pjsua|rtpengine|nft-helper|sipp|all]..." >&2
      exit 2
      ;;
  esac
done

check_shared_inputs
mkdir -p "$out"
for name in "${names[@]}"; do
  build "$name"
done
