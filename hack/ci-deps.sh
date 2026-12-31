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

# Usage: hack/ci-deps.sh [-check] DIR TAGS...
#
# Writes the directories of this module's packages that a CI job builds or
# tests, one per line: DIR/kind.txt for the kind, demo and g1-kind jobs,
# DIR/media.txt for the media job, DIR/rollback.txt for the rollback job and
# DIR/smoke.txt for the g0a-docker job.
# go list -deps -test reads them without build tags and with each TAGS set.
# The changes job in ci.yml runs a job for a changed .go file only when the
# file's directory is in the job's list, and the kind jobs for a _test.go
# file only in test/e2e/g1. With -check it writes nothing and fails if a
# list is not what it would write.

set -o errexit -o nounset -o pipefail

check=0
if [[ ${1:-} == -check ]]; then
  check=1
  shift
fi
if (($# < 1)); then
  echo "usage: ${0##*/} [-check] DIR TAGS..." >&2
  exit 2
fi
dir=$1
shift
tags_sets=("$@")
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# list NAME PACKAGES...: writes the directories of PACKAGES and their deps.
list() {
  local name=$1 tags
  shift
  {
    echo "# Written by hack/ci-deps.sh; make verify checks it."
    for tags in '' "${tags_sets[@]}"; do
      (cd "$root" && "${GO:-go}" list -deps -test -tags "$tags" \
        -f '{{if and .Module .Module.Main}}{{.Dir}}{{end}}' "$@")
    done | sed "s|^$root\$|.|; s|^$root/||" | LC_ALL=C sort -u
  } >"$tmp/$name.txt"
}

# The Go images build ./cmd/...; the demo and TestG1 also run programs of
# hack/demo, hack/kind, g0run and the G2 cases' path.
list kind ./cmd/... ./hack/demo/... ./hack/kind/... ./test/e2e/g1/... ./test/e2e/g2/cmd/path ./test/media/cmd/g0run
# TestControllerHandover of kamailiocfg builds voip-controller and test/admission.
list media ./test/media/g711 ./test/media/kamailiocfg ./test/media/playfile ./test/media/g0a ./cmd/voip-controller ./test/admission
list rollback ./internal/relay ./test/media/kamailiocfg ./test/media/cmd/ngsend
list smoke ./test/media/g0a/cli

rc=0
for f in kind media rollback smoke; do
  if ((!check)); then
    cp "$tmp/$f.txt" "$dir/$f.txt"
  elif ! cmp -s "$tmp/$f.txt" "$dir/$f.txt"; then
    echo "${0##*/}: $dir/$f.txt is out of date; run ${0##*/} $dir ${tags_sets[*]}" >&2
    diff -u "$dir/$f.txt" "$tmp/$f.txt" >&2 || true
    rc=1
  fi
done
exit "$rc"
