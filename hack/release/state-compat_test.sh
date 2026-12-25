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

# Usage: hack/release/state-compat_test.sh
#
# Runs hack/release/state-compat.sh on a throwaway repository whose
# dra-voip-node exports a file as it is with exit status FAKE_EXPORT_RC, 0
# when unset, and answers state verify with FAKE_VERIFY and exit status
# FAKE_RC, or for the migrated copy with FAKE_MIGRATED and FAKE_MIGRATED_RC
# when set, and whose internal/state tests fail with FAKE_TEST_FAIL set or
# without the copied fixture, and leave a migrated copy. Needs no download.
# Set VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

# Keep throwaway repositories out of the caller's (git rebase --exec).
mapfile -t git_local < <(git rev-parse --local-env-vars)
wait "$!"
unset "${git_local[@]}"
unset GOFLAGS

script=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/state-compat.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 rc=0 err='' n=0
version=$(go env GOVERSION)
repo=$tmp/repo
fixture=internal/state/testdata/state

run() { # [VAR=VALUE]...
  rc=0
  out=$tmp/out$((n += 1))
  (cd "$repo" && env "$@" "$script" "$out") >/dev/null 2>"$tmp/err" || rc=$?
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
has() { grep -qF -- "$1" <<<"$err"; }
recorded() { grep -qF -- "$1" "$out/compat.md"; }
applicable() { [[ -f $out/applicable && $(<"$out/applicable") == "$1" ]]; }
# commit FILE CONTENT: writes FILE in the repository and commits it.
commit() {
  mkdir -p "$repo/$(dirname "$1")"
  printf '%s\n' "$2" >"$repo/$1"
  git -C "$repo" add "$1"
  git -C "$repo" -c user.name=T -c user.email=t@example.com commit -q -m "$1"
}
tag() { git -C "$repo" tag "$1"; }

git -c core.hooksPath=/dev/null init -q --object-format=sha256 "$repo"
commit go.mod "module example.com/compat

go ${version#go}"
commit cmd/dra-voip-node/main.go 'package main

import (
	"fmt"
	"os"
	"strconv"
)

func main() {
	a := os.Args[1:]
	switch {
	case len(a) == 4 && a[1] == "export":
		b, _ := os.ReadFile(a[2])
		_, _ = os.Stdout.Write(b)
		rc, _ := strconv.Atoi(os.Getenv("FAKE_EXPORT_RC"))
		os.Exit(rc)
	case len(a) == 5 && a[1] == "verify":
		verify, code := "FAKE_VERIFY", "FAKE_RC"
		if b, _ := os.ReadFile(a[2]); string(b) == "migrated" && os.Getenv("FAKE_MIGRATED") != "" {
			verify, code = "FAKE_MIGRATED", "FAKE_MIGRATED_RC"
		}
		fmt.Println(os.Getenv(verify))
		rc, _ := strconv.Atoi(os.Getenv(code))
		os.Exit(rc)
	default:
		os.Exit(2)
	}
}'
commit internal/state/fixture_test.go 'package state

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHeadFixture(t *testing.T) {}

func TestReleaseFixtures(t *testing.T) {
	if os.Getenv("FAKE_TEST_FAIL") != "" {
		t.Fatal("FAKE_TEST_FAIL")
	}
	release := os.Getenv("FAKE_RELEASE")
	if _, err := os.Stat(release); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(os.Getenv("DRAVOIP_MIGRATED_DIR"), filepath.Base(filepath.Dir(release)))
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "state.db"), []byte("migrated"), 0o600); err != nil {
		t.Fatal(err)
	}
}'
line='{"decoded":{"productUUID":"4c4c4544-0035-4810-8031-b4c04f4e3432"}}'
commit $fixture/HEAD/state.db "$line"
commit $fixture/HEAD/export.jsonl "$line"
commit $fixture/HEAD/SHA256SUMS sums
usable=(FAKE_VERIFY='{"verdict":0}' FAKE_RC=80)

run "${usable[@]}"
check "no release: exit 0" [ "$rc" -eq 0 ]
check "no release: not applicable" recorded "Not applicable"
check "no release: says it did not apply" applicable false
check "no release: this commit's binary" recorded "| this | this commit's dra-voip-node exports its own fixture | as stored |"
check "no release: this commit's binary is build-binary.sh's" \
  grep -qF "$(git -C "$repo" rev-parse HEAD)" "$out/current/dra-voip-node.json"

run "${usable[@]}" FAKE_EXPORT_RC=3
check "export fails after its output: exit 3" [ "$rc" -eq 3 ]
check "export fails after its output: nothing recorded" [ ! -e "$out/compat.md" ]

commit $fixture/HEAD/export.jsonl other
run "${usable[@]}"
check "this commit's other export: exit 1" [ "$rc" -eq 1 ]
check "this commit's other export: says so" has "this commit's dra-voip-node exports its fixture otherwise than stored"
commit $fixture/HEAD/export.jsonl "$line"

run "${usable[@]}" GIT_DIR="$tmp/missing"
check "git tag fails: fails" [ "$rc" -ne 0 ]
check "git tag fails: nothing recorded" [ ! -e "$out/compat.md" -a ! -e "$out/applicable" ]

tag v1.0.0
commit README after
tag v1.0.0-rc.1
run "${usable[@]}" FAKE_RELEASE=testdata/state/v1.0.0/state.db
check "usable: exit 0" [ "$rc" -eq 0 ]
check "usable: the release" recorded "v1.0.0 and this commit"
check "usable: this commit's binary" recorded "| this | this commit's dra-voip-node exports its own fixture | as stored |"
check "usable: old" recorded "| old | v1.0.0's dra-voip-node exports its own fixture | as stored |"
check "usable: downgrade" recorded "| downgrade | v1.0.0's dra-voip-node verifies the state.db this code writes | reads it as usable |"
check "usable: downgrade of the migrated copy" recorded "| downgrade | v1.0.0's dra-voip-node verifies the state.db this code migrated from its fixture | reads it as usable |"
check "usable: binary record" recorded "commit $(git -C "$repo" rev-parse v1.0.0)"
check "usable: fixture copied" cmp -s "$repo/$fixture/HEAD/state.db" "$repo/$fixture/v1.0.0/state.db"
check "usable: says it applied" applicable true

run FAKE_VERIFY='{"verdict":2,"evidence":"schema 3, this binary reads [1 2]"}' FAKE_RC=82 FAKE_RELEASE=testdata/state/v1.0.0/state.db
check "newer schema: exit 0" [ "$rc" -eq 0 ]
check "newer schema: refused" recorded "| refuses it: schema 3, this binary reads [1 2] |"

run FAKE_VERIFY='{"verdict":1,"evidence":"crc32c mismatch"}' FAKE_RC=81 FAKE_RELEASE=testdata/state/v1.0.0/state.db
check "corrupt: exit 1" [ "$rc" -eq 1 ]
check "corrupt: says so" has "verifies this code's state.db with exit status 81"
check "corrupt: does not say it applied" [ ! -e "$out/applicable" ]

run "${usable[@]}" FAKE_MIGRATED='{"verdict":2,"evidence":"schema 3, this binary reads [1 2]"}' FAKE_MIGRATED_RC=82 FAKE_RELEASE=testdata/state/v1.0.0/state.db
check "migrated to a newer schema: exit 0" [ "$rc" -eq 0 ]
check "migrated to a newer schema: written is usable" recorded "this code writes | reads it as usable |"
check "migrated to a newer schema: refused" recorded "migrated from its fixture | refuses it: schema 3, this binary reads [1 2] |"

run "${usable[@]}" FAKE_MIGRATED='{"verdict":2,"evidence":"unknown field"}' FAKE_MIGRATED_RC=82 FAKE_RELEASE=testdata/state/v1.0.0/state.db
check "migrated copy unreadable: exit 1" [ "$rc" -eq 1 ]
check "migrated copy unreadable: says so" has "verifies the state.db this code migrated from its fixture with exit status 82"

run "${usable[@]}" FAKE_TEST_FAIL=1
check "upgrade fails: exit 1" [ "$rc" -eq 1 ]
check "upgrade fails: the test's" has "FAKE_TEST_FAIL"

echo changed >"$repo/$fixture/v1.0.0/export.jsonl"
run "${usable[@]}" FAKE_RELEASE=testdata/state/v1.0.0/state.db
check "copy differs: exit 1" [ "$rc" -eq 1 ]
check "copy differs: says so" has "$fixture/v1.0.0 differs from the fixture of the tag"
rm -r "${repo:?}/$fixture/v1.0.0"

tag v1.1.0
run "${usable[@]}" FAKE_RELEASE=testdata/state/v1.0.0/state.db
check "release at HEAD: exit 0" [ "$rc" -eq 0 ]
check "release at HEAD: the one before" recorded "v1.0.0 and this commit"

commit $fixture/HEAD/export.jsonl other
tag v1.2.0
commit $fixture/HEAD/export.jsonl "$line"
run "${usable[@]}" FAKE_RELEASE=testdata/state/v1.2.0/state.db
check "other export: exit 1" [ "$rc" -eq 1 ]
check "other export: says so" has "v1.2.0's dra-voip-node exports its fixture otherwise than stored"

git -C "$repo" rm -q $fixture/HEAD/SHA256SUMS
git -C "$repo" -c user.name=T -c user.email=t@example.com commit -q -m rm
tag v1.3.0
commit README last
run "${usable[@]}"
check "no fixture: exit 1" [ "$rc" -eq 1 ]
check "no fixture: says so" has "v1.3.0 has no $fixture/HEAD/SHA256SUMS"

# A commit or a release that does not build fails the script. Both fixtures
# would pass with the binary of the one that builds, so a fallback to it
# fails the test.
commit $fixture/HEAD/SHA256SUMS sums
tag v1.3.1
main=$(<"$repo/cmd/dra-voip-node/main.go")
commit cmd/dra-voip-node/main.go 'package main'
run "${usable[@]}" FAKE_RELEASE=testdata/state/v1.3.1/state.db
check "this commit does not build: fails" [ "$rc" -ne 0 ]
check "this commit does not build: go's error" has "function main is undeclared"
tag v1.4.0
commit cmd/dra-voip-node/main.go "$main"
run "${usable[@]}" FAKE_RELEASE=testdata/state/v1.4.0/state.db
check "the release does not build: fails" [ "$rc" -ne 0 ]
check "the release does not build: go's error" has "function main is undeclared"

if ((fails)); then
  echo "state-compat_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "state-compat_test: $passes checks passed"
