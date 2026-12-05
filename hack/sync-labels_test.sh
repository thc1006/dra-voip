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

# Usage: hack/sync-labels_test.sh
#
# Runs hack/sync-labels.sh against a fake gh on PATH. The fake records its
# arguments, answers "label list" from a fixture and fails on any other
# subcommand. Only the --apply case sets GH_ALLOW_WRITES, which makes the fake
# accept and record label create, edit and delete. The real gh is never called.
# Set VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

# A gh function in the caller's environment would shadow the fake.
unset -f gh

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script=$hack/sync-labels.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0

mkdir "$tmp/bin"
cat >"$tmp/bin/gh" <<'FAKE'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$GH_LOG"
{ printf '[%s]' "$@"; echo; } >>"$GH_ARGV"
if [[ $1 == label && $2 == list ]]; then
  if [[ ${GH_FAIL:-} == 1 ]]; then
    echo "fake gh: list failed" >&2
    exit 1
  fi
  cat "$GH_FIXTURE"
  exit 0
fi
if [[ ${GH_ALLOW_WRITES:-} == 1 && $1 == label && ( $2 == create || $2 == edit || $2 == delete ) ]]; then
  exit 0
fi
echo "fake gh: unexpected call: $*" >&2
exit 99
FAKE
chmod +x "$tmp/bin/gh"
export PATH="$tmp/bin:$PATH" GH_LOG="$tmp/gh.log" GH_ARGV="$tmp/gh.argv"

# The fake prints what --jq '.[] | .name, .color, .description' would: three lines per label.
cat >"$tmp/defaults" <<'EOF'
accessibility
f143ab
Barrier affecting people with disabilities
bug
d73a4a
Something isn't working
documentation
0075ca
Improvements or additions to documentation
duplicate
cfd3d7
This issue or pull request already exists
enhancement
a2eeef
New feature or request
good first issue
7057ff
Good for newcomers
help wanted
008672
Extra attention is needed
invalid
e4e669
This doesn't seem right
question
d876e3
Further information is requested
wontfix
ffffff
This will not be worked on
EOF

run() { # ARGS...
  : >"$GH_LOG"
  : >"$GH_ARGV"
  rc=0
  "$script" "$@" >"$tmp/out" 2>"$tmp/err" || rc=$?
  out=$(<"$tmp/out")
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
    printf 'stdout:\n%s\nstderr:\n%s\ngh calls:\n%s\n' "$out" "$err" "$(<"$GH_LOG")" | sed 's/^/    /'
  fi
}
has() { grep -qxF -- "$1" <<<"$out"; }
lacks() { ! grep -qxF -- "$1" <<<"$out"; }
only_reads() { ! grep -qv "^label list " "$GH_LOG"; }
no_gh() { [[ ! -s $GH_LOG ]]; }
rc_is() { [[ $rc == "$1" ]]; }
rc_nonzero() { [[ $rc != 0 ]]; }
no_prefix() { ! grep -q "^$1 " <<<"$out"; }

# 1. Dry run of the real file against GitHub's default labels.
export GH_FIXTURE=$tmp/defaults
run
check "dry run exits 0" rc_is 0
check "dry run calls gh label list only" only_reads
check "dry run reads the default repo" grep -q -- '--repo thc1006/dra-voip' "$GH_LOG"
check "creates kind/bug" has "create kind/bug"
check "creates kind/design" has "create kind/design"
check "creates needs-triage" has "create needs-triage"
check "creates blocked/upstream" has "create blocked/upstream"
check "creates area/media-test" has "create area/media-test"
check "updates help wanted" has "update help wanted"
check "help wanted color change shown" has "    color: 008672 to 006b75"
check "updates good first issue" has "update good first issue"
check "does not create a kept label" lacks "create help wanted"
check "deletes bug" has "delete bug"
check "deletes wontfix" has "delete wontfix"
check "deletes accessibility" has "delete accessibility"
check "keeps good first issue" lacks "delete good first issue"
check "summary counts" grep -qF "28 to create, 2 to update, 8 to delete" <<<"$out"
check "says nothing changed" grep -qiF "dry run" <<<"$out"

# 2. Matching labels need no action; a name that differs only in case is renamed.
cat >"$tmp/partial" <<'EOF'
kind/bug
E11D21
Categorizes issue or PR as related to a bug.
Kind/Flake
f7c6c7
Categorizes issue or PR as related to a flaky test.
EOF
GH_FIXTURE=$tmp/partial run --repo example/other
check "partial: exits 0" rc_is 0
check "partial: uses --repo" grep -q -- '--repo example/other' "$GH_LOG"
check "partial: matching label untouched" lacks "create kind/bug"
check "partial: matching label not updated" lacks "update kind/bug"
check "partial: case-only rename" has "update kind/flake"
check "partial: rename shown" has "    name: Kind/Flake to kind/flake"
check "partial: nothing deleted" no_prefix delete

# 3. Quoted scalars.
cat >"$tmp/quoted.yaml" <<'EOF'
labels:
  # comment
  - name: 'good first issue'
    color: 7057ff
    description: 'It''s "quoted" here.'
EOF
: >"$tmp/empty"
GH_FIXTURE=$tmp/empty run --file "$tmp/quoted.yaml"
check "quoted: exits 0" rc_is 0
check "quoted: name with spaces" has "create good first issue"
check "quoted: unescaped description" has "    description: It's \"quoted\" here."

# 4. Invalid files fail before any gh call.
bad() { # NAME CONTENT PATTERN
  printf '%s\n' "$2" >"$tmp/bad.yaml"
  GH_FIXTURE=$tmp/empty run --file "$tmp/bad.yaml"
  check "invalid $1: exits 1" rc_is 1
  check "invalid $1: no gh call" no_gh
  check "invalid $1: message" grep -qiF -- "$3" <<<"$err"
}
bad color $'labels:\n  - name: a\n    color: e11d2\n    description: x' "color"
bad duplicate $'labels:\n  - name: a/b\n    color: e11d21\n    description: x\n  - name: A/B\n    color: e11d21\n    description: y' "duplicate"
bad long "labels:"$'\n'"  - name: a"$'\n'"    color: e11d21"$'\n'"    description: $(printf 'x%.0s' {1..101})" "100"
bad missing $'labels:\n  - name: a\n    color: e11d21' "description"
bad syntax $'labels:\n  - name: a\n    colour e11d21\n    description: x' "line 3"
bad key $'labels:\n  - name: a\n    colour: e11d21\n    description: x' "colour"
bad plain-comment $'labels:\n  - name: a\n    color: e11d21\n    description: x #y' "quote"
bad empty $'labels:' "no labels"
bad dash-name $'labels:\n  - name: -x\n    color: e11d21\n    description: x' "must not start with"
bad dash-quoted $'labels:\n  - name: \'--repo\'\n    color: e11d21\n    description: x' "must not start with"

# 5. Usage.
run --bogus
check "unknown flag exits 2" rc_is 2
check "usage names --apply" grep -qF -- "--apply" <<<"$err"
check "usage asks for owner approval" grep -qiF "owner" <<<"$err"
check "unknown flag: no gh call" no_gh
run --help
check "--help exits 0" rc_is 0
check "--help names --apply" grep -qF -- "--apply" <<<"$out"

# 6. A failed read stops the run.
GH_FIXTURE=$tmp/defaults GH_FAIL=1 run
check "gh failure exits non-zero" rc_nonzero
check "gh failure: no actions printed" no_prefix create

# 7. --apply passes names after "--" and the "=" forms for values that may look like flags.
cat >"$tmp/apply.yaml" <<'EOF'
labels:
  - name: kind/bug
    color: e11d21
    description: '--looks like a flag'
  - name: help wanted
    color: 006b75
    description: Extra attention is needed
EOF
cat >"$tmp/apply-cur" <<'EOF'
help wanted
008672
Extra attention is needed
-stray
ffffff
Not in the file
EOF
GH_ALLOW_WRITES=1 GH_FIXTURE=$tmp/apply-cur run --apply --repo example/other --file "$tmp/apply.yaml"
argv() { grep -qxF -- "$1" "$GH_ARGV"; }
only_gh_label() { ! grep -qv '^\[label\]\[\(list\|create\|edit\|delete\)\]' "$GH_ARGV"; }
check "apply: exits 0" rc_is 0
check "apply: says applied" grep -qF "applied to example/other: 1 to create, 1 to update, 1 to delete" <<<"$out"
check "apply: create argv" argv "[label][create][--repo][example/other][--color][e11d21][--description=--looks like a flag][--][kind/bug]"
check "apply: edit argv" argv "[label][edit][--repo][example/other][--name=help wanted][--color][006b75][--description=Extra attention is needed][--][help wanted]"
check "apply: delete argv" argv "[label][delete][--repo][example/other][--yes][--][-stray]"
check "apply: only label subcommands" only_gh_label

# 8. The last current label may have an empty description.
printf 'kind/bug\ne11d21\nCategorizes issue or PR as related to a bug.\nstray\nffffff\n\n' >"$tmp/last-empty"
cat >"$tmp/one.yaml" <<'EOF'
labels:
  - name: kind/bug
    color: e11d21
    description: Categorizes issue or PR as related to a bug.
EOF
GH_FIXTURE=$tmp/last-empty run --file "$tmp/one.yaml"
check "last empty: exits 0" rc_is 0
check "last empty: deletes it" has "delete stray"
check "last empty: summary" grep -qF "0 to create, 0 to update, 1 to delete" <<<"$out"

if ((fails)); then
  echo "sync-labels_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "sync-labels_test: $passes checks passed"
