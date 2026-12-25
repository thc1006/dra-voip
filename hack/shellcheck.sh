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


# Usage: hack/shellcheck.sh ARGS...
#
# Runs shellcheck ARGS with the release below, downloaded once into
# _output/bin after checking its sha256, so that make verify and CI check
# the scripts with one shellcheck. Linux x86_64 and aarch64 only; set
# SHELLCHECK for make to use another one.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
version=v0.10.0
# Of the release tarballs, as shellcheck-py v0.10.0.1 pins them too.
declare -A sums=(
  [linux.x86_64]=6c881ab0698e4e6ea235245f22832860544f17ba386442fe7e9d629f8cbedf87
  [linux.aarch64]=324a7e89de8fa2aed0d0c28f3dab59cf84c6d74264022c00c22af665ed1a09bb
)

p=$(uname -s | tr '[:upper:]' '[:lower:]').$(uname -m)
if [[ -z ${sums[$p]:-} ]]; then
  echo "shellcheck.sh: no shellcheck $version release for $p" >&2
  exit 1
fi
bin=$root/_output/bin/shellcheck-$version-$p
if [[ ! -x $bin ]]; then
  name=shellcheck-$version.$p.tar.xz
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  # --retry alone does not retry the 403 that GitHub's downloads sometimes return.
  curl -fsSL --proto '=https' --retry 3 --retry-delay 10 --retry-all-errors -o "$tmp/$name" \
    "https://github.com/koalaman/shellcheck/releases/download/$version/$name"
  got=$(sha256sum "$tmp/$name")
  if [[ ${got%% *} != "${sums[$p]}" ]]; then
    echo "shellcheck.sh: sha256 mismatch for $name: got ${got%% *}, want ${sums[$p]}" >&2
    exit 1
  fi
  tar -xJf "$tmp/$name" -C "$tmp" "shellcheck-$version/shellcheck"
  mkdir -p "${bin%/*}"
  # Same directory, so the rename is atomic for concurrent runs.
  mv "$tmp/shellcheck-$version/shellcheck" "$bin.$$"
  mv -f "$bin.$$" "$bin"
  rm -rf "$tmp"
fi
exec "$bin" "$@"
