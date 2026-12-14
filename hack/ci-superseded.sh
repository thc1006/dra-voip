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

# Usage: hack/ci-superseded.sh
#
# Prints superseded=true when a newer run of the same workflow exists for
# the pull request's head branch: a second run for the same head, as a
# stack's force-push starts for both head_ref_force_pushed and
# base_ref_force_pushed, or a run for a newer head. A merge counts only the
# newest check suite of each workflow, so this run's results no longer count.
# Prints superseded=false otherwise, and also when it cannot tell: outside a
# pull request, without GH_TOKEN, or when the query fails.
#
# Reads GH_TOKEN and the runner's GITHUB_EVENT_NAME, GITHUB_REPOSITORY,
# GITHUB_HEAD_REF and GITHUB_RUN_ID.

set -o errexit -o nounset -o pipefail

# newest REASON: prints the answer for a run it cannot tell about.
newest() {
  echo "${0##*/}: $1; taking this run as the newest" >&2
  echo superseded=false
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
# Other workflows, and a fork's branch of the same name, do not count.
newer=$(jq -r --argjson id "$GITHUB_RUN_ID" '
  .workflow_runs as $runs |
  ([$runs[] | select(.id == $id)][0] // error("not listed")) as $own |
  [$runs[] | select(.workflow_id == $own.workflow_id and
    .head_repository.full_name == $own.head_repository.full_name and
    .check_suite_id > $own.check_suite_id) | .id] | join(" ")' <<<"$runs") ||
  newest "this run is not in the list"
if [[ -z $newer ]]; then
  echo superseded=false
  exit 0
fi
echo "${0##*/}: newer runs: $newer" >&2
echo superseded=true
