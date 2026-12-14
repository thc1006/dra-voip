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

# Usage: hack/release/build-binary.sh REF NAME DIR
#
# Builds cmd/NAME of the commit REF names, in the repository of the current
# directory, into DIR/NAME the way images/NAME/Containerfile builds it: from
# git archive REF with the modules vendored, CGO_ENABLED=0 and -trimpath, for
# linux/amd64. -buildvcs=false keeps a repository around the export out of
# the binary, and GOTOOLCHAIN is the toolchain REF's go.mod names, so any Go
# on PATH builds the same binary. DIR/NAME.sbom.txt is the binary's
# go version -m; when REF has images/NAME/Containerfile, its sha256 must be
# that file's SBOM_SHA256. DIR/NAME.json records the commit, its tree (the
# source digest), GOTOOLCHAIN, the binary's sha256 and the go version -m.

set -o errexit -o nounset -o pipefail

if (($# != 3)); then
  echo "usage: $0 REF NAME DIR" >&2
  exit 2
fi
ref=$1 name=$2
go=${GO:-go}
commit=$(git rev-parse --verify --quiet "$ref^{commit}") || {
  echo "build-binary.sh: $ref names no commit" >&2
  exit 2
}
tree=$(git rev-parse "$commit^{tree}")
mod=$(git show "$commit:go.mod")
toolchain=$(sed -n 's/^toolchain \(go[0-9.]*\)$/\1/p' <<<"$mod")
[[ -n $toolchain ]] || toolchain=go$(sed -n 's/^go \([0-9.]*\)$/\1/p' <<<"$mod")
if [[ $toolchain == go ]]; then
  echo "build-binary.sh: $ref's go.mod names no Go version" >&2
  exit 1
fi
mkdir -p "$3"
dir=$(cd "$3" && pwd)
src=$(mktemp -d)
trap 'rm -rf "$src"' EXIT
git archive "$commit" | tar -x -C "$src"
(
  cd "$src"
  export GOTOOLCHAIN=$toolchain GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_ENABLED=0
  GOFLAGS='' "$go" mod vendor
  GOFLAGS=-mod=vendor "$go" build -trimpath -buildvcs=false -o "$dir/$name" "./cmd/$name"
  cd "$dir"
  "$go" version -m "$name" >"$name.sbom.txt"
)
sum=$(sha256sum <"$dir/$name.sbom.txt")
sum=${sum%% *}
pin=$(git show "$commit:images/$name/Containerfile" 2>/dev/null | sed -n 's/^ARG SBOM_SHA256=//p') || true
if [[ -n $pin && $pin != "$sum" ]]; then
  echo "build-binary.sh: $name.sbom.txt has sha256 $sum, images/$name/Containerfile pins $pin" >&2
  exit 1
fi
bin=$(sha256sum <"$dir/$name")
jq -n --arg name "$name" --arg ref "$ref" --arg commit "$commit" --arg tree "$tree" \
  --arg gotoolchain "$toolchain" --arg sha256 "${bin%% *}" --rawfile sbom "$dir/$name.sbom.txt" \
  '{$name, $ref, $commit, $tree, $gotoolchain, $sha256, goVersionM: $sbom}' >"$dir/$name.json"
echo "built $dir/$name from $commit with $toolchain, sha256 ${bin%% *}"
