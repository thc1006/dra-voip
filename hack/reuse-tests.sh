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

# Usage: hack/reuse-tests.sh test [-race] [-v] [-tags X] [-run X] [-skip X] PACKAGE...
#
# Runs go test on the packages: with -count=1 on those whose tests can start a
# process, then on the others, whose results go test may reuse. go test records
# which files a test opens, but not what a process that the test starts opens,
# so it can report a script's old result after the script changed. Tests can
# start a process if their binary holds a package that imports os/exec.
# Starting one without os/exec is refused, except in internal/relay's
# demo_test.go: that package imports os/exec, so it always runs.

set -o errexit -o nounset -o pipefail

go=${GO:-go}
build=() flags=()
shift
while [[ $1 == -* ]]; do
  case $1 in
    -race) build+=("$1") ;;
    -tags) build+=("$1" "$2"); shift ;;
    -v) flags+=("$1") ;;
    -run | -skip) flags+=("$1" "$2"); shift ;;
    *) echo "reuse-tests.sh: $1: not a flag of this script" >&2; exit 2 ;;
  esac
  shift
done

other=$(git grep --untracked -lE '\b(StartProcess|ForkExec|(syscall|unix)\.Exec)\b' -- '*.go' ':!internal/relay/demo_test.go') || (($? == 1))
if [[ $other ]]; then
  echo "reuse-tests.sh: these start a process without os/exec: $other" >&2
  exit 1
fi

# "exec Q" for each package Q that imports os/exec, and "holds P.test Q" for
# each package Q in the test binary of P. Every test binary holds
# internal/fuzz, which starts a process only with -fuzz.
# shellcheck disable=SC2016 # go list's template
list=$("$go" list "${build[@]}" -test -deps -f '
  {{- $p := .ImportPath}}
  {{- if ne $p "internal/fuzz"}}{{range .Imports}}{{if eq . "os/exec"}}{{printf "exec\t%s\n" $p}}{{end}}{{end}}{{end}}
  {{- if eq .Name "main"}}{{range .Deps}}{{printf "holds\t%s\t%s\n" $p .}}{{end}}{{end}}' "$@")
fresh=$(awk -F '\t' '
  $1 == "exec" { starts[$2] = 1 }
  $1 == "holds" && $2 ~ /\.test$/ { test[NR] = $2; holds[NR] = $3 }
  END {
    for (i in test) if (holds[i] in starts) { sub(/\.test$/, "", test[i]); print test[i] }
  }' <<<"$list" | sort -u)
all=$("$go" list "${build[@]}" "$@" | sort)
reused=$(comm -23 <(echo "$all") - <<<"$fresh")

rc=0
# shellcheck disable=SC2086 # one word per package
if [[ $fresh ]]; then "$go" test -count=1 "${build[@]}" "${flags[@]}" $fresh || rc=$?; fi
# shellcheck disable=SC2086
if [[ $reused ]]; then "$go" test "${build[@]}" "${flags[@]}" $reused || rc=$?; fi
exit "$rc"
