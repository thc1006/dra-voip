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

# Usage: hack/kind/config_test.sh
#
# Checks the kind configuration that hack/kind/cluster.sh config prints:
# cluster.yaml byte for byte without DRAVOIP_KIND_STATE_ROOT, and
# testdata/cluster-state-root.yaml with it.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
fails=0

unset DRAVOIP_KIND_STATE_ROOT
if ! "$hack/cluster.sh" config dravoip-g1-t | cmp - "$hack/cluster.yaml"; then
  echo "FAIL without DRAVOIP_KIND_STATE_ROOT: not cluster.yaml"
  fails=$((fails + 1))
fi
if ! DRAVOIP_KIND_STATE_ROOT=/srv/state "$hack/cluster.sh" config dravoip-g1-t |
  diff -u "$hack/testdata/cluster-state-root.yaml" -; then
  echo "FAIL with DRAVOIP_KIND_STATE_ROOT: not testdata/cluster-state-root.yaml"
  fails=$((fails + 1))
fi

if ((fails)); then
  echo "config_test: $fails of 2 checks failed" >&2
  exit 1
fi
echo "config_test: 2 checks passed"
