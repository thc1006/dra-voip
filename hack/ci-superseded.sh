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

# Usage: hack/ci-superseded.sh [JOB]
#
# Prints superseded=true when a newer run of the same workflow exists for
# the pull request's head branch, and is not of another pull request on
# the same branch: a second run for the same head, as a
# stack's force-push starts for both head_ref_force_pushed and
# base_ref_force_pushed, or a run for a newer head. A merge counts only the
# newest check suite of each workflow, so this run's results no longer count.
# Prints superseded=false otherwise, and also when it cannot tell: outside a
# pull request, without GH_TOKEN, or when the query fails.
#
# With JOB, a job that only the top of a stack runs, it also prints
# superseded=true when the pull request is now below the top: a stack can
# be linked or grow after the changes job. The top's run does JOB on the
# changes of every layer. The job summary then says why JOB did not run.
#
# Reads GH_TOKEN and the runner's GITHUB_EVENT_NAME, GITHUB_REPOSITORY,
# GITHUB_HEAD_REF and GITHUB_RUN_ID, and with JOB what hack/ci-stack.sh
# reads and GITHUB_STEP_SUMMARY.

set -o errexit -o nounset -o pipefail

job=${1:-}

# newest REASON: prints the answer for a run it cannot tell about.
newest() {
  echo "${0##*/}: $1; taking this run as the newest" >&2
  echo superseded=false
  exit 0
}

# superseded REASON: prints the answer for a run that need not go on.
superseded() {
  if [[ -n $job ]]; then
    echo "::notice title=$job::not run: $1"
    echo "- $job: not run, $1" >>"$GITHUB_STEP_SUMMARY"
  fi >&2
  echo superseded=true
  exit 0
}

if [[ ${GITHUB_EVENT_NAME:-} != pull_request ]]; then
  echo superseded=false
  exit 0
fi
[[ -n ${GH_TOKEN:-} ]] || newest "no GH_TOKEN"
# Newest first, so a run created after this one is on the first page.
runs=$(timeout 60 gh api -X GET "repos/$GITHUB_REPOSITORY/actions/runs" \
  -f branch="$GITHUB_HEAD_REF" -f event=pull_request -f per_page=100) ||
  newest "cannot list the runs of this branch"
# Other workflows, a fork's branch of the same name, and a run of another
# pull request do not count. GitHub often lists no pull request for a run:
# a run that lists none or several counts as one of this pull request.
newer=$(jq -r --argjson id "$GITHUB_RUN_ID" '
  def pr: if (.pull_requests | length) == 1 then .pull_requests[0].number else null end;
  .workflow_runs as $runs |
  ([$runs[] | select(.id == $id)][0] // error("not listed")) as $own |
  ($own | pr) as $pr |
  [$runs[] | select(.workflow_id == $own.workflow_id and
    .head_repository.full_name == $own.head_repository.full_name and
    .check_suite_id > $own.check_suite_id and
    ($pr == null or pr == null or pr == $pr)) | .id] | join(" ")' <<<"$runs") ||
  newest "this run is not in the list"
if [[ -n $newer ]]; then
  echo "${0##*/}: newer runs: $newer" >&2
  superseded "a newer run of the pull request replaces this one"
fi
if [[ -n $job ]]; then
  stack=$(CI_STACK_NOW=1 "$(dirname "${BASH_SOURCE[0]}")/ci-stack.sh") || stack=
  read -r position size _ <<<"$stack"
  if [[ -n $stack ]] && ((position < size)); then
    superseded "layer $position of a stack of $size; the top layer's run does it"
  fi
fi
echo superseded=false
