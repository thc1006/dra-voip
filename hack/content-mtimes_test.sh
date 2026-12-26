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

# Usage: hack/content-mtimes_test.sh
#
# Checks hack/content-mtimes.sh: checkouts of the same content get the same
# mtimes, changed content gets others, and go test then reuses a result only
# when the file its test reads is the same.

set -o errexit -o nounset -o pipefail

# Keep the test repository out of the caller's (git rebase --exec).
vars=$(git rev-parse --local-env-vars)
mapfile -t git_local <<<"$vars"
unset "${git_local[@]}"

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0
fail() { echo "FAIL: $*" >&2; fails=$((fails + 1)); }

export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
# A caller's -count=1 would turn the reuse off.
export GOENV=off GOFLAGS='' GOWORK=off
git="git -c user.name=t -c user.email=t@example.invalid"
repo=$tmp/repo
mkdir -p "$repo/p/testdata/d" "$repo/q"
cd "$repo"
echo 'module example.invalid/m' >go.mod
echo one >p/testdata/a
echo one >"p/testdata/d/two words"
echo two >p/testdata/d/$'two\nlines'
ln -s a p/testdata/link
echo two >q/b
cat >p/p_test.go <<'GO'
package p

import (
	"os"
	"testing"
)

func TestRead(t *testing.T) {
	if _, err := os.ReadFile("testdata/a"); err != nil {
		t.Fatal(err)
	}
}
GO
git init -q --object-format=sha1
git add .
$git commit -qm one

# times: the mtime and path of each file and directory of the tree, with ?
# for a newline in a path.
times() { find . -name .git -prune -o -printf '%T@ %p\0' | tr '\n\0' '?\n' | LC_ALL=C sort -k 2; }
# checkout: a new checkout of $repo at $tmp/w, with content's mtimes.
checkout() {
  cd "$tmp"
  rm -rf w
  git clone -q "$repo" w
  cd w
  (cd p && "$hack/content-mtimes.sh")
}
cached() { go test ./p | grep -c '(cached)' || true; }

checkout
one=$(times)
now=$(date +%s)
while read -r t p; do
  ((${t%.*} >= 946684800 && ${t%.*} < now - 3600)) || fail "the mtime of $p is $t"
done <<<"$one"
# a is blob 5626abf0f72e58d7a153368ba57db4c673c0e171. uutils' stat prints only microseconds.
got=$(find p/testdata/a -printf '%T@')
[[ $got == 1037020735.259188109* ]] || fail "the mtime of p/testdata/a is $got, not the one of its object ID"
go test ./p >/dev/null
checkout
[[ $(times) == "$one" ]] || fail "two checkouts differ: $(diff <(echo "$one") <(times) || true)"
[[ $(cached) == 1 ]] || fail "go test ran again for the same content"

# The same size, and only the directories above it change with it.
cd "$repo"
echo owe >p/testdata/a
$git commit -qam two
checkout
got=$({ diff <(echo "$one") <(times) || true; } | sed -n 's/^> [^ ]* //p' | xargs)
[[ $got == ". ./p ./p/testdata ./p/testdata/a" ]] || fail "after a change of p/testdata/a the mtimes of $got changed"
[[ $(cached) == 0 ]] || fail "go test did not run for other content"

# refused CASE: the script, run in p, fails and sets nothing.
refused() {
  local before
  before=$(times)
  if (cd p && "$hack/content-mtimes.sh") 2>/dev/null; then fail "$1: exit 0"; fi
  [[ $(times) == "$before" ]] || fail "$1: mtimes were set"
}
echo owt >q/b
refused "a file that differs from HEAD"
git add q/b
refused "a staged change"
git reset -q
for bit in assume-unchanged skip-worktree; do
  git update-index --"$bit" q/b
  refused "a changed file marked $bit"
  git update-index --no-"$bit" q/b
done

# A ceiling does not stop git when it is the current directory itself.
mkdir "$tmp/plain"
cd "$tmp/plain"
if err=$(LC_ALL=C GIT_CEILING_DIRECTORIES=$tmp "$hack/content-mtimes.sh" 2>&1); then fail "outside a repository: exit 0"; fi
[[ $err == *'not a git repository'* && $err != *content-mtimes.sh* ]] || fail "outside a repository: $err"

if ((fails)); then
  exit 1
fi
echo "content-mtimes_test: all checks passed"
