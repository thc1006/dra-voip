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

# Usage: hack/pull-image_test.sh
#
# Runs hack/pull-image.sh with a stub runtime that fails a set number of
# times and a stub sleep, so it needs no registry and does not wait. Set
# VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 rc=0 err=

# The runtime logs its arguments and fails while $tmp/fail is not empty,
# taking one line off it each time; sleep logs its argument.
mkdir "$tmp/stub"
cat >"$tmp/stub/runtime" <<EOS
#!/usr/bin/env bash
echo "\$*" >>"$tmp/calls"
if [[ -s $tmp/fail ]]; then
  sed -i 1d "$tmp/fail"
  exit 1
fi
EOS
cat >"$tmp/stub/sleep" <<EOS
#!/usr/bin/env bash
echo "\$1" >>"$tmp/sleeps"
EOS
chmod +x "$tmp/stub/runtime" "$tmp/stub/sleep"

run() { # FAILURES
  rm -f "$tmp/calls" "$tmp/sleeps"
  touch "$tmp/calls" "$tmp/sleeps"
  : >"$tmp/fail"
  for ((i = 0; i < $1; i++)); do echo x >>"$tmp/fail"; done
  rc=0
  PATH=$tmp/stub:$PATH "$hack/pull-image.sh" runtime example.com/a/b@sha256:0 2>"$tmp/err" || rc=$?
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
    printf '%s\n' "$err" "calls:" "$(<"$tmp/calls")" "sleeps:" "$(<"$tmp/sleeps")" | sed 's/^/    /'
  fi
}
log() { # FILE LINES...
  [[ $(<"$tmp/$1") == "$(printf '%s\n' "${@:2}")" ]]
}

run 0
check "pulls the image once" log calls "pull example.com/a/b@sha256:0"
check "a pull that works does not wait" test "$rc" -eq 0 -a ! -s "$tmp/sleeps"
run 2
check "tries again after two failures" test "$rc" -eq 0 -a "$(wc -l <"$tmp/calls")" -eq 3
check "waits longer before each try" log sleeps 10 20
run 3
check "fails after three tries" test "$rc" -eq 1 -a "$(wc -l <"$tmp/calls")" -eq 3
check "does not wait after the last try" log sleeps 10 20
check "says that every try failed" grep -qF "three tries failed" <<<"$err"

echo "pull-image_test.sh: $passes passed, $fails failed"
((fails == 0))
