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

# Usage: hack/fresh-tmp.sh COMMAND...
#
# Runs COMMAND with TMPDIR and GOTMPDIR set to an empty directory, then
# lists what COMMAND left there and fails if it left anything. A test that
# keeps a file or a TempDir after it ended fails make test this way. The
# directory is named after the working directory and COMMAND, so that go
# test still reuses the results of tests that read TMPDIR and different
# commands can run at once; one run of a command at a time per tree.
# The name is short: a Unix socket's path in a TempDir has at most 107 bytes.

set -o errexit -o nounset -o pipefail

tmp=${TMPDIR:-/tmp}/ft$({ pwd; echo "$*"; } | cksum | cut -c 1-6)
clean() {
  if [ -e "$tmp" ]; then chmod -R u+rwx "$tmp" && rm -rf "$tmp"; fi
}
clean
mkdir -m 0700 "$tmp"
trap clean EXIT
rc=0
TMPDIR=$tmp GOTMPDIR=$tmp "$@" || rc=$?
if [ -n "$(ls -A "$tmp")" ]; then
  echo "fresh-tmp.sh: $* left these in its temporary directory:" >&2
  # A leftover it cannot read must not hide the command's own status.
  (cd "$tmp" && find . -mindepth 1 -maxdepth 2 | LC_ALL=C sort) >&2 || true
  if [ "$rc" -eq 0 ]; then rc=1; fi
fi
exit "$rc"
