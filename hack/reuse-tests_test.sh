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

# Usage: hack/reuse-tests_test.sh
#
# Checks hack/reuse-tests.sh in a small module: a second run reuses the
# result of a package that starts no process and runs the others again, so a
# script that changed fails its test.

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

# A caller's -count=1 would turn the reuse off.
export GOENV=off GOFLAGS='' GOWORK=off
cd "$tmp"
git init -q
mkdir pure script helper through external importer tagged none
echo 'module example.invalid/m' >go.mod
echo 'exit 0' >x.sh
# write DIR PACKAGE IMPORT BODY: a test in DIR.
write() {
  printf 'package %s\n\nimport (\n\t"testing"\n\t"%s"\n)\n\nfunc TestX(t *testing.T) {\n\t%s\n}\n' "$2" "$3" "$4" >"$1/x_test.go"
}
run='if err := exec.Command("sh", "../x.sh").Run(); err != nil { t.Fatal(err) }'
write pure pure strings 'strings.ToLower("")'
write script script os/exec "$run"
echo 'package external' >external/x.go
write external external_test os/exec "$run"
printf 'package helper\n\nimport "os/exec"\n\nfunc Run() error { return exec.Command("sh", "../x.sh").Run() }\n' >helper/x.go
write through through example.invalid/m/helper 'if err := helper.Run(); err != nil { t.Fatal(err) }'
echo 'package none' >none/x.go
printf '//go:build tagged && race\n\n' | cat - script/x_test.go >pure/tagged_test.go
sed -i 's/^package script/package pure/; s/TestX/TestTagged/' pure/tagged_test.go
{ printf '//go:build tagged\n\n'; sed 's/^package pure/package tagged/' pure/x_test.go; } >tagged/x_test.go
# go/importer runs go list.
write importer importer go/importer 'if _, err := importer.Default().Import("errors"); err != nil { t.Fatal(err) }'
git add .

# results ARG...: "PACKAGE STATE" for each package that has tests.
results() {
  "$hack/reuse-tests.sh" test -race "$@" ./... 2>&1 |
    awk '$1 == "ok" || $1 == "FAIL" && NF > 1 { sub(/.*\//, "", $2); print $2, $1 == "ok" ? ($3 == "(cached)" ? "reused" : "ran") : "failed" }' | sort | xargs
}

# again ARG...: sets got to the results of a second run. It starts over if
# another job ran go clean -testcache on the same cache meanwhile.
expire=$(go env GOCACHE)/testexpire.txt
again() {
  local before=-
  until [[ $before == "$(cat "$expire" 2>/dev/null)" ]]; do
    before=$(cat "$expire" 2>/dev/null || true)
    results "$@" >/dev/null || true
    got=$(results "$@" || true)
  done
}

again
[[ $got == "external ran importer ran pure reused script ran through ran" ]] || fail "second run: $got"
again -tags tagged
[[ $got == "external ran importer ran pure ran script ran tagged reused through ran" ]] || fail "with a tag that adds a process to pure: $got"
echo 'exit 1' >x.sh
again
[[ $got == "external failed importer ran pure reused script failed through failed" ]] || fail "changed script: $got"
if "$hack/reuse-tests.sh" test -race ./... >/dev/null 2>&1; then fail "changed script: exit 0"; fi
echo 'exit 0' >x.sh

sed -i 's/strings.ToLower("")/t.Fatal(strings.ToLower(""))/' pure/x_test.go
if "$hack/reuse-tests.sh" test -race ./... >/dev/null 2>&1; then fail "a failed test in pure: exit 0"; fi
printf 'package none\n\nimport "os"\n\nvar start = os.StartProcess\n' >none/x.go
if out=$("$hack/reuse-tests.sh" test -race ./script 2>&1) || [[ $out != *none/x.go* ]]; then
  fail "os.StartProcess: not refused: $out"
fi

if ((fails)); then
  exit 1
fi
echo "reuse-tests_test: all checks passed"
