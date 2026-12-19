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

# Usage: hack/lab/clockprobe/container_test.sh
#
# Runs resp and probe in two containers of the nft-helper image, which only
# hosts the static binaries mounted read-only, on an internal podman network.
# probe sends a probe every 2 ms for 20 s and then gets SIGTERM, and
# TestContainerProbes checks its record: both ends read one kernel's clock,
# so theta is 0. Needs podman and localhost/dra-voip/nft-helper:0.1, so make
# verify does not run it. CI runs make test-clockprobe in its images job
# whenever it builds nft-helper, which a change to hack/lab/clockprobe,
# test/media/clock, images/nft-helper, the Makefile, go.mod or go.sum brings
# about.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
label=io.dravoip.tool=clockprobe-test
net=dravoip-clockprobe-net
image=localhost/dra-voip/nft-helper:0.1
bin=$root/_output/clockprobe
limits=(--memory=16g --memory-swap=16g --pull=never --label "$label" --network "$net")

# leftovers prints the containers and networks with the label, or fails the
# test if podman cannot list them: an empty list must mean none.
leftovers() {
  local out
  if ! out=$(podman ps -aq --filter "label=$label" && podman network ls -q --filter "label=$label"); then
    echo "FAIL: cannot list the containers and networks labeled $label" >&2
    return 1
  fi
  printf '%s' "$out"
}

# remove removes the containers and network this run created, the ones in
# owned: another run may hold the same names.
owned=()
remove() {
  local r
  for r in "${owned[@]}"; do
    if [[ $r == "$net" ]]; then
      podman network rm -f "$net" >/dev/null 2>&1 || true
    else
      podman rm -f -i -t 0 "$r" >/dev/null || true
    fi
  done
  owned=()
}

# Ones left by an earlier run are not this run's to remove.
left=$(leftovers)
if [[ -n $left ]]; then
  echo "FAIL: containers or networks labeled $label exist; remove them with:" >&2
  echo "  podman rm -f dravoip-clockprobe-probe dravoip-clockprobe-resp; podman network rm $net" >&2
  exit 1
fi
out=$(mktemp -d)
trap 'remove; rm -rf "$out"' EXIT

make -s -C "$root" clockprobe
podman network create --internal --label "$label" "$net" >/dev/null
owned=("$net")
podman run -d --name dravoip-clockprobe-resp "${limits[@]}" -v "$bin/resp:/resp:ro" \
  "$image" /resp 9000 >/dev/null
owned=(dravoip-clockprobe-resp "${owned[@]}")
addr=$(podman inspect --format "{{(index .NetworkSettings.Networks \"$net\").IPAddress}}" \
  dravoip-clockprobe-resp)
podman run -d --name dravoip-clockprobe-probe "${limits[@]}" -v "$bin/probe:/probe:ro" \
  -v "$out:/out" "$image" /probe "$addr" 9000 2000 /out/probes.txt >/dev/null
owned=(dravoip-clockprobe-probe "${owned[@]}")
sleep 20
for c in probe resp; do
  podman kill --signal TERM "dravoip-clockprobe-$c" >/dev/null
  rc=$(timeout -k 5 10 podman wait "dravoip-clockprobe-$c")
  podman logs "dravoip-clockprobe-$c"
  [[ $rc == 0 ]] || { echo "FAIL: $c exited $rc" >&2; exit 1; }
done
remove
left=$(leftovers)
if [[ -n $left ]]; then
  echo "FAIL: containers or networks labeled $label are left" >&2
  exit 1
fi

cd "$root"
# The check must report it passed: a renamed test matches nothing.
CLOCKPROBE_RECORD=$out/probes.txt "${GO:-go}" test -count=1 -tags clockprobe \
  -run '^TestContainerProbes$' -v ./test/media/clock/ 2>&1 | tee "$out/test.log"
grep -q '^--- PASS: TestContainerProbes ' "$out/test.log"
