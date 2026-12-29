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

# Usage: hack/ci-deps_test.sh
#
# Runs hack/ci-deps.sh into a temporary directory and checks that -check
# passes on what it wrote and fails on a list with a line missing or added.
# Set VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script=$hack/ci-deps.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# shellcheck source=hack/lib/selftest.sh
source "$hack/lib/selftest.sh"

run() { # ARGS...
  rc=0
  "$script" "$@" >"$tmp/out" 2>"$tmp/err" || rc=$?
}
# detail: what check prints under a fail.
detail() { echo "rc=$rc"; cat "$tmp/err"; }
has_err() { grep -qF "$1" "$tmp/err"; }
listed() { grep -qx "$1" "$tmp/d/$2.txt"; }

mkdir "$tmp/d"
run "$tmp/d" g0a
check "write: exit 0" [ "$rc" -eq 0 ]
check "kind lists the G1 test" listed test/e2e/g1 kind
check "kind lists the node's command" listed cmd/dra-voip-node kind
check "kind does not list the G3 cases" bash -c "! grep -q '^test/e2e/g3' '$tmp/d/kind.txt'"
check "media lists a package kamailiocfg imports" listed internal/binrpc media
check "media lists the API server's tests" listed test/admission media
check "smoke lists the smoke test" listed test/media/g0a/cli smoke
check "rollback lists the journal the gate writes" listed internal/journal rollback
check "rollback lists a package kamailiocfg imports" listed internal/binrpc rollback
run -check "$tmp/d" g0a
check "check passes on what it wrote" [ "$rc" -eq 0 ]

sed -i '/^internal\/binrpc$/d' "$tmp/d/media.txt"
before=$(sha256sum "$tmp"/d/*)
run -check "$tmp/d" g0a
check "line missing: check fails" [ "$rc" -eq 1 ]
check "line missing: names the list" has_err "media.txt is out of date"
check "line missing: check writes nothing" [ "$(sha256sum "$tmp"/d/*)" == "$before" ]

run "$tmp/d" g0a
echo internal/extra >>"$tmp/d/kind.txt"
run -check "$tmp/d" g0a
check "line added: check fails" [ "$rc" -eq 1 ]
check "line added: names the list" has_err "kind.txt is out of date"

run
check "no DIR: usage" [ "$rc" -eq 2 ]

echo "${0##*/}: $passes passed, $fails failed"
((fails == 0))
