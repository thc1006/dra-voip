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

# Usage: hack/ci-stack.sh
#
# Prints "POSITION SIZE BASE" of the pull request's stack, BASE being the
# commit the stack starts from when GitHub gives it, or nothing when the
# pull request is in no stack or the script cannot tell. The stack comes
# from the event, else from the pull request: a layer opened before its
# stack was linked has none in its event. A rerun gets the event of the
# first run, so it always asks GitHub. With CI_STACK_NOW=1 the script asks
# GitHub once for the stack as it is now. A pull request on another
# branch than DEFAULT_BRANCH is asked about CI_STACK_TRIES times (default
# 12), CI_STACK_INTERVAL seconds apart (default 10), as its stack may be
# linked a few seconds after it opened. So is one on DEFAULT_BRANCH that
# was just opened (default 7), which may be a stack's first layer. Each
# call gets 10 s, and no call starts after CI_STACK_WAIT seconds (default
# 150), well inside the changes job's timeout.
#
# Reads GH_TOKEN, DEFAULT_BRANCH and the runner's GITHUB_EVENT_NAME,
# GITHUB_EVENT_PATH, GITHUB_REPOSITORY, GITHUB_BASE_REF and
# GITHUB_RUN_ATTEMPT.

set -o errexit -o nounset -o pipefail

if [[ ${GITHUB_EVENT_NAME:-} != pull_request ]]; then
  exit 0
fi
stack='.stack // empty | "\(.position) \(.size) \(.base.sha // "")"'
s=$(jq -r ".pull_request | $stack" "$GITHUB_EVENT_PATH")
if [[ -n $s && ${GITHUB_RUN_ATTEMPT:-1} == 1 && ${CI_STACK_NOW:-} != 1 ]]; then
  echo "$s"
  exit 0
fi
if [[ -z ${GH_TOKEN:-} ]]; then
  echo "${0##*/}: no GH_TOKEN; taking the pull request as in no stack" >&2
  exit 0
fi
n=$(jq -r .pull_request.number "$GITHUB_EVENT_PATH")
if [[ ${CI_STACK_NOW:-} == 1 ]]; then
  tries=1
elif [[ $GITHUB_BASE_REF != "$DEFAULT_BRANCH" ]]; then
  tries=${CI_STACK_TRIES:-12}
elif [[ $(jq -r .action "$GITHUB_EVENT_PATH") == opened ]]; then
  tries=${CI_STACK_TRIES:-7}
else
  tries=1
fi
end=$((SECONDS + ${CI_STACK_WAIT:-150}))
answered=false
for ((i = 1; i <= tries; i++)); do
  if s=$(timeout 10 gh api "repos/$GITHUB_REPOSITORY/pulls/$n" --jq "$stack"); then
    answered=true
    if [[ -n $s ]]; then
      echo "$s"
      exit 0
    fi
  fi
  if ((i == tries || SECONDS + ${CI_STACK_INTERVAL:-10} >= end)); then
    break
  fi
  sleep "${CI_STACK_INTERVAL:-10}"
done
if [[ $answered == true ]]; then
  echo "${0##*/}: pull request #$n is in no stack after $i tries" >&2
else
  echo "${0##*/}: cannot read the stack of pull request #$n from GitHub" >&2
fi
