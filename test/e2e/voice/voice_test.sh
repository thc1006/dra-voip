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

# Runs voice.sh without a cluster, against a lib.sh, podman and binaries that
# only play their parts: a run in which each does is good, and one in which a
# part fails goes on to its end and fails for that alone.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT

fail() {
  echo "voice_test.sh: $*" >&2
  exit 1
}

mkdir -p "$T"/{tree/test/e2e/{g2,voice},bin,fakes}
cp "$root/test/e2e/voice/voice.sh" "$T/tree/test/e2e/voice/"
# Relay relay-N has block bN, whose media ports are N000 to N999.
cat >"$T/tree/test/e2e/g2/lib.sh" <<'EOF2'
root=$TREE out=$1 runtime=podman name=c worker=w1 worker2=w2 ns=voip-ns1 pjsua=pjsua head=c0ffee
subnet=192.0.2.0/24 cp_ip=192.0.2.1 ip=192.0.2.11 ips=(192.0.2.11 192.0.2.12) kubectl=(kubectl)
step() { echo "$*"; }
fail() {
  echo "$*"
  exit 1
}
finish() { :; }
mark() { echo "$1" >>"$out/marks.tsv"; }
wait_for() {
  local end=$((SECONDS + $1))
  until "${@:3}" >/dev/null 2>&1; do
    ((SECONDS < end)) || fail "no $2"
    sleep 1
  done
}
g2_up() {
  relays=("$ns relay-1")
  jq -n '{items: [{spec: {blocks: [range(1; 7) | {name: "b\(.)", advertisedIP: "192.0.2.11", mediaFirst: (. * 1000),
    mediaLast: (. * 1000 + 999), gateIngress: {port: (. + 100)}}]}}]}' >"$out/endpointownerships.json"
}
claim() { jq -n --arg n "${2#relay-}" '{metadata: {uid: $n}, status: {allocation: {devices: {results: [{device: "b\($n)"}]}}}}'; }
add_relay() { :; }
candidate() { :; }
carried() { :; }
relay_epoch() { echo '{}'; }
evidence() { :; }
EOF2
cat >"$T/tree/test/e2e/g2/capture.sh" <<'EOF2'
capture() { :; }
stop_captures() { :; }
EOF2
cat >"$T/bin/podman" <<'EOF2'
#!/bin/bash
calls=$S/out/calls
case "$*" in
  "network inspect"*) echo br0 ;;
  *" /b/caller "*)
    while [[ $1 != -out ]]; do shift; done
    call=${2#/calls/}
    printf 'T send\nACK sip\n' >"$calls/$call/sip.log"
    relay=192.0.2.11:1010
    case $call in
      d1-after) relay=${DRAINED:-192.0.2.11:2010} ;;
      f1-after) relay=${KILLED:-192.0.2.11:3010} ;;
      other) echo "caller: the INVITE got 488 Not Acceptable Here" >&2 && exit 1 ;;
      ?1) # goes on until the next relay is a candidate
        [[ $call != "${SHORT:-}" ]] || exit 0
        until grep -qx "$call-new-candidate" "$S/out/marks.tsv"; do sleep 1; done
        /bin/sleep 1
        ;;
    esac
    echo "{\"relay\": \"$relay\"}" >"$calls/$call/call.json"
    ;;
  *" pjsua-wrapper "*)
    echo recording >"$calls/pjsua/rec.wav"
    [[ ${PJSUA:-0} != hangs ]] || exec /bin/sleep 8
    exit "${PJSUA:-0}"
    ;;
esac
EOF2
cat >"$T/fakes/voice-receiver" <<'EOF2'
#!/bin/sh
# -plan FILE comes first.
jq -e '.turns | length == 1 and (.[0] | .start == 0 and .expect == "odd" and .frames == 30)' "$2" >/dev/null || exit 1
echo "{\"turns\": [${HEARD:-{\"expected_frames\": 27\}}]}"
exit 2
EOF2
# shellcheck disable=SC2016 # the fake caller expands them
printf '#!/bin/sh\n[ "$1" != -captured ] || exit "${CAPTURED:-0}"\n' >"$T/fakes/caller"
printf '#!/bin/sh\n' >"$T/bin/kubectl"
# shellcheck disable=SC2016 # the fake go expands TREE
printf '#!/bin/sh\ncp "%s"/* "$TREE/_output/voice-bin/"\n' "$T/fakes" >"$T/bin/go"
printf '#!/bin/sh\nexec /bin/sleep 0.05\n' >"$T/bin/sleep"
# No wait of voice.sh that should end takes 5 s here.
printf '#!/bin/sh\nshift\nexec %s 5 "$@"\n' "$(command -v timeout)" >"$T/bin/timeout"
chmod +x "$T"/bin/* "$T"/fakes/*

# voice DIR [VAR=VALUE...] runs voice.sh with one call of each kind, but no dN
# or fN.
voice() {
  mkdir -p "$T/$1/out"
  env PATH="$T/bin:$PATH" TREE="$T/tree" S="$T/$1" VOICE_CALLS=1 VOICE_DRAINS=0 VOICE_KILLS=0 "${@:2}" \
    "$T/tree/test/e2e/voice/voice.sh" "$T/$1/out" >"$T/$1/log" 2>&1
}

# fails DIR WHAT [VAR=VALUE...]: such a run fails at its end, for WHAT alone.
# A date of the sampler that ends then may write an error after that line.
fails() {
  if voice "$1" "${@:3}"; then fail "$1: the run is good, want it to fail"; fi
  grep -Fqx "failed: $2; " "$T/$1/log" || fail "$1: want the run to fail for \"$2\": $(tail -n 5 "$T/$1/log")"
}

voice good VOICE_DRAINS=1 VOICE_KILLS=1 || fail "a good run exited $?: $(tail -n 5 "$T/good/log")"
grep -Fqx "done" "$T/good/log" || fail "a good run did not get to its end"
fails pjsua-status "pjsua: exit status 7" PJSUA=7
fails pjsua-hangs "pjsua did not quit" PJSUA=hangs
fails pjsua-few "pjsua: no whole reply in rec.wav" HEARD='{"expected_frames": 24}'
fails pjsua-other "pjsua: no whole reply in rec.wav" HEARD='{"expected_frames": 27, "violations": ["another tone"]}'
fails pjsua-unread "pjsua: no whole reply in rec.wav" HEARD=' '
fails early "d1 ended before relay-2 was a candidate" VOICE_DRAINS=1 SHORT=d1
fails drained "d1-after did not go through relay-2" VOICE_DRAINS=1 DRAINED=192.0.2.11:1010
fails drained-elsewhere "d1-after did not go through relay-2" VOICE_DRAINS=1 DRAINED=192.0.2.12:2010
fails killed "f1-after did not go through relay-2" VOICE_KILLS=1 KILLED=192.0.2.11:3010
fails ssrc "ssrc: the packets of the new SSRC did not all get to the gateway" CAPTURED=1
echo "voice_test.sh: ok"
