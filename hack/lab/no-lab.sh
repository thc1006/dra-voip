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

# no-lab.sh fails and says where when this host holds a lab, or may hold
# one: labctl looks at these three paths itself, past any fake on PATH, so a
# test must not run the real labctl on such a host.

set -o errexit -o nounset -o pipefail

# look OPTION PATH ends the script unless ls OPTION PATH prints nothing or
# finds no PATH. A path that this user may not look at ends it too.
look() {
  local out
  out=$(LC_ALL=C ls "$1" -- "$2" 2>&1) || true
  if [[ -n $out && $out != *": No such file or directory" ]]; then
    echo "this host holds a lab, or may hold one: see $2" >&2
    exit 1
  fi
}
look -d /run/netns/dravoip-lab-injector
look -d /sys/class/net/lm-injector
look -A /var/lib/libvirt/images/dravoip-lab
