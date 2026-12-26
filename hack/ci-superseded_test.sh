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

# Usage: hack/ci-superseded_test.sh
#
# Runs hack/ci-superseded.sh against a fake gh on PATH that records its
# arguments and prints a fixture, for a pull request the one in GH_PULL. The
# real gh is never called. Set VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

# A gh function in the caller's environment would shadow the fake.
unset -f gh

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script=$hack/ci-superseded.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0

mkdir "$tmp/bin"
cat >"$tmp/bin/gh" <<'FAKE'
#!/usr/bin/env bash
{ printf '[%s]' "$@"; echo; } >>"$GH_ARGV"
if [[ ${GH_FAIL:-} == 1 ]]; then
  echo "fake gh: failed" >&2
  exit 1
fi
if [[ $2 == */pulls/* ]]; then
  jq -n --argjson stack "${GH_PULL:-null}" '{stack: $stack}' | jq -r "$4"
  exit
fi
cat "$GH_FIXTURE"
FAKE
chmod +x "$tmp/bin/gh"
export PATH="$tmp/bin:$PATH" GH_ARGV=$tmp/argv GH_FIXTURE=$tmp/runs.json
export GH_TOKEN=token GITHUB_EVENT_NAME=pull_request GITHUB_REPOSITORY=o/r GITHUB_HEAD_REF=b GITHUB_RUN_ID=20
export GITHUB_EVENT_PATH=$tmp/event.json GITHUB_STEP_SUMMARY=$tmp/summary
# The event's stack is from before the stack grew.
echo '{"action": "opened", "pull_request": {"number": 7, "stack": {"position": 2, "size": 2}}}' >"$GITHUB_EVENT_PATH"

# runs ID:SUITE:WORKFLOW:REPO[:PR,...]...: writes the fixture with these runs.
runs() {
  printf '%s\n' "$@" | jq -R -s '{workflow_runs: [split("\n")[] | select(. != "") | split(":") |
    {id: (.[0] | tonumber), check_suite_id: (.[1] | tonumber), workflow_id: (.[2] | tonumber),
     head_repository: {full_name: .[3]},
     pull_requests: [.[4] // "" | split(",")[] | select(. != "") | {number: tonumber}]}]}' >"$GH_FIXTURE"
}

# check NAME WANT [JOB]: runs the script and compares its output with WANT.
check() {
  local got
  : >"$GH_ARGV"
  : >"$GITHUB_STEP_SUMMARY"
  got=$("$script" ${3:+"$3"} 2>"$tmp/err") || got="exit $?"
  if [[ $got == "$2" ]]; then
    passes=$((passes + 1))
    if [[ ${VERBOSE:-} == 1 ]]; then echo "PASS $1"; fi
  else
    fails=$((fails + 1))
    echo "FAIL $1: got $got, want $2"
    sed 's/^/    /' "$tmp/err"
  fi
}

# args NAME WANT: compares the arguments of the last run's gh calls with WANT.
args() {
  local got
  got=$(cat "$GH_ARGV")
  if [[ $got == "$2" ]]; then
    passes=$((passes + 1))
  else
    fails=$((fails + 1))
    echo "FAIL $1: gh got ${got:-no call}, want ${2:-no call}"
  fi
}

runs 20:200:1:o/r
check "only this run" superseded=false
args "only this run" '[api][-X][GET][repos/o/r/actions/runs][-f][branch=b][-f][event=pull_request][-f][per_page=100]'
runs 21:201:1:o/r 20:200:1:o/r
check "a newer run for the same head" superseded=true
runs 30:300:1:o/r 20:200:1:o/r 10:100:1:o/r
check "a newer run and an older one" superseded=true
runs 20:200:1:o/r 10:100:1:o/r
check "only an older run" superseded=false
# Run IDs and check suite IDs need not grow together; the suite decides.
runs 19:201:1:o/r 20:200:1:o/r
check "a newer suite with a smaller run ID" superseded=true
runs 21:199:1:o/r 20:200:1:o/r
check "an older suite with a larger run ID" superseded=false
runs 21:201:2:o/r 20:200:1:o/r
check "a newer run of another workflow" superseded=false
runs 21:201:1:fork/r 20:200:1:o/r
check "a newer run of a fork's branch of the same name" superseded=false
# A branch may be the head of several pull requests.
runs 21:201:1:o/r:1 20:200:1:o/r:1
check "a newer run of the same pull request" superseded=true
runs 21:201:1:o/r:2 20:200:1:o/r:1
check "a newer run of another pull request" superseded=false
runs 21:201:1:o/r 20:200:1:o/r:1
check "a newer run that lists no pull request" superseded=true
runs 21:201:1:o/r:2 20:200:1:o/r
check "this run lists no pull request" superseded=true
runs 21:201:1:o/r:1,2 20:200:1:o/r:1
check "a newer run that lists several pull requests" superseded=true
runs 21:201:1:o/r:2 20:200:1:o/r:1,2
check "this run lists several pull requests" superseded=true
runs 21:201:1:o/r
check "this run not listed" superseded=false
runs 21:201:1:o/r 20:200:1:o/r
GH_FAIL=1 check "gh fails" superseded=false
GH_TOKEN='' check "no token" superseded=false
args "no token" ''
GITHUB_EVENT_NAME=push check "a push" superseded=false
args "a push" ''

# summary NAME WANT: compares the job summary of the last run with WANT.
summary() {
  local got
  got=$(cat "$GITHUB_STEP_SUMMARY")
  if [[ $got == "$2" ]]; then
    passes=$((passes + 1))
  else
    fails=$((fails + 1))
    echo "FAIL $1: the summary says ${got:-nothing}, want ${2:-nothing}"
  fi
}

runs 20:200:1:o/r
below='{"position": 2, "size": 5}' top='{"position": 5, "size": 5}'
GH_PULL=$below check "a layer now below the top" superseded=true unit
summary "a layer now below the top" "- unit: not run, layer 2 of a stack of 5; the top layer's run does it"
GH_PULL=$below check "the same without a job" superseded=false
summary "the same without a job" ''
GH_PULL=$top check "the top of a stack" superseded=false unit
summary "the top of a stack" ''
check "no stack" superseded=false unit
GH_PULL='"broken"' check "a stack that cannot be read" superseded=false unit
runs 21:201:1:o/r 20:200:1:o/r
GH_PULL=$top check "a newer run, with a job" superseded=true unit
summary "a newer run, with a job" "- unit: not run, a newer run of the pull request replaces this one"

echo "${0##*/}: $passes passed, $fails failed"
((fails == 0))
