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

# Usage: hack/nftclock_container_test.sh
#
# Runs nftclock against the real nft in a container of the nft-helper image,
# which only hosts the static binary mounted read-only, in a network
# namespace of its own: two preps, an inject, a list of the injected rule and
# an inject nft rejects, then a prep with -a for its handle. The rules need
# only nf_tables, which must be loaded already; the run fails if the host's
# module list changes. Needs podman and localhost/dra-voip/nft-helper:0.1, so
# make verify does not run it; run make test-nftclock by hand after each
# change to test/media/cmd/nftclock.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
label=io.dravoip.tool=nftclock-test
name=dravoip-nftclock-test
image=localhost/dra-voip/nft-helper:0.1
bin=$root/_output/bin/nftclock

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

modules() { awk '{print $1}' /proc/modules | sort; }

if [[ -n $(podman ps -aq --filter "label=$label") ]]; then
  fail "containers labeled $label exist; remove them with: podman rm -f $name"
fi
before=$(modules)
grep -qx nf_tables <<<"$before" || fail "nf_tables is not loaded; this test does not load modules"
make -s -C "$root" nftclock

# nftclock runs nftclock with args on the commands of stdin.
nftclock() {
  timeout 60 podman run -i --rm --name "$name" --label "$label" --network none \
    --cap-add NET_ADMIN --memory=16g --memory-swap=16g --pull=never \
    -v "$bin:/usr/local/bin/nftclock:ro" "$image" nftclock "$@"
}

rule='ip saddr 10.77.10.21 udp dport 20000-20255 counter drop comment "dravoip:block"'
out=$(printf '%s\n' \
  'prep add table inet dravoip' \
  'prep add chain inet dravoip in { type filter hook input priority 0; }' \
  "inject block add rule inet dravoip in $rule" \
  'list list chain inet dravoip in' \
  'inject bad add rule inet dravoip nosuch ip saddr 10.77.10.21 drop' | nftclock) || fail "nftclock exited $?: $out"
echo "$out"
# With -a, nft echoes the handle a later delete names.
handles=$(echo 'prep add table inet dravoip' | nftclock -a) || fail "nftclock -a exited $?: $handles"
echo "$handles"

after=$(modules)
[[ $before == "$after" ]] || fail "the module list changed: $(diff <(echo "$before") <(echo "$after") || true)"
[[ -z $(podman ps -aq --filter "label=$label") ]] || fail "$name is left"

[[ $(grep -cx ok <<<"$out") == 2 ]] || fail "want two ok replies"
read -r _ _ emin emax < <(grep '^inject block ' <<<"$out") || fail "no inject reply"
((emin <= emax)) || fail "E_min $emin is after E_max $emax"
grep -q 'counter packets 0 bytes 0 drop comment "dravoip:block"' <<<"$out" || fail "the listing lacks the rule"
grep -qx end <<<"$out" || fail "the listing did not end"
grep -q '^detail bad ' <<<"$out" || fail "no detail of the rejected rule"
grep -q '^error bad Error: ' <<<"$out" || fail "the rejected rule got no error"
if grep -Eq 'timeout|session broken' <<<"$out"; then fail "a command timed out"; fi
if grep -q '# handle' <<<"$out"; then fail "a handle without -a"; fi
grep -q '^echo prep add table inet dravoip # handle [0-9]' <<<"$handles" || fail "-a: no handle in the echo"
echo "ok: width $(((emax - emin) / 1000)) us, modules unchanged ($(wc -l <<<"$after"))"
