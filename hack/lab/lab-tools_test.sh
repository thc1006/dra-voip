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


# make lab-tools builds labctl and g0run static with the full SHA-256
# commit, the tools of G0b's injections and labcap static beside them,
# and puts probe and resp there too. Outside a git work tree, as in an
# export, there is no commit to check.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
cd "$root"
if ! head=$(git rev-parse --verify 'HEAD^{commit}' 2>/dev/null); then
  echo "lab-tools_test: not a git work tree, nothing to check"
  exit 0
fi
# shellcheck source=hack/lib/selftest.sh
source "$root/hack/lib/selftest.sh"

make --no-print-directory lab-tools >/dev/null
bin=_output/lab/bin
tools=(labctl g0run probe resp nftclock pidwatch ngquery injector resetprobe labcap)
for f in "${tools[@]}"; do
  [[ -x $bin/$f ]] || fail "$bin/$f is missing"
done
got=$("$bin/labctl" version | sed -n 's/^commit //p')
[[ $got == "$head" ]] || fail "labctl version commit $got, want $head"
[[ $got =~ ^[0-9a-f]{64}$ ]] || fail "commit $got is not 64 hex digits"
if command -v file >/dev/null; then
  for f in "${tools[@]}"; do
    file "$bin/$f" | grep -q 'statically linked' || fail "$bin/$f is not static: $(file "$bin/$f")"
  done
fi
if ! cmp -s hack/archive-suite.sh "$bin/archive-suite.sh" || [[ ! -x $bin/archive-suite.sh ]]; then
  fail "$bin/archive-suite.sh is not hack's"
fi
# A git whose status fails once: whether the tree is dirty is unknown.
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cat >"$tmp/git" <<SH
#!/bin/sh
[ "\$1" = status ] && mkdir "$tmp/failed" 2>/dev/null && exit 128
exec "$(command -v git)" "\$@"
SH
chmod +x "$tmp/git"
if PATH=$tmp:$PATH make --no-print-directory lab-tools >"$tmp/out" 2>&1 || ! grep -q 'git status failed' "$tmp/out"; then
  fail "git status fails: $(tail -n 3 "$tmp/out")"
fi
if ((fails)); then
  exit 1
fi
echo "lab-tools_test: passed"
