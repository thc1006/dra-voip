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

# fake_probes SLEEP PROBE LOG writes a fake sleep to SLEEP and a fake clock
# probe to PROBE for tests of lib.sh's clock_probes. A probe appends its
# arguments to LOG and runs until TERM. A sleep 10 waits until three
# probes have started since the last one, or about 5 s, and appends 10 to
# LOG; any other sleep is the real one.
fake_probes() {
  local s
  s=$(command -v sleep)
  : >"$3"
  cat >"$2" <<SH
#!/bin/sh
trap "exit 0" TERM
echo "\$@" >>"$3"
while :; do $s 0.1; done
SH
  cat >"$1" <<SH
#!/bin/sh
[ "\$*" = 10 ] || exec $s "\$@"
for _ in \$(seq 100); do
  awk '\$0 == "10" {n = 0; next} {n++} END {exit n < 3}' "$3" && break
  $s 0.05
done
echo 10 >>"$3"
SH
  chmod +x "$1" "$2"
}
