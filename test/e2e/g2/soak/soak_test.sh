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

# Runs soak.sh against a lib.sh that keeps the relays and blocks in files and
# no cluster: each fault comes once before any again, the seed alone draws the
# rounds, wherever the scheduler puts the relays, every relay ends and gives
# its block back, a wait that runs out is noted and the run goes on, and a run
# that stops early ends its calls.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../.." && pwd)
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT

fail() {
  echo "soak_test.sh: $*" >&2
  exit 1
}

faults=$(sed -n 's/^faults=(\(.*\))$/\1/p' "$root/test/e2e/g2/soak/soak.sh" | wc -w)
((faults > 1)) || fail "soak.sh has $faults faults"
mkdir -p "$T"/{tree/test/e2e/g2/soak,tree/test/e2e/g3,tree/hack/kind,bin}
cp "$root/test/e2e/g2/soak/soak.sh" "$T/tree/test/e2e/g2/soak/"
echo 'watch_current() { :; }' >"$T/tree/test/e2e/g3/watchlib.sh"
printf '#!/bin/sh\n' | tee "$T/tree/hack/kind/nft.sh" "$T/bin/go" >/dev/null
cat >"$T/bin/sleep" <<'EOF2'
#!/bin/bash
/bin/sleep 0.05
if [[ -e $S/hold ]]; then
  /bin/sleep 1
  exit 1
fi
EOF2
# A relay is $S/relay/POD with "UID NODE BLOCK"; a block is $S/free/NODE BLOCK or $S/lost/NODE BLOCK.
cat >"$T/tree/test/e2e/g2/lib.sh" <<'LIB'
# shellcheck shell=bash disable=SC2034
root=$TREE out=$1 bin=$S/bin runtime=runtime name=c worker=w1 worker2=w2 ns=voip-ns1 ns2=voip-ns2 subnet=192.0.2.0/24 cp_ip=192.0.2.1
kubectl=(kubectl)
placing=()
trap 'if ((${#placing[@]})); then kill "${placing[@]}"; wait "${placing[@]}"; fi' EXIT
# The rounds' time is over two rounds after every fault.
step() {
  echo "$*" >>"$S/steps"
  [[ -z ${STOPS:-} || $* != *" during calls" ]] || touch "$S/hold"
  [[ $* != "round $((FAULTS + 2)):"* ]] || SECONDS=100000
}
wait_for() { "${@:3}" >/dev/null 2>&1 || { echo "wait: $2" >>"$S/waits"; exit 1; }; }
add_relay() {
  local b
  for b in "$S/free/${3:-w}"*; do [[ -n ${PLACE_LAST:-} ]] || break; done
  [[ -e $b ]] || return 1
  echo "uid-$2 $(basename "$b")" >"$S/relay/$2"
  rm "$b"
}
claim() { jq -n --arg u "$(cut -d' ' -f1 "$S/relay/$2")" '{metadata: {uid: $u}}'; }
relay_epoch() {
  read -r _ node block <"$S/relay/${1#uid-}"
  [[ ${1#uid-} != "${COLLECTED:-}" || ! -e $S/ended/$COLLECTED ]] || return 1
  jq -n --arg u "$1" --arg n "$node" --arg b "$block" '{spec: {node: $n, block: $b, epoch: ("e-" + $u)}}'
}
candidate() { :; }
acked() { :; }
fenced() { :; }
carried() { :; }
evidence() { mkdir -p "$out/summary"; touch "$out/summary/node-w1.log" "$out/summary/node-w2.log"; }
fresh_neighbors() { :; }
journal() { :; }
over() {
  read -r _ node block <"$S/relay/$1"
  if [[ -e $S/old ]] && grep -qx "$1" "$S/old"; then touch "$S/lost/$node $block"; else touch "$S/free/$node $block"; fi
  touch "$S/ended/$1"
}
relay_ended() { [[ -e $S/ended/${1#uid-} && ${1#uid-} != "${NEVER:-}" ]]; }
slice() { for b in "$S/free/$1"*; do basename "$b" | cut -d' ' -f2 | jq -R '{spec: {devices: [{name: .}]}}'; done; }
plan() {
  echo "plan $*" >>"$S/calls"
  case "$1 $2" in
    "drain -relay") over "${3#*/}" ;;
    "drain -node") for r in "$S"/relay/*; do [[ -e $S/ended/${r##*/} || $(cut -d' ' -f2 "$r") != "$3" ]] || over "${r##*/}"; done ;;
    "add-block -plan") touch "$S/free/${5#demo.} $(jq -r '.records[0].blocks[-1].name' "$3")" ;;
  esac
}
g2_up() {
  mkdir -p "$out/summary" "$S"/{relay,free,lost,ended}
  touch "$S/free/w"{1,2}" b"{1,2,3}
  add_relay "$ns" relay-1 w1
  add_relay "$ns2" relay-2 w2
  relays=("$ns relay-1" "$ns2 relay-2")
}
LIB
cat >"$T/bin/kubectl" <<'EOF2'
#!/bin/bash
echo "kubectl $*" >>"$S/calls"
case "$*" in
  *--watch*) exit 0 ;;
  "get blockquarantines"*) for b in "$S"/lost/*; do [[ ! -e $b ]] || basename "$b"; done | jq -R 'split(" ") | {spec: {node: .[0], block: .[1]}}' | jq -s '{items: .}' ;;
  "get controlterm"*spec.term*) echo 1 ;;
  "get controlterm"*jsonpath*) echo i1 ;;
  "get controlterm"*) echo '{"spec": {"term": 2}, "status": {"incarnation": "i2", "admission": "Open", "fenceAck": {"term": 2}}}' ;;
  "get leases"*) jq -n '{items: ["kube-scheduler", "kube-controller-manager", "voip-controller"] | map({metadata: {name: .}, spec: {renewTime: "9999"}})}' ;;
  "get pods -n dra-voip-system"*json) echo '{"items": [{"metadata": {}, "status": {"containerStatuses": [{"name": "node", "ready": true, "containerID": "'"$RANDOM"'"}]}}]}' ;;
  "get endpointownerships"*) jq -n '{items: [("w1", "w2") as $n | {metadata: {name: ("demo." + $n)}, spec: {owners: [{nodeName: $n}], blocks: [range(40) | {name: "b\(.)", gateIngress: {bindIP: "192.0.2.9", port: 1}}]}}]}' ;;
  "get endpointownership "*) jq -n '{status: {retiredBlocks: [range(40) | {name: "b\(.)"}]}}' ;;
  "get relaydrains"*) echo '{"items": [{"metadata": {"name": "d"}, "spec": {"target": {"node": "w1"}}}]}' ;;
  "get pods"*json*) echo '{"items": []}' ;;
  "get pods -n kamailio -l app.kubernetes.io/name=kamailio --field-selector status.phase=Running "*) echo pod/k ;;
  "logs -f -n kamailio pod/k -c kamailio --timestamps") echo kamailio ;;
  "delete pod -n voip"*) source "$TREE/test/e2e/g2/lib.sh" x && over "$5" ;;
  "create --raw"*) source "$TREE/test/e2e/g2/lib.sh" x && over "$(jq -r .metadata.name)" ;;
esac
EOF2
cat >"$T/bin/runtime" <<'EOF2'
#!/bin/bash
echo "runtime $*" >>"$S/calls"
case "$*" in
  *ngquery*) echo d6:result5:errore ;;
  *'^kamailio$'*) ls "$S/relay" >"$S/old" ;;
esac
EOF2
chmod +x "$T"/bin/* "$T/tree/hack/kind/nft.sh"

# soak DIR SEED [VAR=VALUE...] runs soak.sh with the state in DIR.
soak() {
  mkdir -p "$T/$1/bin"
  cat >"$T/$1/bin/m04" <<'EOF2'
#!/bin/bash
n=$(($(cat "$S/added" 2>/dev/null || echo 10) + 1))
echo "$n" >"$S/added"
echo "{\"records\": [{\"blocks\": [{\"name\": \"b$n\"}]}]}"
EOF2
  cat >"$T/$1/bin/g2-path" <<'EOF2'
#!/bin/bash
echo "$*" >>"$S/placed"
[[ " $* " != *" -lose-callee "* ]] || lose=1
while [[ $1 != -out ]]; do shift; done
mkdir -p "$2"
if [[ -n ${lose:-} ]]; then # the last relay that has not ended carries the call, and its block is lost
  for f in "$S"/relay/*; do [[ -e $S/ended/${f##*/} ]] || r=${f##*/}; done
  mkdir -p "$2/ua-x/out"
  printf 'Call-ID: lost-%s\r\n' "${2##*/}" >"$2/ua-x/out/pjsua.log"
  echo "offer lost-${2##*/}" >>"$S/out/relays/uid-$r.log"
  echo "$r" | tee -a "$S/old" >>"$S/carried"
fi
if [[ -e $S/hold ]]; then
  trap 'echo "${2##*/}" >>"$S/removed"; exit 1' TERM
  touch "$S/held-${2##*/}"
  while [[ -e $S/hold ]]; do /bin/sleep 0.1; done
fi
EOF2
  printf '#!/bin/sh\necho "soak: holds"\n' >"$T/$1/bin/soak"
  chmod +x "$T/$1"/bin/*
  env PATH="$T/bin:$PATH" TREE="$T/tree" FAULTS="$faults" S="$T/$1" DEMO_SEED="$2" "${@:3}" \
    "$T/tree/test/e2e/g2/soak/soak.sh" "$T/$1/out" >"$T/$1/log" 2>&1 || fail "seed $2: soak.sh exited $?: $(tail -n 5 "$T/$1/log")"
}

soak a 7
soak b 7
soak c 32775
[[ ! -s $T/a/out/stuck.txt ]] || fail "a wait ran out: $(cat "$T/a/out/stuck.txt")"
[[ $(jq -s --argjson n "$faults" '.[:$n] | map(.fault) | unique | length' "$T/a/out/rounds.jsonl") == "$faults" ]] || fail "a fault came again before all had come"
rounds() { cat "$T/$1/steps" && sed "s#$T/$1/##" "$T/$1/placed" | sort; }
[[ $(rounds a) == "$(rounds b)" && $(rounds a) != "$(rounds c)" ]] || fail "the rounds do not follow the seed"
[[ $(ls "$T/a/relay") == "$(ls "$T/a/ended")" ]] || fail "a relay did not end"
soak l 2
soak m 2 PLACE_LAST=1
[[ $(rounds l) == "$(rounds m)" ]] || fail "the rounds follow where the relays are: $(diff <(rounds l) <(rounds m))"
[[ $(jq -s 'length' "$T/a"/out/calls/*/call.json) == "$(wc -l <"$T/a/placed")" ]] || fail "not every call has its call.json"
[[ $(cat "$T/a/out/placed.txt") == "$(wc -l <"$T/a/placed")" ]] || fail "placed.txt has not the number of calls"
grep -q kamailio "$T/a/out/kamailio-logs/kamailio.2.log" || fail "the log of a second Kamailio container was not kept"
followed=$(ls "$T/a/out/kamailio-logs")
/bin/sleep 0.5
[[ $(ls "$T/a/out/kamailio-logs") == "$followed" ]] || fail "Kamailio's log is still followed after the run"
grep -q "^kubectl exec .*log_min_duration_statement = '100ms'.*pg_reload_conf" "$T/a/calls" || fail "PostgreSQL does not log slow statements"
awk '$1 !~ /^[0-9]+[.][0-9]+$/ {bad = 1} $4 != "" {n++} END {exit bad || !n}' "$T/a/out/disks.txt" || fail "no figures of the disks: $(head -n 3 "$T/a/out/disks.txt")"
sampled=$(wc -l <"$T/a/out/disks.txt")
/bin/sleep 0.2
[[ $(wc -l <"$T/a/out/disks.txt") == "$sampled" ]] || fail "the disks are still sampled after the run"
[[ -s $T/a/carried ]] || fail "no call lost its callee"
while read -r r; do
  read -r _ _ block <"$T/a/relay/$r"
  # The fake has two records with each block, so the command takes two lines.
  grep -q -- " -block $block -witness-source kamailio\$" "$T/a/calls" || fail "block $block of $r, whose call lost its callee, was not retired"
done <"$T/a/carried"
[[ $(jq -s 'map(select(.lost)) | length' "$T/a"/out/calls/*/call.json) == "$(wc -l <"$T/a/carried")" ]] || fail "call.json does not say which calls lost their callee"
jq -se 'length > 0 and all(.claimUID != "" and .stale != "")' "$T/a/out/stale.jsonl" >/dev/null || fail "no stale query"
soak d 7 NEVER=relay-1
grep -q 'no Ended RelayEpoch of relay-1 within 300 s' "$T/d/out/stuck.txt" || fail "a wait that ran out is not in stuck.txt"
soak f 7 COLLECTED=relay-1
grep -q 'no RelayEpoch of relay-1 after its end' "$T/f/out/stuck.txt" || fail "a RelayEpoch that is gone is not in stuck.txt"
if (soak e 7 SOAK_SECONDS=1201) 2>/dev/null; then fail "1201 s were not refused"; fi
if (soak g 1 STOPS=1) 2>/dev/null; then fail "the run went on after a command failed"; fi
held=$(cd "$T/g" && ls -d held-*)
[[ -n $held && ${held//held-/} == "$(sort "$T/g/removed")" ]] || fail "calls $held ran, but only $(cat "$T/g/removed") were ended"
echo "soak_test.sh: ok"
