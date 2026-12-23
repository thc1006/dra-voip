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
  out=$(TMPDIR=$tmp/outer "$hack/fresh-tmp.sh" sh -c "$4" 2>&1) || rc=$?
  if [[ $rc != "$2" || $out != *"$3"* || -n $(ls -A "$tmp/outer") ]]; then
    echo "FAIL: $1: exit $rc, want $2; output: $out; left: $(ls -A "$tmp/outer")" >&2
    fails=$((fails + 1))
  fi
}

# name SCRIPT: prints the directory fresh-tmp.sh gives SCRIPT.
name() {
  TMPDIR=$tmp/outer "$hack/fresh-tmp.sh" sh -c "$1; echo \"\$TMPDIR\""
}

want clean 0 '' '[ -z "$(ls -A "$TMPDIR")" ] && [ "$GOTMPDIR" = "$TMPDIR" ]'
want status 3 '' 'exit 3'
want file 1 './TestA1/f' 'mkdir "$GOTMPDIR/TestA1" && touch "$GOTMPDIR/TestA1/f"'
want "file and status" 3 './x' 'touch "$TMPDIR/x"; exit 3'
want unwritable 1 './ro' 'mkdir -p "$TMPDIR/ro/d" && chmod 0 "$TMPDIR/ro"'
want "unreadable and status" 3 './ro' 'mkdir -p "$TMPDIR/ro/d" && chmod 0 "$TMPDIR/ro"; exit 3'
want dotfile 1 './.x' 'touch "$TMPDIR/.x"'
want "private mode" 0 '' '[ "$(ls -ld "$TMPDIR" | cut -c 1-10)" = drwx------ ]'
want "short name" 0 '' 'n=${GOTMPDIR##*/} && [ "${#n}" -le 8 ]'
# The same command gets the same directory, another command another one.
rm -rf "$tmp/outer" && mkdir "$tmp/outer"
if [[ $(name true) != "$(name true)" || $(name true) == "$(name false)" ]]; then
  echo "FAIL: names: $(name true) twice, $(name false) for another command" >&2
  fails=$((fails + 1))
fi
# Trees that share a TMPDIR, as checkouts on one runner do, get their own.
if [[ $(name true) == "$(cd "$tmp" && name true)" ]]; then
  echo "FAIL: names: $(name true) for the same command in two directories" >&2
  fails=$((fails + 1))
fi
# A killed run leaves its directory; the next one starts empty all the same.
mkdir -p "$(name true)/old"
if ! name true >/dev/null || [[ -n $(ls -A "$tmp/outer") ]]; then
  echo "FAIL: the directory of a killed run is not cleared" >&2
  fails=$((fails + 1))
fi
# Two commands at once in one tree: the second must not clear the first's
# directory while the first runs.
first='touch "$TMPDIR/a" "$1/a"; i=0
  until [ -e "$1/b" ] || [ $i = 100 ]; do sleep 0.1; i=$((i + 1)); done
  rm "$TMPDIR/a"'
TMPDIR=$tmp/outer "$hack/fresh-tmp.sh" sh -c "$first" sh "$tmp" &
pid=$!
for _ in {1..100}; do [[ -e $tmp/a ]] && break; sleep 0.1; done
rc=0
TMPDIR=$tmp/outer "$hack/fresh-tmp.sh" sh -c 'touch "$1/b"' sh "$tmp" || rc=$?
wait "$pid" || rc=$?
if ((rc)) || [[ -n $(ls -A "$tmp/outer") ]]; then
  echo "FAIL: two commands at once: exit $rc; left: $(ls -A "$tmp/outer")" >&2
  fails=$((fails + 1))
fi

if ((fails)); then
  exit 1
fi
echo "fresh-tmp_test: all checks passed"
