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

# Helpers for the shell self tests (*_test.sh) that source this file.
# A test reads the counts passes and fails at its end.

fails=0 passes=0

# check NAME COMMAND... counts a pass if COMMAND succeeds, else a fail. A
# fail prints "FAIL NAME" and, indented, what the test's detail function
# prints, if it has one. VERBOSE=1 prints the passes too.
check() {
  local name=$1
  shift
  if "$@"; then
    passes=$((passes + 1))
    if [[ ${VERBOSE:-} == 1 ]]; then echo "PASS $name"; fi
  else
    fails=$((fails + 1))
    echo "FAIL $name"
    if declare -F detail >/dev/null; then detail | sed 's/^/    /' || true; fi
  fi
}

# fail MESSAGE... prints "FAIL: MESSAGE" to stderr and counts a fail.
fail() {
  echo "FAIL: $*" >&2
  fails=$((fails + 1))
}

# not_alive PID: PID is not empty and its process ended. A zombie counts as
# ended: init can take seconds to collect an orphan on a busy host.
not_alive() { [[ -n $1 && $(ps -o stat= -p "$1") != [!Z]* ]]; }

# fake DIR NAME BODY writes the command DIR/NAME, which logs its arguments
# to $FAKE_LOG/<base name of NAME> and, after that name, to $FAKE_LOG/all,
# then runs BODY.
# shellcheck disable=SC2016 # expanded when the fake runs
fake() {
  printf '#!/usr/bin/env bash\necho "$*" >>"$FAKE_LOG/%s"\necho "%s $*" >>"$FAKE_LOG/all"\n%s\n' \
    "${2##*/}" "${2##*/}" "$3" >"$1/$2"
  chmod +x "$1/$2"
}

# logged NAME TEXT: the fake NAME was called with TEXT in its arguments.
logged() { grep -qF -- "$2" "$FAKE_LOG/$1" 2>/dev/null; }

# before A B: the first fake call with A came before the first with B.
before() {
  local a b
  a=$(grep -nF -- "$1" "$FAKE_LOG/all" | head -n 1 | cut -d: -f1)
  b=$(grep -nF -- "$2" "$FAKE_LOG/all" | head -n 1 | cut -d: -f1)
  [[ -n $a && -n $b ]] && ((a < b))
}

# needs WHAT COMMAND...: where COMMAND fails, the test says that WHAT is
# missing and ends. That is a failure only on GitHub's own runners.
needs() {
  if "${@:2}" >/dev/null 2>&1; then return; fi
  echo "${0##*/}: no $1, nothing is checked" >&2
  [[ ${RUNNER_ENVIRONMENT:-} != github-hosted ]] || exit 1
  exit 0
}
