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

# Usage: hack/go-mod-download.sh [PACKAGE@VERSION...]
#
# Downloads the modules of the main module, or with arguments those that go
# run PACKAGE@VERSION builds, and tries twice more after a failure. CI runs it
# before the first Go build: proxy.golang.org at times resets the stream of a
# module zip, and go itself retries such a download only from Go 1.28.

set -o errexit -o nounset -o pipefail

GO=${GO:-go}
cmd=("$GO" mod download)
if (($#)); then
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  cd "$tmp"
  "$GO" mod init fetch
  cmd=("$GO" get "$@")
fi
for try in 1 2 3; do
  if "${cmd[@]}"; then
    exit 0
  fi
  if ((try < 3)); then
    echo "go-mod-download.sh: try $try failed; trying again in $((5 * try)) s" >&2
    sleep $((5 * try))
  fi
done
echo "go-mod-download.sh: three tries failed" >&2
exit 1
