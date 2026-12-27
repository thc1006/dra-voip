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

# labctl down, built as it ships, against fake virsh, sudo, nft, ssh, scp
# and the reads of residue on PATH: on a host with no lab and one other
# domain it is a no-op that only reads that domain and runs root commands
# through sudo -n --. A second labctl with another -state does not get the
# lab lock while the first holds it. The test refuses a host with a lab.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
"$root/hack/lab/no-lab.sh"
T=$(mktemp -d)
pid=
cleanup() {
  rm -f "$T/hang"
  if [[ -n $pid ]]; then wait "$pid" 2>/dev/null || true; fi
  rm -rf "$T"
}
trap cleanup EXIT
# shellcheck source=hack/lib/selftest.sh
source "$root/hack/lib/selftest.sh"
needs "user namespace" unshare -rm true

(cd "$root" && go build -o "$T/labctl" ./test/media/cmd/labctl)
mkdir -p "$T/bin" "$T/home"
# shellcheck disable=SC2016 # the fake expands its own variables
printf '%s\n' '#!/usr/bin/env bash' \
  'tool=${0##*/}' \
  'echo "$tool $*" >>"$FAKE/log"' \
  'while [[ $tool == virsh && -e $FAKE/hang ]]; do sleep 0.05; done' \
  'if [[ $tool == sudo ]]; then shift 2; tool=$1; shift; fi' \
  'case "$tool $*" in' \
  '  "virsh -c qemu:///system list --all --name" | "virsh -c qemu:///system list --name") echo other-vm ;;' \
  '  "virsh -c qemu:///system dumpxml other-vm" | "virsh -c qemu:///system dumpxml --inactive other-vm")' \
  '    echo "<domain type='"'"'kvm'"'"'><name>other-vm</name></domain>" ;;' \
  '  "nft list tables") echo "table inet host_firewall" ;;' \
  '  virsh* | nft* | iptables-save* | ip6tables-save* | ls* | find* | "cat -- /sys/kernel/security/apparmor/profiles") ;;' \
  '  *) echo "fake: no answer for $tool $*" >&2; exit 99 ;;' \
  'esac' >"$T/bin/fake"
chmod +x "$T/bin/fake"
for t in virsh sudo nft ssh scp ls find; do ln -s fake "$T/bin/$t"; done
# labctl runs in a mount namespace of its own in which the libvirt image
# directory is empty: it would refuse even an empty lab directory there,
# which no-lab.sh lets pass.
# shellcheck disable=SC2016 # sh -c expands it
isolated='d=/var/lib/libvirt/images; if [ -d "$d" ]; then mount -t tmpfs tmpfs "$d" || exit 1; fi; exec "$@"'
labctl() {
  FAKE="$T" HOME="$T/home" PATH="$T/bin:/usr/bin:/bin" timeout -k 5 60 unshare -rm sh -c "$isolated" sh "$T/labctl" "$@"
}

if ! labctl down -state "$T/home/state" >"$T/out" 2>&1; then
  fail "down on a host with no lab: $(cat "$T/out")"
fi
if bad=$(grep '^sudo ' "$T/log" | grep -v '^sudo -n -- '); then
  fail "sudo not as sudo -n --: $bad"
fi
if bad=$(grep 'other-vm' "$T/log" | grep -vE '^virsh -c qemu:///system (list .*--name|dumpxml (--inactive )?other-vm)$'); then
  fail "other-vm in more than a read: $bad"
fi
if ! grep -q 'dumpxml --inactive other-vm$' "$T/log"; then
  fail "other-vm was not read"
fi
if grep -qE '^(ssh|scp) ' "$T/log"; then
  fail "down reached a VM: $(grep -E '^(ssh|scp) ' "$T/log")"
fi

# The first labctl holds the lock while its virsh hangs. The lock file still
# has the text of the down above, which the wait below would take for its.
lock=$T/home/.dra-voip-lab.lock
rm -f "$lock"
touch "$T/hang"
labctl down -state "$T/home/a" >"$T/a.out" 2>&1 &
pid=$!
holder=
for _ in $(seq 600); do
  holder=$(sed -n 's/^pid //p' "$lock" 2>/dev/null || true)
  [[ -z $holder ]] || break
  sleep 0.05
done
if [[ -z $holder ]]; then
  fail "the first down took no lock in 30 s: $(cat "$T/a.out")"
elif labctl down -state "$T/home/b" >"$T/b.out" 2>&1; then
  fail "a second down with another -state ran while the lab was locked"
elif ! kill -0 "$holder" 2>/dev/null || ! grep -q "locked.*pid $holder command down" "$T/b.out"; then
  fail "refusal names no running holder pid $holder and command: $(cat "$T/b.out")"
fi

if ((fails > 0)); then
  echo "down_fake_test: $fails failed" >&2
  exit 1
fi
echo "down_fake_test: ok"
