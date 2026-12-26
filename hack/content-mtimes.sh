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

# Usage: hack/content-mtimes.sh
#
# Sets the mtime of each file and directory of HEAD, in the working tree this
# runs in, to a time made from its git object ID. go test reuses a package's
# result only when the files its tests opened have the size and mtime they had
# then, and a checkout gives them all a new mtime. After this, an mtime is the
# same in every checkout as long as the content is, and another when it is not.
# The times lie between 2000 and 2008.
#
# Fails, with nothing set, if a tracked file differs from HEAD or has the
# assume-unchanged or skip-worktree bit, with which git diff skips it.

set -o errexit -o nounset -o pipefail

top=$(git rev-parse --show-toplevel)
cd "$top"
skipped=$(git ls-files -v | LC_ALL=C sed -n '/^[a-zS] /p')
if [[ -n $skipped ]]; then
  echo "content-mtimes.sh: git diff skips tracked files, marked assume-unchanged or skip-worktree:" >&2
  echo "$skipped" >&2
  exit 1
fi
if ! git diff --quiet HEAD --; then
  echo "content-mtimes.sh: tracked files differ from HEAD" >&2
  exit 1
fi

# arguments ID PATH: touch's arguments for the time of object ID: 28 bits of
# it as seconds after 2000, 32 more as nanoseconds.
arguments() {
  printf -- '-h\0-d\0@%d.%09d\0./%s\0' $((946684800 + 16#${1:0:7})) $((16#${1:7:8} % 1000000000)) "$2"
}

{
  git ls-tree -r -t -z HEAD | while IFS= read -r -d '' entry; do
    id=${entry%%$'\t'*}
    arguments "${id##* }" "${entry#*$'\t'}"
  done
  arguments "$(git rev-parse 'HEAD^{tree}')" ''
} | xargs -0 -n 4 touch
