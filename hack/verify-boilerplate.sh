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

# Usage: hack/verify-boilerplate.sh
#
# Fails if a source file in the current git repository, tracked or untracked
# but not ignored, does not start with its license header from hack/boilerplate.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(git rev-parse --show-toplevel)
cd "$root"

# header_ok FILE TEMPLATE SKIP: FILE starts with TEMPLATE. SKIP "shebang"
# allows a leading #! line and the blank lines after it; SKIP "gobuild" allows
# one leading //go:build line followed by exactly one blank line.
header_ok() {
  local n
  n=$(wc -l <"$2")
  cmp -s "$2" <(awk -v n="$n" -v skip="$3" '
    NR == 1 && skip == "shebang" && /^#!/ { blanks = 1; next }
    blanks && /^$/ { next }
    NR == 1 && skip == "gobuild" && /^\/\/go:build / { build = 1; next }
    NR == 2 && build {
      if ($0 == "") next
      print "missing blank line after //go:build"
      exit
    }
    { blanks = 0; print; if (++printed == n) exit }' "$1")
}

# Through a file: bash can lose the status of a process substitution.
list=$(mktemp)
trap 'rm -f "$list"' EXIT
"$hack/ls-files.sh" >"$list"
mapfile -d '' files <"$list"

bad=()
for f in "${files[@]}"; do
  case ${f##*/} in
    *.go) template=boilerplate.go.txt skip=gobuild ;;
    *.c | *.h) template=boilerplate.go.txt skip=none ;;
    *.sh | *.pl | Makefile | Containerfile | *.cfg) template=boilerplate.sh.txt skip=shebang ;;
    *) continue ;;
  esac
  header_ok "$f" "$hack/boilerplate/$template" "$skip" || bad+=("$f")
done

if ((${#bad[@]})); then
  echo "missing or wrong license header (templates in hack/boilerplate):" >&2
  printf '  %s\n' "${bad[@]}" >&2
  exit 1
fi
