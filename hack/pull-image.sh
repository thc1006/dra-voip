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

# Usage: hack/pull-image.sh RUNTIME IMAGE
#
# Pulls IMAGE with RUNTIME, docker or podman, and tries twice more after a
# failure. CI pulls the pinned Kamailio and PostgreSQL images this way: a
# registry at times refuses a request or resets a download.

set -o errexit -o nounset -o pipefail

for try in 1 2 3; do
  if "$1" pull "$2"; then
    exit 0
  fi
  if ((try < 3)); then
    echo "pull-image.sh: try $try failed; trying again in $((10 * try)) s" >&2
    sleep $((10 * try))
  fi
done
echo "pull-image.sh: three tries failed" >&2
exit 1
