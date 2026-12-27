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

# For D03's drivers, on kind and on the lab.

# watch_current FILE COMMAND... looks up to 30 times, 2 s apart, whether
# the events of the kubectl watch in FILE end with the objects that COMMAND
# gets as JSON, each at its resourceVersion.
watch_current() {
  local file=$1
  shift
  for _ in {1..30}; do
    "$@" | jq -e --slurpfile events "$file" '
      (reduce $events[] as {$type, object: {$metadata}} ({};
        if $type == "DELETED" then del(.[$metadata.uid]) else .[$metadata.uid] = $metadata.resourceVersion end))
      == ([(.items // [.])[].metadata | {(.uid): .resourceVersion}] | add // {})' &>/dev/null && return
    sleep 2
  done
  return 1
}
