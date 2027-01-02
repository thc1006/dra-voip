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

# Usage: hack/fetch-helm.sh [-bin] [DIR]
#
# Puts the Helm releases the tests use into DIR/VERSION/helm, DIR being
# _output/helm by default, and prints DIR or, with -bin, the path of the
# first release's helm, which the scripts run. The chart tests render with
# v4.3.3 and compare with v3.22.2; no test uses the helm on PATH. A
# download must match both the sha256 pinned below and the release's
# .sha256sum file. Binaries already in DIR are kept while they match, and
# one that matches in DRAVOIP_HELM, a directory laid out as DIR, is copied
# instead of downloaded. Linux amd64 only.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

# The kind tests run the first.
versions=(v4.3.3 v3.22.2)
# From get.helm.sh/helm-VERSION-linux-amd64.tar.gz.sha256sum, and of the
# linux-amd64/helm binary in each tarball.
declare -A tgz_sums=(
  [v4.3.3]=6cdf79e68da335e67f615c89c9ff090ff4733dbfef5ee8fd5f93ffbdd7460656
  [v3.22.2]=ceb5ab7ba9f8e973a79c23fe68b5932dbf4f943cb2de0679aaf54e68794a9ffd
)
declare -A bin_sums=(
  [v4.3.3]=aa3a2a5e06dce2711845f61255956373a7360ab3ce4f961e164d15d4e5485d5a
  [v3.22.2]=3c0d3b74fc5d5d4a86572103c234cfc38ae3860de15012d15f52900948f4ceea
)

host() { echo "$(uname -s)/$(uname -m)"; }

# Each try gets connect_timeout seconds to connect and max_time in all, and
# one run downloads for at most budget seconds, so a stalled server fails
# the run before a CI step's timeout. Each Helm tarball is about 20 MB.
connect_timeout=20 max_time=120 retries=3 budget=240
# A try also ends when it gets less than min_speed bytes a second for
# stall_time seconds.
min_speed=10000 stall_time=15
# curl's retries can be over long before budget, so a download that timed
# out, or whose host did not resolve, starts again after retry_wait seconds.
retry_wait=15

fetch() { # URL FILE
  local left rc
  while :; do
    left=$((budget - SECONDS)) rc=0
    if ((left <= 0)); then
      echo "fetch-helm.sh: the ${budget}s download budget is used up before $1" >&2
      return 1
    fi
    timeout "$left" curl --fail --silent --show-error --location --proto '=https' --retry "$retries" \
      --retry-all-errors --connect-timeout "$connect_timeout" --max-time "$max_time" \
      --speed-limit "$min_speed" --speed-time "$stall_time" -o "$2" "$1" || rc=$?
    # 6: the host name did not resolve. 28: the try timed out or stalled.
    if (((rc != 6 && rc != 28) || SECONDS + retry_wait >= budget)); then break; fi
    sleep "$retry_wait"
  done
  if ((rc == 124)); then
    echo "fetch-helm.sh: the ${budget}s download budget ran out during $1" >&2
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
  echo "fetch-helm.sh: sha256 mismatch for $1: got $got, pinned $3, release ${4:-none}" >&2
  return 1
}

# install DIR VERSION runs in a subshell, so its trap removes a part file.
# It goes to a temp dir inside DIR/VERSION, so the final rename is atomic.
install() (
  local dir=$1/$2 name=helm-$2-linux-amd64 tmp release=
  mkdir -p "$dir"
  tmp=$(mktemp -d "$dir/.fetch.XXXXXX")
  trap 'rm -rf "$tmp"' EXIT
  if [[ -f ${DRAVOIP_HELM:-}/$2/helm ]] && cp "$DRAVOIP_HELM/$2/helm" "$tmp/helm" &&
    [[ $(sha256 "$tmp/helm") == "${bin_sums[$2]}" ]]; then
    chmod 0755 "$tmp/helm"
    mv -f "$tmp/helm" "$dir/helm"
    return
  fi
  fetch "https://get.helm.sh/$name.tar.gz" "$tmp/helm.tar.gz"
  fetch "https://get.helm.sh/$name.tar.gz.sha256sum" "$tmp/sha256sum"
  read -r release _ <"$tmp/sha256sum" || true
  verify "$name.tar.gz" "$tmp/helm.tar.gz" "${tgz_sums[$2]}" "$release"
  tar -xzf "$tmp/helm.tar.gz" -C "$tmp" linux-amd64/helm
  verify "$name/helm" "$tmp/linux-amd64/helm" "${bin_sums[$2]}" "${bin_sums[$2]}"
  chmod 0755 "$tmp/linux-amd64/helm"
  mv -f "$tmp/linux-amd64/helm" "$dir/helm"
)

main() {
  if [[ $(host) != Linux/x86_64 ]]; then
    echo "fetch-helm.sh: official binaries for linux amd64 only, not $(host)" >&2
    exit 1
  fi
  local bin='' dir v
  if [[ ${1:-} == -bin ]]; then bin=1 && shift; fi
  dir=${1:-$root/_output/helm}
  for v in "${versions[@]}"; do
    if [[ ! -f $dir/$v/helm || $(sha256 "$dir/$v/helm") != "${bin_sums[$v]}" ]]; then
      install "$dir" "$v"
    fi
  done
  echo "$dir${bin:+/${versions[0]}/helm}"
}

# Sourcing defines the functions only, for hack/fetch-helm_test.sh.
if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  main "$@"
fi
