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

# Usage: hack/git-env_test.sh
#
# Runs the self-tests that build throwaway git repositories with the
# repository-local variables pointing at a sentinel repository, and fails
# unless each exits 0 and leaves every file of the sentinel as it was. The
# sentinel has one commit and a linked worktree. The self-test runs in that
# worktree with the GIT_DIR of the worktree, as git rebase --exec sets it
# there, the index, object and common directories of the main repository and
# GIT_WORK_TREE and GIT_CONFIG, as the environment of a caller can have them,
# and with GIT_AUTHOR_* set as a commit hook has them and GIT_COMMITTER_* as a
# caller's environment can have them. Set VERBOSE=1 to print passing checks
# too.

set -o errexit -o nounset -o pipefail

# Keep the sentinels out of the caller's repository.
vars=$(git rev-parse --local-env-vars)
mapfile -t git_local <<<"$vars"
unset "${git_local[@]}"

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 n=0

check() { # NAME COMMAND...
  local name=$1
  shift
  if "$@"; then
    passes=$((passes + 1))
    if [[ ${VERBOSE:-} == 1 ]]; then echo "PASS $name"; fi
  else
    fails=$((fails + 1))
    echo "FAIL $name"
    printf '%s\n' "$err" | sed 's/^/    /'
  fi
}

# snap DIR: the path and sha256 of every file under DIR.
snap() {
  (cd "$1" && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum)
}

# sentinel_run SELFTEST: runs hack/SELFTEST against a fresh sentinel. Sets rc,
# out (exit status and the first 10 lines of output) and diff (the first 20
# lines of the change in the sentinel's files).
sentinel_run() {
  local s main wt
  s=$tmp/$((n += 1))
  main=$s/main wt=$s/wt
  git -c core.hooksPath=/dev/null init -q "$main"
  git -C "$main" -c core.hooksPath=/dev/null \
    -c user.name=Sentinel -c user.email=sentinel@example.com \
    commit -q --allow-empty -m sentinel
  git -C "$main" -c core.hooksPath=/dev/null worktree add -q --detach "$wt"
  snap "$s" >"$tmp/before"
  rc=0
  (
    cd "$wt"
    export GIT_DIR=$main/.git/worktrees/wt GIT_WORK_TREE=$wt
    export GIT_INDEX_FILE=$main/.git/index GIT_CONFIG=$main/.git/config
    export GIT_OBJECT_DIRECTORY=$main/.git/objects GIT_COMMON_DIR=$main/.git
    export GIT_AUTHOR_NAME=Hook GIT_AUTHOR_EMAIL=hook@example.com
    export GIT_AUTHOR_DATE=2001-01-01T00:00:00Z
    export GIT_COMMITTER_NAME=Hook GIT_COMMITTER_EMAIL=hook@example.com
    "$hack/$1"
  ) >"$tmp/out" 2>&1 || rc=$?
  snap "$s" >"$tmp/after"
  out="exit status $rc"$'\n'$(head -n 10 "$tmp/out")
  diff=$(diff "$tmp/before" "$tmp/after" | head -n 20 || true)
}
exited_0() { err=$out && [ "$rc" -eq 0 ]; }
unchanged() { err=$diff && [ -z "$diff" ]; }

for t in verify-boilerplate_test.sh verify-dco_test.sh content-mtimes_test.sh; do
  sentinel_run "$t"
  check "$t: exit 0" exited_0
  check "$t: sentinel unchanged" unchanged
done

if ((fails)); then
  echo "git-env_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "git-env_test: $passes checks passed"
