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

# Usage: BEFORE=COMMIT hack/upgrade-base.sh
#
# Prints base=COMMIT, the commit that the upgrade tests of
# release-upgrade.yml install first, and says why on stderr. It is the newest
# commit before HEAD at which ci-kind.yml passed on a push to main: a newer
# push takes the place of a waiting run, so main before the push can hold
# changes that no run has upgraded across. Without such a commit, or when the
# runs cannot be listed, it fails.
#
# BEFORE is main before the push. It is the base when dra-voip-node of the
# commit that passed does not read the state schema that HEAD writes, and when
# every commit that passed is before floor: from there TestUpgradeRollback
# fails, and the base would never move on. Without BEFORE, in a nightly or a
# manual run, the newest release vX.Y.Z before HEAD comes first, and HEAD^1
# stands for BEFORE.
#
# Reads GH_TOKEN and GITHUB_REPOSITORY, and needs the history of HEAD.

set -o errexit -o nounset -o pipefail

# The merge commit on main of a change X that, by intent, no upgrade from
# before it passes. ci-kind.yml then fails on every push, since its base stays
# before X. To end that:
# 1. Make sure from the failed run that X is the reason. floor is not for an
#    upgrade that broke by mistake: it would hide that.
# 2. Set floor to X's merge commit in a pull request.
# A base from the list is then X or newer. Until ci-kind.yml passes once, the
# base is BEFORE, which holds X. An old floor does no harm.
floor=

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=hack/state-schemas.sh
source "$root/hack/state-schemas.sh"

say() { echo "${0##*/}: $1" >&2; }

fail() {
  say "$1"
  exit 1
}

# before A B: A is an ancestor of B or B itself.
before() { git -C "$root" merge-base --is-ancestor "$1" "$2" 2>/dev/null; }

head=$(git -C "$root" rev-parse HEAD)

# answer COMMIT REASON: prints the base and ends.
answer() {
  local commit
  commit=$(git -C "$root" rev-parse --verify --quiet "$1^{commit}") || fail "no base: $1 is not in the clone"
  if [[ $commit == "$head" ]] || ! before "$commit" HEAD; then fail "no base: $1 is not a commit before HEAD"; fi
  say "base $commit: $2"
  echo "base=$commit"
  exit 0
}

if [[ -n $floor ]] && ! before "$floor" HEAD; then fail "floor $floor is not a commit before HEAD"; fi

if [[ -z ${BEFORE:-} ]]; then
  tags=$(git -C "$root" tag --merged HEAD --no-contains HEAD --list 'v*' --sort=-v:refname)
  if tag=$(grep -m 1 -E '^v[0-9]+\.[0-9]+\.[0-9]+$' <<<"$tags"); then
    answer "$tag" "the newest release, $tag"
  fi
  BEFORE=HEAD^1
fi

# list prints the commits of the last 20 passes, the newest first.
list() {
  timeout 60 gh api -X GET "repos/$GITHUB_REPOSITORY/actions/workflows/ci-kind.yml/runs" \
    -f branch=main -f event=push -f status=success -f per_page=20 --jq '.workflow_runs[].head_sha'
}
passed=$(list) || { sleep 20 && passed=$(list); } || fail "no base: the runs of ci-kind.yml cannot be listed"

w=$(writes "$root")
if [[ -z $w ]]; then fail "no state schema that HEAD writes in internal/state/schema.go"; fi
past=
for c in $passed; do
  if [[ $c == "$head" ]] || ! before "$c" HEAD; then continue; fi
  if [[ -n $floor ]] && ! before "$floor" "$c"; then
    past=$c
    continue
  fi
  tree=$(mktemp -d)
  trap 'rm -rf "$tree"' EXIT
  mkdir -p "$tree/internal/state"
  git -C "$root" show "$c:internal/state/schema.go" >"$tree/internal/state/schema.go" || true
  r=$(reads "$tree")
  if [[ -z $r ]]; then fail "no base: no state schema that $c reads in its internal/state/schema.go"; fi
  if ((w > r)); then
    answer "$BEFORE" "$BEFORE, since $c reads state schemas up to $r and HEAD writes $w"
  fi
  answer "$c" "the newest commit before HEAD at which ci-kind.yml passed"
done
if [[ -n $past ]]; then answer "$BEFORE" "$BEFORE, since ci-kind.yml passed at no commit from floor $floor on"; fi
fail "no base: ci-kind.yml passed at no commit before HEAD in its last 20 passes"
