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

# Sourced: reads and writes print the state schemas of a tree's
# dra-voip-node, from TREE/internal/state/schema.go. A rollback to a base
# that reads less than HEAD writes crosses a schema.

# reads TREE prints the highest state schema that TREE's dra-voip-node
# reads, and writes TREE the one it writes.
reads() {
  sed -n 's/^var SupportedSchemas = \[\]uint32{\(.*\)}$/\1/p' "$1/internal/state/schema.go" | tr -s ', ' '\n' | sort -n | tail -n 1
}

writes() {
  sed -n 's/^const TargetSchema = \([0-9]*\)$/\1/p' "$1/internal/state/schema.go"
}
