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

# Usage: hack/fetch-control-plane.sh [DIR]
#
# Puts the official kube-apiserver and etcd binaries that test/admission runs
# into DIR, _output/control-plane by default, and prints DIR. A download must
# match both the sha256 pinned below and the release's own checksum file.
# Binaries already in DIR are kept while they match. Linux amd64 only.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

kube_version=v1.38.0
etcd_version=v3.7.3
etcd_name=etcd-$etcd_version-linux-amd64
# From dl.k8s.io/v1.38.0/bin/linux/amd64/kube-apiserver.sha256.
apiserver_sum=de50ec2634148f2682dd83842f5c601a37cca5a4ba76553b830019d6a9a8ef68
# From the etcd v3.7.3 release's SHA256SUMS, and of the etcd binary in it.
etcd_sum=5dfa9cc3b3ce3b4b491fbcc2057d3daa166bcc6676f743fcd20f8e5760cb9775
etcd_binary_sum=31d9765b3ea2759838fb84b7b6b0c8bfe90c18ad86621ceec0b1e015afd96903

host() { echo "$(uname -s)/$(uname -m)"; }

# Each try gets connect_timeout seconds to connect and max_time in all, and
# one run downloads for at most budget seconds, so a stalled server fails
# the run before a CI step's timeout. The largest file, kube-apiserver, is about 96 MB.
connect_timeout=20 max_time=120 retries=3 budget=240

fetch() { # URL FILE
  local left=$((budget - SECONDS)) rc=0
  if ((left <= 0)); then
    echo "fetch-control-plane.sh: the ${budget}s download budget is used up before $1" >&2
    return 1
  fi
  timeout "$left" curl --fail --silent --show-error --location --proto '=https' --retry "$retries" \
    --retry-all-errors --connect-timeout "$connect_timeout" --max-time "$max_time" -o "$2" "$1" || rc=$?
  if ((rc == 124)); then
    echo "fetch-control-plane.sh: the ${budget}s download budget ran out during $1" >&2
  fi
  return "$rc"
}

sha256() { # FILE
  local out
  out=$(sha256sum "$1")
  echo "${out%% *}"
}

verify() { # NAME FILE PINNED RELEASE
  local got
  got=$(sha256 "$2")
  if [[ $got == "$3" && $got == "$4" ]]; then return 0; fi
  echo "fetch-control-plane.sh: sha256 mismatch for $1: got $got, pinned $3, release ${4:-none}" >&2
  return 1
}

# install DIR runs in a subshell, so its trap removes the downloads. They go
# to a temp dir inside DIR, so the final renames are atomic.
install() (
  local dir=$1 tmp url release=
  mkdir -p "$dir"
  tmp=$(mktemp -d "$dir/.fetch.XXXXXX")
  trap 'rm -rf "$tmp"' EXIT
  url=https://dl.k8s.io/$kube_version/bin/linux/amd64/kube-apiserver
  fetch "$url" "$tmp/kube-apiserver"
  fetch "$url.sha256" "$tmp/kube-apiserver.sha256"
  read -r release _ <"$tmp/kube-apiserver.sha256" || true
  verify kube-apiserver "$tmp/kube-apiserver" "$apiserver_sum" "$release"
  url=https://github.com/etcd-io/etcd/releases/download/$etcd_version
  fetch "$url/$etcd_name.tar.gz" "$tmp/etcd.tar.gz"
  fetch "$url/SHA256SUMS" "$tmp/SHA256SUMS"
  release=$(awk -v f="$etcd_name.tar.gz" '$2 == f { print $1 }' "$tmp/SHA256SUMS")
  verify "$etcd_name.tar.gz" "$tmp/etcd.tar.gz" "$etcd_sum" "$release"
  tar -xzf "$tmp/etcd.tar.gz" -C "$tmp" "$etcd_name/etcd"
  verify "$etcd_name/etcd" "$tmp/$etcd_name/etcd" "$etcd_binary_sum" "$etcd_binary_sum"
  chmod 0755 "$tmp/kube-apiserver" "$tmp/$etcd_name/etcd"
  mv -f "$tmp/kube-apiserver" "$dir/kube-apiserver"
  mv -f "$tmp/$etcd_name/etcd" "$dir/etcd"
)

main() {
  if [[ $(host) != Linux/x86_64 ]]; then
    echo "fetch-control-plane.sh: official binaries for linux amd64 only, not $(host)" >&2
    exit 1
  fi
  local dir=${1:-$root/_output/control-plane}
  if [[ ! -f $dir/kube-apiserver || ! -f $dir/etcd ||
    $(sha256 "$dir/kube-apiserver") != "$apiserver_sum" ||
    $(sha256 "$dir/etcd") != "$etcd_binary_sum" ]]; then
    install "$dir"
  fi
  echo "$dir"
}

# Sourcing defines the functions only, for hack/fetch-control-plane_test.sh.
if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  main "$@"
fi
