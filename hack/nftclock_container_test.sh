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
# namespace of its own, with -a as g0a runs it: three preps, a held rule and
# its replace by handle, a block and a half block, a list of the rules and
# an inject nft rejects; then a prep without -a, which echoes no handle, and
# an out rule that counts two packets sent from the namespace. The rules
# need nf_tables and nft_numgen, which must be loaded already; the run fails
# if the host's module list changes. Needs podman and localhost/dra-voip/nft-helper:0.1, so
# make verify does not run it; CI's images job runs make test-nftclock when
# it builds nft-helper.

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
for m in nf_tables nft_numgen; do
  grep -qx $m <<<"$before" || fail "$m is not loaded; this test does not load modules"
done
make -s -C "$root" nftclock

# helper runs its args in the nft-helper on the commands of stdin, and removes
# its container before it returns: podman run --rm can return before the
# removal. On a loaded host podman itself has taken 114 s for a run.
helper() {
  local rc=0
  timeout -k 5 300 podman run -i --name "$name" --label "$label" --network none \
    --cap-add NET_ADMIN --memory=16g --memory-swap=16g --pull=never \
    -v "$bin:/usr/local/bin/nftclock:ro" "$image" "$@" || rc=$?
  podman rm -f --ignore "$name" >/dev/null || rc=1
  return "$rc"
}

# nftclock's 1 s default for each reply is short where the disk is busy:
# there nft has taken longer to start and to exit.
rule='ip saddr 10.77.10.21 udp dport 20000-20255 counter drop comment "dravoip:block"'
# The held rule is the table's third object, so its handle is 3.
out=$(printf '%s\n' \
  'prep add table inet dravoip' \
  'prep add chain inet dravoip in { type filter hook input priority 0; }' \
  'prep add chain inet dravoip out { type filter hook output priority 0; }' \
  'prep add rule inet dravoip in ip saddr 10.77.10.22 counter drop comment "dravoip:hold"' \
  'inject unblock replace rule inet dravoip in handle 3 ip saddr 10.77.10.22 counter comment "dravoip:hold"' \
  "inject block add rule inet dravoip in $rule" \
  "inject half add rule inet dravoip in ${rule/counter drop/numgen inc mod 2 == 0 counter drop}" \
  'list list table inet dravoip' \
  'inject bad add rule inet dravoip nosuch ip saddr 10.77.10.21 drop' | helper nftclock -timeout 30s -a) || fail "nftclock -a exited $?: $out"
echo "$out"
plain=$(echo 'prep add table inet dravoip' | helper nftclock -timeout 30s) || fail "nftclock exited $?: $plain"
echo "$plain"
send='IO::Socket::INET->new(Proto => "udp", LocalPort => 20000, PeerAddr => "127.0.0.1:9")->send("x") for 1..2'
# shellcheck disable=SC2016 # expanded by the inner bash
counted='nftclock -timeout 30s -a && perl -MIO::Socket::INET -e "$1"; echo "list list table inet dravoip" | nftclock -timeout 30s -a'
sent=$(printf '%s\n' \
  'prep add table inet dravoip' \
  'prep add chain inet dravoip out { type filter hook output priority 0; }' \
  'prep add rule inet dravoip out ip daddr 127.0.0.1 udp sport 20000-20255 counter drop comment "dravoip:pre-block"' |
  helper bash -c "$counted" _ "$send") || fail "nftclock -a with packets exited $?: $sent"
echo "$sent"

after=$(modules)
[[ $before == "$after" ]] || fail "the module list changed: $(diff <(echo "$before") <(echo "$after") || true)"
[[ -z $(podman ps -aq --filter "label=$label") ]] || fail "$name is left"

[[ $(grep -cx ok <<<"$out") == 4 ]] || fail "want four ok replies"
grep -q '^echo prep add rule .*"dravoip:hold" # handle 3$' <<<"$out" || fail "no handle 3 in the held rule's echo"
grep -q '^inject unblock ' <<<"$out" || fail "the replace by handle got no inject reply"
grep -q $'^\t\tip saddr 10.77.10.22 counter packets 0 bytes 0 comment "dravoip:hold" # handle' <<<"$out" ||
  fail "the listing lacks the held rule without its drop"
read -r _ _ emin emax < <(grep '^inject block ' <<<"$out") || fail "no inject reply"
((emin <= emax)) || fail "E_min $emin is after E_max $emax"
grep -q 'counter packets 0 bytes 0 drop comment "dravoip:block" # handle' <<<"$out" || fail "the listing lacks the rule"
grep -q 'numgen inc mod 2 0 counter packets 0 bytes 0 drop comment "dravoip:block" # handle 5' <<<"$out" ||
  fail "the listing lacks the half block"
grep -qx end <<<"$out" || fail "the listing did not end"
grep -q 'udp sport 20000-20255 counter packets 2 bytes 58 drop comment "dravoip:pre-block"' <<<"$sent" ||
  fail "the out rule did not count the two packets"
grep -q '^detail bad ' <<<"$out" || fail "no detail of the rejected rule"
grep -q '^error bad Error: ' <<<"$out" || fail "the rejected rule got no error"
if grep -Eq 'timeout|session broken' <<<"$out"; then fail "a command timed out"; fi
grep -qx 'echo prep add table inet dravoip' <<<"$plain" || fail "a handle without -a: $plain"
echo "ok: width $(((emax - emin) / 1000)) us, modules unchanged ($(wc -l <<<"$after"))"
