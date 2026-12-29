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

# The steps that sipcaselab.sh adds for m19-mixed.

# pick CALL_ID N prints the index in a list of N sets at which g2.cfg's
# SELECT_SET starts for CALL_ID (core_hash in hashes.h at Kamailio 6.1.6).
pick() {
  local h=0 v=0 c i
  for ((i = 0; i < ${#1}; i++)); do
    printf -v c %d "'${1:i:1}"
    v=$((v << 8 | c))
    if ((i % 4 == 3 || i == ${#1} - 1)); then h=$((h + (v ^ v >> 3) & 0xffffffff)) v=0; fi
  done
  echo $(((h + (h >> 11) + (h >> 13) + (h >> 23) & 1023) % $2))
}
