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

# Usage: hack/fresh-tmp_test.sh
#
# Checks hack/fresh-tmp.sh: a command's own exit status passes through, a
# file or directory left behind fails it and is named, and nothing stays.

# The scripts are expanded by the sh that fresh-tmp.sh runs.
# shellcheck disable=SC2016
set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'chmod -R u+rwx "$tmp"; rm -rf "$tmp"' EXIT
fails=0

# want NAME STATUS STDERR SCRIPT: runs SCRIPT under fresh-tmp.sh with TMPDIR
# set to an empty directory and wants STATUS, STDERR in its output and
# nothing left in that directory.
want() {
  local rc=0 out
  rm -rf "$tmp/outer" && mkdir "$tmp/outer"
  out=$(TMPDIR=$tmp/outer "$hack/fresh-tmp.sh" sh -c "$4" sh "$tmp/name" 2>&1) || rc=$?
  if [[ $rc != "$2" || $out != *"$3"* || -n $(ls -A "$tmp/outer") ]]; then
    echo "FAIL: $1: exit $rc, want $2; output: $out; left: $(ls -A "$tmp/outer")" >&2
    fails=$((fails + 1))
  fi
}

want clean 0 '' '[ -z "$(ls -A "$TMPDIR")" ] && [ "$GOTMPDIR" = "$TMPDIR" ] && echo "$TMPDIR" > "$1"'
want status 3 '' 'exit 3'
want file 1 './TestA1/f' 'mkdir "$GOTMPDIR/TestA1" && touch "$GOTMPDIR/TestA1/f"'
want "file and status" 3 './x' 'touch "$TMPDIR/x"; exit 3'
want unwritable 1 './ro' 'mkdir -p "$TMPDIR/ro/d" && chmod 0 "$TMPDIR/ro"'
want "unreadable and status" 3 './ro' 'mkdir -p "$TMPDIR/ro/d" && chmod 0 "$TMPDIR/ro"; exit 3'
want dotfile 1 './.x' 'touch "$TMPDIR/.x"'
want "private mode" 0 '' '[ "$(ls -ld "$TMPDIR" | cut -c 1-10)" = drwx------ ]'
want "same name" 0 '' '[ "$GOTMPDIR" = "$(cat "$1")" ]'
want "short name" 0 '' 'n=${GOTMPDIR##*/} && [ "${#n}" -le 8 ]'
# A killed run leaves its directory; the next one starts empty all the same.
rm -rf "$tmp/outer" && mkdir -p "$(cat "$tmp/name")/old"
if ! TMPDIR=$tmp/outer "$hack/fresh-tmp.sh" true || [[ -n $(ls -A "$tmp/outer") ]]; then
  echo "FAIL: the directory of a killed run is not cleared" >&2
  fails=$((fails + 1))
fi

if ((fails)); then
  exit 1
fi
echo "fresh-tmp_test: all checks passed"
