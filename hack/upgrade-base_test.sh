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

# Usage: hack/upgrade-base_test.sh
#
# Runs hack/upgrade-base.sh in a repository of six commits, c1 to c6, and
# side, which left main at c2. HEAD is c5 until the last two checks. A fake
# gh on PATH records its arguments and prints the commits in passed, after
# GH_FAIL failures; the real gh is never called.
# Set VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

# A gh function in the caller's environment would shadow the fake, and git's
# variables would name the caller's repository.
unset -f gh
vars=$(git rev-parse --local-env-vars)
mapfile -t git_local <<<"$vars"
unset "${git_local[@]}"

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0

mkdir "$tmp/bin"
cat >"$tmp/bin/gh" <<'FAKE'
#!/usr/bin/env bash
{ printf '[%s]' "$@"; echo; } >"$GH_ARGV"
echo >>"$GH_CALLS"
if (($(wc -l <"$GH_CALLS") <= ${GH_FAIL:-0})); then
  echo "fake gh: failed" >&2
  exit 1
fi
cat "$GH_PASSED"
FAKE
printf '#!/bin/sh\n' >"$tmp/bin/sleep"
chmod +x "$tmp/bin/gh" "$tmp/bin/sleep"
export PATH="$tmp/bin:$PATH" GH_ARGV=$tmp/argv GH_CALLS=$tmp/calls GH_PASSED=$tmp/passed GH_TOKEN=token GITHUB_REPOSITORY=o/r

repo=$tmp/repo
g() { git -C "$repo" -c core.hooksPath=/dev/null -c user.name=T -c user.email=t@example.com "$@"; }

# commit NAME SCHEMA: a commit, tagged NAME, that reads and writes SCHEMA.
commit() {
  printf 'const TargetSchema = %s\nvar SupportedSchemas = []uint32{1, %s}\n' "$2" "$2" >"$repo/internal/state/schema.go"
  g add -A
  g commit -q --allow-empty -m "$1"
  g tag "$1"
}

git -c core.hooksPath=/dev/null init -q -b main "$repo"
mkdir -p "$repo/hack" "$repo/internal/state"
cp "$hack/upgrade-base.sh" "$hack/state-schemas.sh" "$repo/hack/"
commit c1 2
commit c2 3
g checkout -q --detach
commit side 3
g checkout -q main
for c in c3 c4 c5 c6; do commit "$c" 3; done
g checkout -q --detach c5

# passed NAME...: ci-kind.yml passed at these commits, the newest first.
passed() {
  local c
  for c; do g rev-parse "$c"; done >"$GH_PASSED"
}

# floor VALUE: sets floor in the script under test.
floor() { sed "s/^floor=.*/floor=$1/" "$hack/upgrade-base.sh" >"$repo/hack/upgrade-base.sh"; }
floor ""

# check NAME WANT REASON: runs the script and wants the commit WANT, or its
# failure for "fail", and REASON on stderr.
check() {
  local got want=fail
  : >"$GH_CALLS"
  if [[ $2 != fail ]]; then want=base=$(g rev-parse "$2"); fi
  got=$("$repo/hack/upgrade-base.sh" 2>"$tmp/err") || got=fail
  if [[ $got == "$want" ]] && grep -qF -- "$3" "$tmp/err"; then
    passes=$((passes + 1))
    if [[ ${VERBOSE:-} == 1 ]]; then echo "PASS $1"; fi
  else
    fails=$((fails + 1))
    echo "FAIL $1: got $got, want $want and \"$3\""
    sed 's/^/    /' "$tmp/err"
  fi
}

newest="the newest commit before HEAD at which ci-kind.yml passed"
none="ci-kind.yml passed at no commit before HEAD"
export BEFORE
BEFORE=$(g rev-parse c4)

passed c4 c3
check "the push before passed" c4 "$newest"
want='[api][-X][GET][repos/o/r/actions/workflows/ci-kind.yml/runs][-f][branch=main][-f][event=push][-f][status=success][-f][per_page=20][--jq][.workflow_runs[].head_sha]'
if [[ $(cat "$GH_ARGV") == "$want" ]]; then
  passes=$((passes + 1))
else
  fails=$((fails + 1))
  echo "FAIL the query: gh got $(cat "$GH_ARGV"), want $want"
fi
passed c2
check "newer pushes replaced the runs of c3 and c4" c2 "$newest"
passed
check "no run passed" fail "$none"
passed side c3
check "a commit that is not before HEAD is passed over" c3 "$newest"
echo 0123456789012345678901234567890123456789 >"$GH_PASSED"
check "a commit that the clone does not have" fail "$none"
passed c6 c5 c3
check "a rerun: HEAD and a newer commit passed" c3 "$newest"
passed c6 c5
check "only HEAD and a newer commit passed" fail "$none"
passed c1
check "HEAD's schema is past what the commit reads" c4 "reads state schemas up to 2 and HEAD writes 3"
BEFORE=0123456789012345678901234567890123456789 check "main was force-pushed, and the clone lacks main before it" fail "is not in the clone"
BEFORE=$(g rev-parse side) check "main was force-pushed, and main before it left main" fail "is not a commit before HEAD"
BEFORE=$(g rev-parse c5) check "main before the push is HEAD" fail "is not a commit before HEAD"
passed c2
GH_FAIL=1 check "the runs are listed at the second try" c2 "$newest"
GH_FAIL=2 check "the runs cannot be listed" fail "cannot be listed"

sed -i 's/^const TargetSchema/const Target/' "$repo/internal/state/schema.go"
check "HEAD's schema.go names no schema that writes finds" fail "no state schema"
g checkout -q -- internal

floor "$(g rev-parse c3)"
passed c2
check "a commit before floor is passed over" c4 "from floor"
passed c4 c2
check "a commit after floor is taken" c4 "$newest"
passed c3
check "floor itself is taken" c3 "$newest"
floor "$(g rev-parse side)"
check "floor is not before HEAD" fail "is not a commit before HEAD"
floor 0123456789
check "floor is no commit" fail "is not a commit before HEAD"
floor ""

BEFORE=
passed c5 c3
check "nightly, no release" c3 "$newest"
passed
check "nightly, no release and no run passed" fail "$none"
passed c1
check "nightly, no release and a schema that the commit does not read" c4 "HEAD^1, since"
g tag v0.1.0 c1
g tag v0.9.0 c2
g tag v0.10.0 c3
g tag v0.11.0-rc.1 c4
g tag v0.12.0 c5
passed c4
check "nightly, the newest release before HEAD" c3 "the newest release, v0.10.0"

# HEAD is c7 from here, after a commit whose schema.go names no schema that
# reads finds and one without the file.
BEFORE=$(g rev-parse c4)
sed -i 's/^var SupportedSchemas/var Supported/' "$repo/internal/state/schema.go"
g commit -q -a -m unread
g tag unread
g rm -q internal/state/schema.go
g commit -q -m gone
g tag gone
mkdir -p "$repo/internal/state"
commit c7 3
passed unread c4
check "the commit's schema.go names no schema that reads finds" fail "no state schema that $(g rev-parse unread) reads"
passed gone c4
check "the commit has no schema.go" fail "no state schema that $(g rev-parse gone) reads"

if ((fails)); then
  echo "upgrade-base_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "upgrade-base_test: $passes checks passed"
