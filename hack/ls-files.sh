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

# Usage: hack/ls-files.sh [pathspec...]
#
# Prints, NUL-separated and relative to the repository root, the tracked files
# plus the untracked ones that are not ignored, skipping files deleted from the
# worktree but still in the index. The verify checks share this list.

set -o errexit -o nounset -o pipefail

root=$(git rev-parse --show-toplevel)
cd "$root"

# A pipeline, not a process substitution: bash can lose the status of one it
# waits for.
git ls-files -z --cached --others --exclude-standard -- "$@" |
  while IFS= read -r -d '' f; do
    if [[ -f $f ]]; then
      printf '%s\0' "$f"
    fi
  done
