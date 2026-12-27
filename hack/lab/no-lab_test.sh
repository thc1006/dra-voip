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

# no-lab.sh finds each trace of a lab, and the tests that run the real
# labctl refuse such a host. Each check has a mount namespace of its own
# with empty directories over the three paths, so a lab on this host is
# neither seen nor touched.

set -o errexit -o nounset -o pipefail

lab=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=hack/lib/selftest.sh
source "$lab/../lib/selftest.sh"
needs "user namespace" unshare -rm true

images=/var/lib/libvirt/images/dravoip-lab
# Without capabilities, file modes hold for the namespace's root too.
nocaps=(setpriv --bounding-set=-all --inh-caps=-all)
# with SETUP COMMAND: runs COMMAND after SETUP. Sets out and rc.
with() {
  rc=0
  # shellcheck disable=SC2016 # sh -c expands it
  out=$(unshare -rm sh -ec 'for d in /run /sys/class/net /var; do mount -t tmpfs tmpfs "$d"; done
    mkdir -p /run/netns '"$images"'
    eval "$1"
    shift; exec "$@"' sh "$@" 2>&1) || rc=$?
}

for setup in "" "rm -r /run/netns /var/lib"; do
  with "$setup" "${nocaps[@]}" "$lab/no-lab.sh"
  [[ $rc == 0 && -z $out ]] || fail "no lab, after '$setup': exit $rc: $out"
done
# The last three are paths that this user may not look at.
for setup in "touch /run/netns/dravoip-lab-injector" "touch /sys/class/net/lm-injector" "touch $images/cp.qcow2" \
  "chmod 0 /run/netns" "chmod 0 $images" "chmod 0 ${images%/*}"; do
  with "$setup" "${nocaps[@]}" "$lab/no-lab.sh"
  [[ $rc == 1 && $out == "this host holds a lab, "* ]] || fail "after $setup: exit $rc: $out"
done
for t in down_fake_test.sh job_ssh_test.sh; do
  with "touch /run/netns/dravoip-lab-injector" "$lab/$t"
  [[ $rc == 1 && $out == "this host holds a lab, "* ]] || fail "$t on a host with a lab: exit $rc: $out"
done

((fails == 0)) && echo "no-lab_test: ok"
