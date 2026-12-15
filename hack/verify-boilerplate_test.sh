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

# Usage: hack/verify-boilerplate_test.sh
#
# Runs hack/verify-boilerplate.sh against throwaway repositories. Set VERBOSE=1
# to print passing checks too.

set -o errexit -o nounset -o pipefail

# Keep throwaway repositories out of the caller's (git rebase --exec).
vars=$(git rev-parse --local-env-vars)
mapfile -t git_local <<<"$vars"
unset "${git_local[@]}"

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script=$hack/verify-boilerplate.sh
gohdr=$hack/boilerplate/boilerplate.go.txt
shhdr=$hack/boilerplate/boilerplate.sh.txt
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0

# run DIR [VAR=VALUE]...: runs the script in DIR and sets rc and err.
run() {
  rc=0
  (cd "$1" && env "${@:2}" "$script") >/dev/null 2>"$tmp/err" || rc=$?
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
listed() { grep -qxF "  $1" <<<"$err"; }
not_listed() { ! grep -qF "$1" <<<"$err"; }
count_listed() { [[ $(grep -c '^  ' <<<"$err" || true) == "$1" ]]; }

repo=$tmp/repo
mkdir -p "$repo"
cd "$repo"
git init -q
git config core.hooksPath /dev/null
git config user.name Test
git config user.email test@example.com

# Correct headers, tracked and untracked.
mkdir -p c images/pjsua config/kamailio sub tagged
{ cat "$gohdr"; printf '\npackage good\n'; } >good.go
{ printf '//go:build upstream\n\n'; cat "$gohdr"; printf '\npackage tagged\n'; } >tagged/tagged.go
{ cat "$gohdr"; printf '\nint x;\n'; } >c/x.c
{ cat "$gohdr"; printf '\n#define X 1\n'; } >c/x.h
{ printf '#!/usr/bin/env bash\n\n'; cat "$shhdr"; printf '\necho ok\n'; } >good.sh
{ cat "$shhdr"; printf '\nall:\n'; } >Makefile
{ cat "$shhdr"; printf '\nFROM scratch\n'; } >images/pjsua/Containerfile
{ printf '#!KAMAILIO\n'; cat "$shhdr"; printf '\nloadmodule "tm.so"\n'; } >config/kamailio/g0.cfg
{ cat "$shhdr"; printf '\nall:\n'; } >sub/Makefile
echo "no header needed" >notes.txt
git add good.go c Makefile notes.txt

run "$repo"
check "all good: exit 0" [ "$rc" -eq 0 ]
check "all good: stderr empty" [ -z "$err" ]

# bash 5.2 can return -1 from a wait for a process substitution that exited 0.
run "$repo" 'BASH_FUNC_wait%%=() { return 255; }'
check "a wait that loses a status: exit 0" [ "$rc" -eq 0 ]

printf 'package missing\n' >missing.go
run "$repo"
check "untracked .go without header: exit 1" [ "$rc" -eq 1 ]
check "untracked .go without header: lists missing.go" listed missing.go
check "untracked .go without header: only one file listed" count_listed 1
rm missing.go

echo "/ignored.go" >.gitignore
printf 'package ignored\n' >ignored.go
run "$repo"
check "ignored .go: exit 0" [ "$rc" -eq 0 ]
check "ignored .go: not listed" not_listed ignored.go
rm ignored.go .gitignore

{ printf '#!/usr/bin/env bash\n'; sed 's/Copyright The/Copyright 2026 The/' "$shhdr"; } >bad.sh
git add bad.sh
{ cat "$shhdr"; printf '\nint y;\n'; } >c/hash.c
mkdir -p sub2 && printf 'all:\n' >sub2/Makefile
mkdir -p images/rtpengine && printf 'FROM scratch\n' >images/rtpengine/Containerfile
mkdir -p config/other && { printf 'debug=2\n'; cat "$shhdr"; } >config/other/x.cfg
head -n 5 "$gohdr" >short.go
printf '//go:build upstream\n\npackage nohdr\n' >buildnohdr.go
{ printf '//go:build upstream\n'; cat "$gohdr"; printf '\npackage noblank\n'; } >buildnoblank.go
{ printf '//go:build upstream\n\n\n'; cat "$gohdr"; printf '\npackage twoblank\n'; } >buildtwoblank.go
{ printf '//go:build upstream\n\n//go:build other\n\n'; cat "$gohdr"; } >twobuild.go
{ printf '//go:build upstream\n\n'; cat "$shhdr"; printf '\necho x\n'; } >buildline.sh
{ printf '//go:build upstream\n\n'; cat "$gohdr"; printf '\nint z;\n'; } >c/build.c
{ printf '#!/usr/bin/env go\n'; cat "$gohdr"; printf '\npackage shebang\n'; } >shebang.go
run "$repo"
check "bad files: exit 1" [ "$rc" -eq 1 ]
bad=(bad.sh c/hash.c sub2/Makefile images/rtpengine/Containerfile config/other/x.cfg short.go
  buildnohdr.go buildnoblank.go buildtwoblank.go twobuild.go buildline.sh c/build.c shebang.go)
for f in "${bad[@]}"; do
  check "bad files: lists $f" listed "$f"
done
check "bad files: lists exactly ${#bad[@]}" count_listed "${#bad[@]}"
check "bad files: good files not listed" not_listed good.go
check "bad files: tagged good file not listed" not_listed tagged/tagged.go
git rm -q --cached bad.sh
rm -rf "${bad[@]}" sub2 images/rtpengine config/other

git commit -q -m base
rm good.go
run "$repo"
check "deleted tracked file: exit 0" [ "$rc" -eq 0 ]
git checkout -q -- good.go

printf 'package missing\n' >missing.go
run "$repo/sub"
check "from subdirectory: exit 1" [ "$rc" -eq 1 ]
check "from subdirectory: lists missing.go" listed missing.go
rm missing.go

# Outside a repository the script fails without listing the file, which is
# why every failing case above also checks the file name.
plain=$tmp/plain
mkdir -p "$plain"
printf 'package missing\n' >"$plain/missing.go"
GIT_CEILING_DIRECTORIES=$tmp run "$plain"
check "not a repo: exit non-zero" [ "$rc" -ne 0 ]
check "not a repo: missing.go not listed" not_listed missing.go

if ((fails)); then
  echo "verify-boilerplate_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "verify-boilerplate_test: $passes checks passed"
