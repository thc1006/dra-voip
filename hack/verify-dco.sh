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

# Usage: hack/verify-dco.sh <base> <head>
#
# Fails if a commit in base..head lacks a Signed-off-by trailer whose email
# matches the author email, ignoring case. An unsigned two-parent merge is
# exempt only when its tree is what git merge-tree produces from its parents
# without conflicts, using the base's .gitattributes, so a merge cannot carry
# unsigned changes. An unresolvable base or head, or a range without any
# non-merge commit, fails too. Needs git 2.43: --attr-source came in 2.41 and
# crashed merge-tree until 2.43.

set -o errexit -o nounset -o pipefail

if (($# != 2)); then
  echo "usage: ${0##*/} <base> <head>" >&2
  exit 2
fi
version=$(git version)
if ! [[ $version =~ ^git\ version\ ([0-9]+)\.([0-9]+) ]] ||
  ((BASH_REMATCH[1] < 2 || (BASH_REMATCH[1] == 2 && BASH_REMATCH[2] < 43))); then
  echo "${0##*/}: needs git 2.43 or later, found: $version" >&2
  exit 2
fi

for ref in "$1" "$2"; do
  if ! git rev-parse --quiet --verify "$ref^{commit}" >/dev/null; then
    echo "${0##*/}: $ref does not name a commit" >&2
    exit 2
  fi
done

base=$(git rev-parse "$1^{commit}")
log=$(mktemp)
trap 'rm -f "$log"' EXIT

# Read trailers only: a Signed-off-by line in the middle of the body is not a sign-off.
git log -z \
  --format='%H%x00%P%x00%ae%x00%(trailers:key=Signed-off-by,valueonly)' \
  "$1..$2" -- >"$log"

# signed_off_by AUTHOR_EMAIL SIGNOFFS: one of the newline-separated
# "Name <email>" values carries AUTHOR_EMAIL, which must not be empty.
signed_off_by() {
  local value
  [[ -n $1 ]] || return 1
  while IFS= read -r value; do
    [[ $value =~ \<([^<>]+)\>[[:space:]]*$ ]] || continue
    if [[ ${BASH_REMATCH[1],,} == "${1,,}" ]]; then
      return 0
    fi
  done <<<"$2"
  return 1
}

# automatic_merge SHA PARENTS: SHA has two parents and records exactly the
# conflict-free result of git merge-tree on them. Attributes come from the
# base: a .gitattributes from the range could declare merge=union and turn a
# conflict into a clean merge.
automatic_merge() {
  local parents tree rc=0
  read -r -a parents <<<"$2"
  ((${#parents[@]} == 2)) || return 1
  tree=$(git --attr-source="$base" merge-tree --write-tree --no-messages \
    "${parents[0]}" "${parents[1]}") || rc=$?
  case $rc in
    0) ;;
    1) return 1 ;; # conflicts
    *)
      echo "${0##*/}: git merge-tree failed on merge $1 (exit $rc)" >&2
      exit 2
      ;;
  esac
  [[ ${tree%%$'\n'*} == "$(git rev-parse "$1^{tree}")" ]]
}

failed=0
fail() { # SHA REASON
  if ((failed == 0)); then
    echo "commits without a Signed-off-by trailer matching the author email:" >&2
    failed=1
  fi
  echo "  $1 $(git show -s --format=%s "$1"): $2" >&2
}

commits=0
# With -z each commit is four NUL-terminated fields.
while IFS= read -r -d '' sha && IFS= read -r -d '' parents &&
  IFS= read -r -d '' author && IFS= read -r -d '' signoffs; do
  if [[ $parents != *" "* ]]; then
    commits=$((commits + 1))
  fi
  # A signed-off commit, merge or not, never needs merge-tree.
  signed_off_by "$author" "$signoffs" && continue
  if [[ $parents == *" "* ]]; then
    automatic_merge "$sha" "$parents" && continue
  fi

  if [[ -z $author ]]; then
    fail "$sha" "empty author email"
  elif [[ -z $signoffs ]]; then
    fail "$sha" "no Signed-off-by trailer"
  else
    fail "$sha" "no Signed-off-by matches author <$author>"
  fi
done <"$log"

if ((commits == 0)); then
  echo "${0##*/}: no non-merge commit in $1..$2" >&2
  exit 1
fi
exit "$failed"
