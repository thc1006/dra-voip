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
    if declare -F detail >/dev/null; then detail | sed 's/^/    /'; fi
  fi
}

# fail MESSAGE... prints "FAIL: MESSAGE" to stderr and counts a fail.
fail() {
  echo "FAIL: $*" >&2
  fails=$((fails + 1))
}
