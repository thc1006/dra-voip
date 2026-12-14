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

# Usage: hack/release/build-binary_test.sh
#
# Runs hack/release/build-binary.sh on throwaway repositories with a module
# that needs no download and the Go on PATH as its toolchain. Set VERBOSE=1
# to print passing checks too.

set -o errexit -o nounset -o pipefail

# Keep throwaway repositories out of the caller's (git rebase --exec).
mapfile -t git_local < <(git rev-parse --local-env-vars)
wait "$!"
unset "${git_local[@]}"

script=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/build-binary.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 rc=0 err=
version=$(go env GOVERSION)

run() { # DIR ARGS...
  rc=0
  (cd "$1" && "$script" "${@:2}") >/dev/null 2>"$tmp/err" || rc=$?
  err=$(<"$tmp/err")
}
check() { # NAME COMMAND...
  local name=$1
  shift
  if "$@"; then
    passes=$((passes + 1))
    if [[ ${VERBOSE:-} == 1 ]]; then echo "PASS $name"; fi
  else
    fails=$((fails + 1))
    echo "FAIL $name (rc=$rc)"
    printf '%s\n' "$err" | sed 's/^/    /'
  fi
}
has() { grep -qF -- "$1" <<<"$err"; }
field() { jq -r ".$2" "$1"; } # RECORD FIELD
sha() { sha256sum <"$1" | cut -d' ' -f1; }
no_vcs() { ! grep -q vcs "$1"; }

# commit FILE CONTENT: writes FILE in the repository and commits it.
commit() {
  mkdir -p "$repo/$(dirname "$1")"
  printf '%s\n' "$2" >"$repo/$1"
  git -C "$repo" add "$1"
  git -C "$repo" -c user.name=T -c user.email=t@example.com commit -q -m "$1"
}

repo=$tmp/repo
git -c core.hooksPath=/dev/null init -q --object-format=sha256 "$repo"
commit go.mod "module example.com/hello

go 1.26.0

toolchain $version"
commit cmd/hello/main.go 'package main

func main() {}'

run "$repo" HEAD hello "$tmp/a"
check "build: exit 0" [ "$rc" -eq 0 ]
check "build: record names the commit" [ "$(field "$tmp/a/hello.json" commit)" == "$(git -C "$repo" rev-parse HEAD)" ]
check "build: record names the tree" [ "$(field "$tmp/a/hello.json" tree)" == "$(git -C "$repo" rev-parse 'HEAD^{tree}')" ]
check "build: record names the toolchain" [ "$(field "$tmp/a/hello.json" gotoolchain)" == "$version" ]
check "build: record has the binary's sha256" [ "$(field "$tmp/a/hello.json" sha256)" == "$(sha "$tmp/a/hello")" ]
check "build: record has the go version -m" [ "$(field "$tmp/a/hello.json" goVersionM)" == "$(<"$tmp/a/hello.sbom.txt")" ]
check "build: sbom names the binary" [ "$(head -n 1 "$tmp/a/hello.sbom.txt")" == "hello: $version" ]
check "build: no vcs stamp" no_vcs "$tmp/a/hello.sbom.txt"

# Another clone, a temp dir inside it and GOFLAGS from the caller.
git clone -q "$repo" "$tmp/clone"
mkdir "$tmp/clone/tmp"
(cd "$tmp/clone" && TMPDIR=$tmp/clone/tmp GOFLAGS=-mod=mod "$script" HEAD hello "$tmp/b") >/dev/null 2>"$tmp/err" || rc=$?
err=$(<"$tmp/err")
check "rebuild: exit 0" [ "$rc" -eq 0 ]
check "rebuild: same binary" [ "$(sha "$tmp/a/hello")" == "$(sha "$tmp/b/hello")" ]

commit go.mod "module example.com/hello

go ${version#go}"
run "$repo" HEAD hello "$tmp/e"
check "no toolchain line: exit 0" [ "$rc" -eq 0 ]
check "no toolchain line: the go line's" [ "$(field "$tmp/e/hello.json" gotoolchain)" == "$version" ]

sum=$(sha "$tmp/e/hello.sbom.txt")
commit images/hello/Containerfile "ARG SBOM_SHA256=$sum"
run "$repo" HEAD hello "$tmp/c"
check "pinned sbom: exit 0" [ "$rc" -eq 0 ]

commit images/hello/Containerfile "ARG SBOM_SHA256=${sum//?/0}"
run "$repo" HEAD hello "$tmp/d"
check "other pin: exit 1" [ "$rc" -eq 1 ]
check "other pin: says so" has "images/hello/Containerfile pins ${sum//?/0}"


run "$repo" no-such-ref hello "$tmp/f"
check "unknown ref: exit 2" [ "$rc" -eq 2 ]
check "unknown ref: says so" has "no-such-ref names no commit"
run "$repo" HEAD hello
check "two arguments: exit 2" [ "$rc" -eq 2 ]

if ((fails)); then
  echo "build-binary_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "build-binary_test: $passes checks passed"
