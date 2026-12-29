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

# callslib.sh has the calls of B01 and B02 on the lab, for a driver that
# has sourced hack/lab/lib.sh and set root, out and stage. Scripted UAs place
# them in both arms: one call between ua-a and ua-b that runs on, and
# probe calls between ua-c and ua-d.

# shellcheck disable=SC2154 # the driver sets root, out and stage, lib.sh build
held='' probing=''
# A driver may set further options of sipcase lab for the call that runs on
# and for the probes, such as a login.
call_to=() probe_to=()
# A probe call lasts probe_s seconds; the other two limit probes_through.
probe_s=2 probes_most=${B02_PROBES:-30} probes_limit=${B02_LIMIT:-780}

sipcase() { "$stage/bin/sipcase" lab -ssh "$build/ssh" -sipua "$stage/bin/sipua" "$@"; }

call_up() { jq -se 'any(.[]; .id == "call" and (.result | startswith("SIP/2.0 200")))' "$out/call/live/ua-a/steps.jsonl"; }

# call_start places the call that runs on into OUT/call, and returns once
# it is answered.
call_start() {
  echo '[{"id": "call", "action": "invite"}, {"id": "end", "action": "bye", "file": "/triggers/bye", "timeout": "30m"}]' >"$out/call-script.json"
  sipcase -a "$out/call-script.json" -out "$out/call" "${call_to[@]}" -limit 30m >"$out/call.log" 2>&1 &
  held=$!
  wait_for 60 call_up
}

# call_end ends that call with its caller's BYE. OUT/call/until gets the
# time just before that, and OUT/call.exit sipcase's status.
call_end() {
  local rc=0
  date -u +%FT%T.%NZ >"$out/call/until"
  touch "$out/call/triggers/bye"
  wait "$held" || rc=$?
  held=''
  echo "$rc" >"$out/call.exit"
}

# probes_start PERIOD places a call of probe_s into OUT/probes/N every PERIOD
# seconds, or as soon as the one before it has ended when that took
# longer, until probes_end. OUT/probes.tsv lists each by N and its start.
probes_start() {
  printf '[{"id": "call", "action": "invite"}, {"id": "end", "action": "bye", "delay": "%ds"}]\n' "$probe_s" >"$out/probe-script.json"
  : >"$out/probes.tsv"
  (
    n=0 next=$SECONDS
    while [[ ! -e $out/probes-end ]]; do
      n=$((n + 1)) next=$((next + $1))
      printf '%d\t%s\n' "$n" "$(date -u +%FT%T.%NZ)" >>"$out/probes.tsv"
      sipcase -a-ua ua-c -b-ua ua-d -a "$out/probe-script.json" -out "$out/probes/$n" \
        -beside "$(<"$out/call/run-id")" "${probe_to[@]}" -limit 45s >>"$out/probes.log" 2>&1 || true
      if ((SECONDS >= next)); then next=$SECONDS; else sleep "$((next - SECONDS))"; fi
    done
  ) &
  probing=$!
}

# probes_through AFTER ARGS... returns once the probes have gone on for
# AFTER seconds and one of them has passed through the added relay, as
# cmd/expansion with ARGS finds it. Kamailio picks a call's relay by its
# Call-ID, so the probes may miss that relay for a while. It gives up after
# B02_PROBES further probes, 30 by default, or B02_LIMIT seconds, 780 by
# default. To fail a run the judge needs 30 probes, or the last one placed
# 600 s after the relay was Ready, and sipcase can take 170 s to wait for
# and stop one.
# expansion exits with 1 while a probe is under way.
probes_through() {
  local most end=$((SECONDS + probes_limit)) after=$1
  shift
  most=$(($(wc -l <"$out/probes.tsv") + probes_most))
  sleep "$after"
  until (cd "$root" && go run ./test/e2e/g3/cmd/expansion "$@" 2>/dev/null || true) | jq -e .first >/dev/null; do
    if (($(wc -l <"$out/probes.tsv") >= most || SECONDS >= end)); then
      log "no probe call has passed through the added relay"
      return 0
    fi
    sleep 5
  done
}

# probes_end returns once the last probe has ended.
probes_end() {
  touch "$out/probes-end"
  wait "$probing"
  probing=''
}

# calls_stop ends the calls of a run that failed. sipcase stops its UAs
# and removes their containers on TERM.
calls_stop() {
  local p
  touch "$out/probes-end"
  for p in $probing $held; do
    pkill -TERM -x -P "$p" sipcase || true
    wait "$p" || true
  done
  probing='' held=''
}
