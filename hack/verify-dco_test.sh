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

# Usage: hack/verify-dco_test.sh
#
# Runs hack/verify-dco.sh against throwaway repositories in both object
# formats. Set VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

# Keep throwaway repositories out of the caller's (git rebase --exec).
vars=$(git rev-parse --local-env-vars)
mapfile -t git_local <<<"$vars"
unset "${git_local[@]}"
# The caller's identity must not override the test identities.
unset GIT_AUTHOR_NAME GIT_AUTHOR_EMAIL GIT_AUTHOR_DATE
unset GIT_COMMITTER_NAME GIT_COMMITTER_EMAIL GIT_COMMITTER_DATE

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script=$hack/verify-dco.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0

run() { # BASE HEAD
  rc=0
  "$script" "$@" >/dev/null 2>"$tmp/err" || rc=$?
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
listed() { grep -qF "  $1 " <<<"$err"; }
not_listed() { ! grep -qF "$1" <<<"$err"; }
count_listed() { [[ $(grep -c '^  ' <<<"$err" || true) == "$1" ]]; }
has() { grep -qF "$1" <<<"$err"; }

# commit NAME EMAIL MESSAGE...: an empty commit; prints its hash.
commit() {
  local name=$1 email=$2 m args=()
  shift 2
  for m in "$@"; do args+=(-m "$m"); done
  git -c user.name="$name" -c user.email="$email" commit -q --allow-empty "${args[@]}"
  git rev-parse HEAD
}
# merge BRANCH MESSAGE...: a --no-ff merge by an unsigned merger.
merge() {
  local branch=$1
  shift
  git -c user.name=Merger -c user.email=merger@example.com merge -q --no-ff --no-edit -m "$@" "$branch" >/dev/null
}

suite() { # OBJECT_FORMAT
  local f=$1
  cd "$tmp"
  git init -q --object-format="$f" -b main "repo-$f"
  cd "repo-$f"
  git config core.hooksPath /dev/null
  git config user.name Base
  git config user.email base@example.com

  commit Base base@example.com "base" "Signed-off-by: Base <base@example.com>" >/dev/null
  git tag base

  local good none mismatch casediff multi inbody empty side merge evil testmerge conflict octopus
  good=$(commit Dev dev@example.com "good" "Signed-off-by: Dev <dev@example.com>")
  none=$(commit Dev dev@example.com "no sign-off" "Just a body.")
  mismatch=$(commit Dev dev@example.com "email mismatch" "Signed-off-by: Dev <other@example.com>")
  casediff=$(commit Dev Dev.Name@Example.COM "email case differs" "Signed-off-by: Dev <dev.name@example.com>")
  multi=$(commit Dev dev@example.com "second sign-off matches" "Signed-off-by: Someone <someone@example.com>
Signed-off-by: Dev <dev@example.com>")
  inbody=$(commit Dev dev@example.com "sign-off in the body only" "Signed-off-by: Dev <dev@example.com>" "More body after it.")
  empty=$(commit Empty "" "empty emails" "Signed-off-by: Empty <>")

  git checkout -q -b side base
  side=$(commit Dev dev@example.com "side" "Signed-off-by: Dev <dev@example.com>")
  git checkout -q main
  merge side "clean merge, unsigned"
  merge=$(git rev-parse HEAD)

  # An unsigned merge that adds a file neither parent has.
  git checkout -q -b side2 base
  commit Dev dev@example.com "side2" "Signed-off-by: Dev <dev@example.com>" >/dev/null
  git checkout -q main
  git -c user.name=Merger -c user.email=merger@example.com merge -q --no-ff --no-commit side2 >/dev/null 2>&1
  echo evil >evil.go
  git add evil.go
  git -c user.name=Merger -c user.email=merger@example.com commit -q -m "evil merge, unsigned"
  evil=$(git rev-parse HEAD)
  git tag mixed

  if [[ ${VERBOSE:-} == 1 ]]; then echo "$f repository, hash length ${#good}"; fi
  check "$f: merges have two parents" [ "$(git rev-list --no-walk --parents "$merge" "$evil" | wc -w)" -eq 6 ]

  run base mixed
  check "$f mixed: exit 1" [ "$rc" -eq 1 ]
  check "$f mixed: lists no sign-off" listed "$none"
  check "$f mixed: lists email mismatch" listed "$mismatch"
  check "$f mixed: lists sign-off in body only" listed "$inbody"
  check "$f mixed: lists empty emails" listed "$empty"
  check "$f mixed: lists evil merge" listed "$evil"
  check "$f mixed: exactly five listed" count_listed 5
  check "$f mixed: good not listed" not_listed "$good"
  check "$f mixed: case-only difference not listed" not_listed "$casediff"
  check "$f mixed: second matching sign-off not listed" not_listed "$multi"
  check "$f mixed: clean merge not listed" not_listed "$merge"
  check "$f mixed: side commit not listed" not_listed "$side"
  check "$f mixed: reason for missing" has "$none no sign-off: no Signed-off-by trailer"
  check "$f mixed: reason for mismatch" has "$mismatch email mismatch: no Signed-off-by matches author <dev@example.com>"
  check "$f mixed: reason for empty" has "$empty empty emails: empty author email"

  # Same author, signed off with an empty email.
  git checkout -q -b emptysig base
  commit Dev dev@example.com "empty sign-off email" "Signed-off-by: Dev <>" >/dev/null
  run base emptysig
  check "$f empty sign-off email: exit 1" [ "$rc" -eq 1 ]

  # Signed commits, a case-only difference and a clean unsigned merge.
  git checkout -q -b clean base
  commit Dev dev@example.com "good" "Signed-off-by: Dev <dev@example.com>" >/dev/null
  commit Dev Dev@Example.com "case differs" "Signed-off-by: Dev <dev@example.com>" >/dev/null
  merge side "clean merge, unsigned"
  run base clean
  check "$f clean: exit 0" [ "$rc" -eq 0 ]
  check "$f clean: stderr empty" [ -z "$err" ]

  # Nearby edits on both sides merge cleanly although --cc is not empty. The
  # contributor's own unsigned "git merge main" records only the automatic
  # result, so it passes. GitHub's test merge is the same kind of commit; the
  # dco job still checks the PR head because the test merge is not the
  # contributor's commit.
  git checkout -q -b nearbase base
  seq 1 20 >near.txt
  git add near.txt
  commit Dev dev@example.com "near base" "Signed-off-by: Dev <dev@example.com>" >/dev/null
  git checkout -q -b nearpr
  sed -i 's/^12$/twelve/' near.txt
  git add near.txt
  commit Dev dev@example.com "near pr" "Signed-off-by: Dev <dev@example.com>" >/dev/null
  git checkout -q nearbase
  sed -i 's/^10$/ten/' near.txt
  git add near.txt
  commit Dev dev@example.com "near base moves" "Signed-off-by: Dev <dev@example.com>" >/dev/null
  git checkout -q --detach nearbase
  merge nearpr "test merge, unsigned"
  testmerge=$(git rev-parse HEAD)
  git checkout -q nearpr
  merge nearbase "merge main, unsigned"
  check "$f nearby edits: --cc of the merge is not empty" [ -n "$(git diff-tree --no-commit-id --cc nearpr)" ]
  run nearbase nearpr
  check "$f nearby edits: own clean merge passes" [ "$rc" -eq 0 ]
  check "$f nearby edits: own clean merge not listed" [ -z "$err" ]
  run nearbase "$testmerge"
  check "$f nearby edits: test merge passes" [ "$rc" -eq 0 ]

  # The same line changed on both sides: a resolved conflict is new content.
  git checkout -q -b conflictpr nearbase~1
  sed -i 's/^10$/TEN/' near.txt
  git add near.txt
  commit Dev dev@example.com "conflict pr" "Signed-off-by: Dev <dev@example.com>" >/dev/null
  git -c user.name=Dev -c user.email=dev@example.com merge -q --no-edit nearbase >/dev/null 2>&1 || true
  seq 1 20 | sed 's/^10$/ten and TEN/' >near.txt
  git add near.txt
  git -c user.name=Dev -c user.email=dev@example.com commit -q --no-edit
  conflict=$(git rev-parse HEAD)
  check "$f conflict: merge has two parents" [ "$(git rev-list --no-walk --parents "$conflict" | wc -w)" -eq 3 ]
  check "$f conflict: parents really conflict" [ "$(git merge-tree --write-tree "$conflict^1" "$conflict^2" >/dev/null; echo $?)" -eq 1 ]
  run nearbase conflictpr
  check "$f conflict: unsigned resolution fails" [ "$rc" -eq 1 ]
  check "$f conflict: lists the merge" listed "$conflict"
  check "$f conflict: only the merge listed" count_listed 1
  # Recording merge-tree's own conflicted tree is not an automatic merge
  # either. Full hashes as arguments give the same marker labels as the script.
  local p1 p2 markers
  p1=$(git rev-parse "$conflict^1")
  p2=$(git rev-parse "$conflict^2")
  markers=$(git -c user.name=Dev -c user.email=dev@example.com commit-tree \
    "$(git merge-tree --write-tree --no-messages "$p1" "$p2" | head -n 1 || true)" \
    -p "$p1" -p "$p2" -m "conflict markers, unsigned")
  run nearbase "$markers"
  check "$f conflict markers: unsigned fails" [ "$rc" -eq 1 ]
  check "$f conflict markers: lists it" listed "$markers"
  git -c user.name=Dev -c user.email=dev@example.com commit -q --amend --no-edit -s
  run nearbase conflictpr
  check "$f conflict: signed resolution passes" [ "$rc" -eq 0 ]

  # An octopus merge always needs a sign-off.
  git checkout -q -b octo base
  commit Dev dev@example.com "octo" "Signed-off-by: Dev <dev@example.com>" >/dev/null
  git branch -q octo2 base
  git checkout -q octo2
  commit Dev dev@example.com "octo2" "Signed-off-by: Dev <dev@example.com>" >/dev/null
  git checkout -q octo
  git -c user.name=Merger -c user.email=merger@example.com merge -q --no-edit -m "octopus, unsigned" octo2 side >/dev/null
  octopus=$(git rev-parse HEAD)
  check "$f octopus: three parents" [ "$(git rev-list --no-walk --parents "$octopus" | wc -w)" -eq 4 ]
  run base octo
  check "$f octopus: unsigned fails" [ "$rc" -eq 1 ]
  check "$f octopus: lists it" listed "$octopus"

  # A .gitattributes from the range must not decide what is a clean merge:
  # merge=union would resolve this conflict silently.
  git checkout -q -b unionpr nearbase~1
  sed -i 's/^10$/UNION/' near.txt
  printf '* merge=union\n' >.gitattributes
  git add near.txt .gitattributes
  commit Dev dev@example.com "union pr" "Signed-off-by: Dev <dev@example.com>" >/dev/null
  merge nearbase "union merge, unsigned"
  local union
  union=$(git rev-parse HEAD)
  check "$f union: merge-tree with the PR's attributes is clean" \
    [ "$(git merge-tree --write-tree "$union^1" "$union^2" >/dev/null; echo $?)" -eq 0 ]
  run nearbase unionpr
  check "$f union: unsigned merge fails" [ "$rc" -eq 1 ]
  check "$f union: lists it" listed "$union"
  rm -f .gitattributes

  # Unrelated histories: merge-tree refuses them, so a signed merge must not
  # reach it, and an unsigned one is reported as a merge-tree failure.
  git checkout -q --orphan unrelated
  git rm -q -rf .
  echo other >other.txt
  git add other.txt
  commit Dev dev@example.com "unrelated root" "Signed-off-by: Dev <dev@example.com>" >/dev/null
  git checkout -q -b unrelsigned base
  git -c user.name=Dev -c user.email=dev@example.com merge -q --no-edit --signoff \
    --allow-unrelated-histories -m "unrelated merge, signed" unrelated >/dev/null
  run base unrelsigned
  check "$f unrelated signed merge: passes" [ "$rc" -eq 0 ]
  git checkout -q -b unrelunsigned base
  git -c user.name=Dev -c user.email=dev@example.com merge -q --no-edit \
    --allow-unrelated-histories -m "unrelated merge, unsigned" unrelated >/dev/null
  run base unrelunsigned
  check "$f unrelated unsigned merge: exit 2" [ "$rc" -eq 2 ]
  check "$f unrelated unsigned merge: names merge-tree" has "git merge-tree failed on merge"

  # A git older than 2.43 is refused up front.
  mkdir -p "$tmp/oldgit" "$tmp/badtree"
  cat >"$tmp/oldgit/git" <<SHIM
#!/usr/bin/env bash
if [[ \$1 == version ]]; then
  echo "git version 2.42.4"
  exit 0
fi
exec $(command -v git) "\$@"
SHIM
  # Any other merge-tree failure is reported as such.
  cat >"$tmp/badtree/git" <<SHIM
#!/usr/bin/env bash
for a in "\$@"; do
  if [[ \$a == merge-tree ]]; then
    echo "fatal: simulated merge-tree failure" >&2
    exit 128
  fi
done
exec $(command -v git) "\$@"
SHIM
  chmod +x "$tmp/oldgit/git" "$tmp/badtree/git"
  PATH=$tmp/oldgit:$PATH run base mixed
  check "$f old git: exit 2" [ "$rc" -eq 2 ]
  check "$f old git: says why" has "needs git 2.43 or later, found: git version 2.42.4"
  sed -i 's/2\.42\.4/2.43.0/' "$tmp/oldgit/git"
  PATH=$tmp/oldgit:$PATH run base mixed
  check "$f git 2.43.0: accepted" [ "$rc" -eq 1 ]
  check "$f git 2.43.0: no version complaint" not_listed "needs git"
  PATH=$tmp/badtree:$PATH run base mixed
  check "$f merge-tree failure: exit 2" [ "$rc" -eq 2 ]
  check "$f merge-tree failure: names it" has "git merge-tree failed on merge"
  check "$f merge-tree failure: not blamed on the version" not_listed "2.43"

  # Only a clean merge in the range: nothing was signed off.
  git checkout -q -b mergeonly base
  merge side "clean merge, unsigned"
  run side mergeonly
  check "$f merge only: exit 1" [ "$rc" -eq 1 ]
  check "$f merge only: says no non-merge commit" has "no non-merge commit"

  run base base
  check "$f empty range: exit 1" [ "$rc" -eq 1 ]
  check "$f empty range: says no non-merge commit" has "no non-merge commit"

  run main base
  check "$f head behind base: exit 1" [ "$rc" -eq 1 ]

  run no-such-ref HEAD
  check "$f unknown base: exit 2" [ "$rc" -eq 2 ]
  check "$f unknown base: names it" has "no-such-ref does not name a commit"
  run base no-such-ref
  check "$f unknown head: exit 2" [ "$rc" -eq 2 ]

  run base
  check "$f one argument: exit 2" [ "$rc" -eq 2 ]
}

suite sha1
suite sha256

if ((fails)); then
  echo "verify-dco_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "verify-dco_test: $passes checks passed"
