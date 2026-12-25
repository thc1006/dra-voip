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

# Usage: GOLANGCI_LINT_VERSION=vX.Y.Z hack/golangci-lint.sh ARGS...
#
# Runs golangci-lint ARGS with the release binary of GOLANGCI_LINT_VERSION,
# downloaded once into _output/bin after checking its sha256 below. On other
# platforms, or with GOLANGCI_LINT_FROM_SOURCE=1, builds it with go run
# instead. A checksum mismatch always fails. GOLANGCI_LINT_GOOS sets GOOS for
# golangci-lint alone, so that it lints the files of that system.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

# From the release's checksums.txt. Update together with
# GOLANGCI_LINT_VERSION in the Makefile.
# Verify the tarballs: gh attestation verify FILE --repo golangci/golangci-lint
declare -A sums=(
  [v2.15.0/darwin-amd64]=767b899a28285e88ded2823d5dcc4bc5ef681173eb2d80f029a7b17ee4ece3b8
  [v2.15.0/darwin-arm64]=d1e409481a8ca846c4bc97e781eb5cb1bd5c23353a0b3977a1cbda1b1b6447d5
  [v2.15.0/linux-amd64]=9b7fe6a6bf6334b98decf8d86b11415ea7889afdabdd1959fdce23af2a9ebcea
  [v2.15.0/linux-arm64]=b4d8f17068b35ee6060cc2f69a16fb48740d706fbba81661c318649c114a6998
)

# platform OS MACHINE: the release suffix for uname -s and uname -m.
platform() {
  local os arch
  case $1 in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) return 1 ;;
  esac
  case $2 in
    x86_64 | amd64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *) return 1 ;;
  esac
  echo "$os-$arch"
}

host_platform() { platform "$(uname -s)" "$(uname -m)"; }

fetch() { # URL FILE
  # --retry alone does not retry the 403 that GitHub's downloads sometimes return.
  curl -fsSL --proto '=https' --retry 3 --retry-delay 10 --retry-all-errors -o "$2" "$1"
}

sha256() { # FILE
  local out
  if command -v sha256sum >/dev/null; then
    out=$(sha256sum "$1")
  else
    out=$(shasum -a 256 "$1")
  fi
  echo "${out%% *}"
}

# install_release VERSION PLATFORM BIN runs in a subshell, so its trap
# cleans up before main execs.
install_release() (
  local version=$1 p=$2 bin=$3
  local name=golangci-lint-${version#v}-$p tmp got
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  fetch "https://github.com/golangci/golangci-lint/releases/download/$version/$name.tar.gz" "$tmp/$name.tar.gz"
  got=$(sha256 "$tmp/$name.tar.gz")
  if [[ $got != "${sums[$version/$p]}" ]]; then
    echo "golangci-lint.sh: sha256 mismatch for $name.tar.gz: got $got, want ${sums[$version/$p]}" >&2
    exit 1
  fi
  tar -xzf "$tmp/$name.tar.gz" -C "$tmp" "$name/golangci-lint"
  mkdir -p "${bin%/*}"
  # Same directory, so the rename is atomic for concurrent runs.
  mv "$tmp/$name/golangci-lint" "$bin.$$"
  mv -f "$bin.$$" "$bin"
)

main() {
  local version=${GOLANGCI_LINT_VERSION:?is not set; make lint sets it}
  local key known=false p
  for key in "${!sums[@]}"; do
    if [[ $key == "$version/"* ]]; then known=true; fi
  done
  if [[ $known != true ]]; then
    echo "golangci-lint.sh: no checksums for golangci-lint $version; add them to hack/golangci-lint.sh" >&2
    exit 1
  fi
  # A GOOS for golangci-lint, not for building it.
  local goos=${GOLANGCI_LINT_GOOS:-}
  if [[ -n $goos && ! $goos =~ ^[a-z0-9]+$ ]]; then
    echo "golangci-lint.sh: GOLANGCI_LINT_GOOS is not a GOOS: $goos" >&2
    exit 1
  fi

  if [[ ${GOLANGCI_LINT_FROM_SOURCE:-} != 1 ]]; then
    if p=$(host_platform) && [[ -n ${sums[$version/$p]:-} ]]; then
      # Per platform, since a checkout can be shared between hosts.
      local bin=$root/_output/bin/golangci-lint-$version-$p
      if [[ ! -x $bin ]]; then install_release "$version" "$p" "$bin"; fi
      if [[ -n $goos ]]; then export GOOS=$goos; fi
      exec "$bin" "$@"
    fi
    echo "golangci-lint.sh: no release binary for $(uname -s) $(uname -m); building from source" >&2
  fi
  # go run with GOOS set would build a binary for that system, which does
  # not start here; -exec passes GOOS to the binary only.
  local run=(run)
  if [[ -n $goos ]]; then run+=(-exec "env GOOS=$goos"); fi
  exec "${GO:-go}" "${run[@]}" "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$version" "$@"
}

# Sourcing defines the functions only, for hack/golangci-lint_test.sh.
if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  main "$@"
fi
