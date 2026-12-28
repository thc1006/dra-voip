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

# Usage: KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/x02lab.sh OUT_DIR 3<LAB_LOCK
#
# X02 on the lab, on the G2 path that hack/lab/g3.sh installed with
# load-uas and one block of 256 media ports on worker-a: 1, 10 and then 50
# calls at once, all through relay-1. 1, 2 and 2 of them are oracle calls
# of 30 s. SIPp places the others before them from ua-1 to ua-2, each
# held X02_HOLD s (240 by default) with RTP that ua-2 echoes. relay-1's
# sessions, from its RTPengine log, and the UDP sockets of the block in
# worker-a's network namespace, which is relay-1's, are looked at while
# the oracle calls run and once more when all calls of the step ended:
# OUT_DIR/looks.jsonl has every look, step-TOTAL.json the step. OUT_DIR
# gets what go run ./test/e2e/g3/cmd/judge X02 OUT_DIR reads.

# The words of wait_for expand there, and lib.sh sets a and state.
# shellcheck disable=SC2016,SC2154
set -o errexit -o nounset -o pipefail

out=$(realpath -e "$1") stage=${STAGE:?} root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
# shellcheck source=hack/lab/lib.sh
. "$root/hack/lab/lib.sh"
oracle=$root/test/media/oracle/approved/d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae.json

# sipp_stat COLUMN prints COLUMN of the last row of the step's SIPp statistics.
sipp_stat() {
  on "$ua1" "cat /tmp/load/stat-$n.csv" </dev/null |
    awk -F';' -v c="$1" 'NR == 1 { for (i = 1; i <= NF; i++) if ($i == c) k = i } END { print $k }'
}

# sessions prints how many calls relay-1 got an offer and no delete of.
sessions() {
  k logs -n voip-ns1 relay-1 -c relay |
    sed -nE "s#^\[[0-9.]+\] [A-Z]+: \[([^]/]+)[^]]*\]: \[control\] Received command '(offer|delete)'.*#\2 \1#p" |
    awk '{ last[$2] = $1 } END { for (c in last) if (last[c] == "offer") n++; print n + 0 }'
}
# sockets prints how many UDP sockets the block has. PROC_ROOT keeps ss
# off sock_diag, which would load kernel modules.
sockets() {
  on "$a" 'PROC_ROOT=/proc ss -uanH' </dev/null | awk -v f="$first" -v l="$last" \
    '{ p = $4; sub(/.*:/, "", p); if (p + 0 >= f && p + 0 <= l) n++ } END { print n + 0 }'
}
# look prints relay-1's sessions and the block's sockets as JSON.
look() {
  local s u
  s=$(sessions) || return
  u=$(sockets) || return
  jq -nc --arg at "$(date -u +%FT%T.%3NZ)" --argjson step "$n" --argjson s "$s" --argjson u "$u" \
    '{at: $at, step: $step, sessions: $s, mediaSockets: $u}' | tee -a "$out/looks.jsonl"
}

# step TOTAL ORACLE_CALLS VARIANT_WORDS... runs one step of the ladder.
# What cannot be read is null in its file.
step() {
  local n=$1 calls=$2 load=$(($1 - $2)) rc=0 before=0 after=0 ok=0 exited=0 seen
  shift 2
  log "step $n: $load of SIPp's calls, $calls of the oracle's"
  # RTPengine keeps the last step's ports for its delete-delay, 30 s.
  wait_for 60 'u=$(sockets) && ((u == 0))' || true
  if ((load)); then
    sipp_ua "$ua1" "uac-$n" 10.77.0.21 10.77.0.10:5060 -sf uac.xml -key callee 10.77.0.22:5070 -set media 7 \
      -cid_str "x02-$n-%u@%s" -m "$load" -l "$load" -r 10 -rp 1000 -d "$((hold * 1000))" \
      -trace_stat -stf "stat-$n.csv" -fd 1 -trace_rtp_rtt -rtp_rtt_file "rtt-$n.csv" -rtp_rtt_interval 0
    wait_for 60 '(($(sipp_stat CurrentCall) == load))' || true
    before=$(sipp_stat CurrentCall) || before=
  fi
  g2_call "step-$n" 30s "$@" -purpose check -oracle "$oracle" </dev/null &
  call=$!
  while kill -0 "$call" 2>/dev/null; do look >/dev/null || log "no look at relay-1"; sleep 2; done
  wait "$call"
  call=
  ((load == 0)) || after=$(sipp_stat CurrentCall) || after=
  "$stage/bin/g0run" judge -dir "$out/step-$n" -oracle "$oracle" >"$out/step-$n.judge" 2>&1 || rc=$?
  if ((load)); then
    exited=$(on "$ua1" "sudo podman wait dravoip-load-uac-$n" </dev/null) || exited=
    sipp_answers
    ok=$(sipp_stat 'SuccessfulCall(C)') || ok=
    on "$ua1" "cat /tmp/load/rtt-$n.csv" </dev/null >"$out/rtt-$n.csv" || log "no rtt-$n.csv"
    on "$ua1" "cat /tmp/load/stat-$n.csv" </dev/null >"$out/stat-$n.csv" || log "no stat-$n.csv"
  fi
  seen=$(look) || seen=null
  jq -s --argjson n "$n" --argjson calls "$calls" --argjson load "$load" --argjson before "${before:-null}" --argjson after "${after:-null}" \
    --argjson ok "${ok:-null}" --argjson exited "${exited:-null}" --argjson rc "$rc" --argjson ports "$((last - first + 1))" --argjson end "$seen" '
    def ports: if . then {sessions, mediaSockets} else null end;
    def derived: if . then {callsInDeleteDelay: (.mediaSockets / 4 - .sessions), freePortPairs: (($ports - .mediaSockets) / 2)} else null end;
    # The last look, $end, came after the calls.
    (map(select(.step == $n and . != $end)) | max_by([.sessions, .mediaSockets])) as $during |
    {total: $n, oracleCalls: $calls, sippCalls: $load, sippBefore: $before, sippAfter: $after, sippSuccessful: $ok, sippExit: $exited,
      oracleExit: $rc, blockPorts: $ports, during: ($during | ports), after: ($end | ports),
      derived: {callsInDeleteDelayFrom: "4 UDP ports a call", during: ($during | derived), after: ($end | derived)}}' \
    "$out/looks.jsonl" >"$out/step-$n.json"
}

call=
# g2_call runs in a subshell; its g0run holds the lab lock on fd 3.
# shellcheck disable=SC2329 # the trap calls it
finish() { [[ -z $call ]] || { pkill -TERM -P "$call"; wait "$call"; } 2>/dev/null || true; }
trap finish EXIT

# SIPp's calls must outlast the oracle calls, from g0run's start to its end.
hold=${X02_HOLD:-240}
sipp_vms
g2_relay voip-ns1 relay-1 worker-a
read -r first last < <(k get endpointownerships -o json | jq -r '.items[].spec.blocks[] | "\(.mediaFirst) \(.mediaLast)"')
step 1 1 -case M01
step 10 2 -case crosstalk -variant same-relay
step 50 2 -case crosstalk -variant same-relay
log "done"
