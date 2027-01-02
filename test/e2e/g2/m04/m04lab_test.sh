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

# m04lab_test.sh checks m04lab.sh's refusals, which come before it
# touches the lab, that a locked lab exits 75, that a run stopped during
# call A stops call A's g0run and the samplers, which never hold the lab's
# lock, that a run stopped early is judged, that evidence is read again
# when it fails after the calls, and that new calls are placed until
# relay-3 carries one, 30 at most.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../.." && pwd)
T=$(mktemp -d)
holder=
trap '[[ -z $holder ]] || kill "$holder"; rm -rf "$T"' EXIT
# shellcheck source=hack/lib/selftest.sh
source "$root/hack/lib/selftest.sh"
export HOME=$T/home LAB_STATE=$T/state
mkdir -p "$HOME" "$T/stage/bin" "$T/state/builds/b1" "$T/state/bin/current"
echo b1 >"$T/state/current"
cp "$root/hack/lab/lib.sh" "$root/hack/lab/previous-logs.sh" "$root/hack/lab/relayident.sh" "$T/stage/"

# m04lab [ARG...] runs m04lab.sh with its stdin closed and puts its exit
# status in rc. Its logged steps are read from OUT/steps.txt: the tee that
# copies its stderr to T/out may still be writing after it exits.
m04lab() {
  rc=0
  [[ ! -e $T/stage/SHA256SUMS ]] || (cd "$T/stage" && find . -type f ! -name SHA256SUMS -printf '%P\0' | xargs -0 sha256sum >"$T/sums" && cp "$T/sums" SHA256SUMS)
  timeout -k 5 60 "$root/test/e2e/g2/m04/m04lab.sh" "$@" >"$T/out" 2>&1 </dev/null || rc=$?
}

for args in "" "$T/stage" "$T/stage $T/run extra"; do
  # shellcheck disable=SC2086 # the words are the arguments
  m04lab $args
  if ((rc != 2)) || ! grep -q '^usage: m04lab.sh ' "$T/out" || [[ -e $T/run ]]; then
    fail "m04lab.sh $args: exit $rc, $(cat "$T/out")"
  fi
done
DEMO_SEED=0 m04lab "$T/stage" "$T/run"
if ((rc != 2)) || ! grep -q 'DEMO_SEED 0 is not a positive integer' "$T/out" || [[ -e $T/run ]]; then
  fail "seed 0: exit $rc, $(cat "$T/out")"
fi
M04_STOP_SECONDS=0 m04lab "$T/stage" "$T/run"
if ((rc != 2)) || ! grep -q 'M04_STOP_SECONDS 0 is not a positive integer' "$T/out" || [[ -e $T/run ]]; then
  fail "stop 0: exit $rc, $(cat "$T/out")"
fi
M04_PURPOSE=robustness m04lab "$T/stage" "$T/run"
if ((rc != 2)) || ! grep -q 'M04_PURPOSE robustness is not check or formal' "$T/out" || [[ -e $T/run ]]; then
  fail "purpose robustness: exit $rc, $(cat "$T/out")"
fi

# A formal run needs its oracle and its plan.
echo oracle >"$T/oracle.json"
echo plan >"$T/plan.json"
for v in M04_ORACLE=$T/oracle.json M04_PLAN=$T/plan.json; do
  export M04_PURPOSE=formal "${v?}"
  m04lab "$T/stage" "$T/run"
  unset M04_PURPOSE "${v%%=*}"
  if ((rc != 2)) || ! grep -q 'a formal run needs the files M04_ORACLE and M04_PLAN' "$T/out" || [[ -e $T/run ]]; then
    fail "formal with only $v: exit $rc, $(cat "$T/out")"
  fi
done

M04_LOAD=1 M04_WORKERB=1 m04lab "$T/stage" "$T/run"
if ((rc != 2)) || ! grep -q 'M04_LOAD and M04_WORKERB exclude each other' "$T/out" || [[ -e $T/run ]]; then
  fail "both variants: exit $rc, $(cat "$T/out")"
fi

# A stage without the M04 tools: m04lab.sh names the first missing one.
for b in m04 dra-voip-plan g0run nftrules; do
  m04lab "$T/stage" "$T/run"
  if ((rc != 2)) || ! grep -q "bin/$b is missing" "$T/out" || [[ -e $T/run ]]; then
    fail "no bin/$b: exit $rc, $(cat "$T/out")"
  fi
  printf '#!/bin/sh\n' >"$T/stage/bin/$b"
  chmod +x "$T/stage/bin/$b"
done
printf '#!/bin/sh\necho "$*" >>"%s/seq"\n' "$T" >"$T/stage/bin/path"
chmod +x "$T/stage/bin/path"

# labctl revert succeeds, but another process holds the lab lock.
printf '#!/bin/sh\nexit 0\n' >"$T/state/bin/current/labctl"
chmod +x "$T/state/bin/current/labctl"
timeout -k 5 60 flock "$HOME/.dra-voip-lab.lock" sleep 60 &
holder=$!
for _ in $(seq 50); do
  flock -n "$HOME/.dra-voip-lab.lock" true || break
  sleep 0.1
done
! flock -n "$HOME/.dra-voip-lab.lock" true || fail "the holder did not take the lab lock in 5 s"
m04lab "$T/stage" "$T/run"
if ((rc != 75)) || ! grep -q 'the lab is locked' "$T/run/steps.txt" || [[ -e $HOME/dra-voip-remote/QUIET ]]; then
  fail "a held lab lock: exit $rc, $(cat "$T/out")"
fi
kill "$holder"
wait "$holder" || true
holder=

# A run that stops while call A is placed: relay-1 never carries it, and
# finish stops call A's g0run, which takes a second to stop, before the
# evidence.
mkdir -p "$T/bin"
# The watch goes on until it is stopped, and so do the counts, for which the
# fake on runs this too.
# shellcheck disable=SC2016 # the fake's own expansion
printf '#!/bin/sh\ncase "$*" in *watch* | counts) ;; *) exit ;; esac\necho $$ >>"%s/samplers.pid"\n[ ! -e /proc/$$/fd/9 ] || echo "$*" >>"%s/locked"\nexec sleep 60\n' "$T" "$T" >"$T/bin/kubectl"
# shellcheck disable=SC2016 # the fake's own expansion
printf '#!/bin/sh\necho $$ >"%s/g0run.pid"\ntrap "sleep 1; touch %s/g0run.stopped; exit 0" TERM\nfor _ in $(seq 600); do sleep 0.1; done\n' "$T" "$T" >"$T/stage/bin/g0run"
chmod +x "$T/bin/kubectl" "$T/stage/bin/g0run"
echo c0ffee >"$T/stage/commit"
echo '{"items": [{"metadata": {"name": "r1", "namespace": "voip-ns1"}, "spec": {"claimUID": "uid-relay-1", "block": "b1", "blocks": [{"name": "b1", "kamailioSetID": 1}]}},
  {"metadata": {"name": "r2", "namespace": "voip-ns2"}, "spec": {"claimUID": "uid-relay-2", "block": "b3", "blocks": [{"name": "b3", "kamailioSetID": 3}]}},
  {"metadata": {"name": "r3", "namespace": "voip-ns2"}, "spec": {"claimUID": "uid-relay-3", "block": "b2", "blocks": []}}]}' >"$T/k.json"
# The number of the new call that relay-3 carries.
echo 1 >"$T/carries"
cat >>"$T/stage/lib.sh" <<SH
# The fakes of m04lab_test.sh: a lab that installs nothing.
k() { case \$* in *"logs -n "*" relay-3 "*) [[ ! -e \$out/call-n\$(cat "$T/carries").exit ]] || echo "Confirmed peer address" ;; *"cat /cfg/g2.cfg") echo read >>"$T/seq"; [[ ! -e $T/no-cfg || ! -e \$out/record/g2 ]] && echo debug=2 ;; *"kamcmd cfg.get"*) echo "\${*: -1} 2" ;; *logs*dra-voip-node-1*) echo cut; [[ ! -e $T/no-log ]] ;; *"get relays -n voip-ns1"* | *"get pods -n voip-ns1"*) jq '.items |= map(select(.metadata.namespace == "voip-ns1"))' "$T/k.json" ;; *"get pods -A -o json"*) if [[ -e $T/no-pods && -e \$out/call-n\$(cat "$T/carries").exit ]]; then rm "$T/no-pods"; return 1; fi; cat "$T/k.json" ;; *"get nodes -o json") echo read >>"$T/evidence"; cat "$T/k.json" ;; *jsonpath*) [[ -e $T/g0run.stopped ]] && echo stopped >"$T/at-evidence" || echo running >"$T/at-evidence"; echo dra-voip-node-1 worker-a ;; *"endpointownership r1 "*) jq '.items[0]' "$T/k.json" ;; *) cat "$T/k.json" ;; esac; }
on() { case \$2 in *"nft list counter"*) kubectl counts ;; *endpoint.json*) [[ ! -e /proc/\$BASHPID/fd/9 ]] || echo sample >>"$T/locked" ;; *journal/uid-relay-3/*) echo cut; return 1 ;; *journal/*) echo "\$2" ;; esac; }
g2_images() { NODE=n; }
g2_manifests() { :; }
g2_chart() { [[ ! -e $T/no-chart ]]; }
g2_kamailio() { :; }
g2_blocks() { echo blocks >>"$T/seq"; }
g2_relay() { echo "\$2" >>"$T/seq"; echo "\$candidate_s" >"$T/candidate_s"; echo "\$*" >>"$T/relays"; declare -gA uids; uids[\$2]=uid-\$2; [[ ! -e $T/no-\$2 ]]; }
drained() { [[ ! -e $T/no-drain ]] || exit 75; log "remote jobs drained"; }
wait_for() { until [[ -s $T/g0run.pid ]]; do sleep 0.1; done; log "not within \$1 s: \$2"; return 1; }
call_media() { wait_for 1080 "\$2"; }
SH
# shellcheck disable=SC2016 # the fake's own expansion
printf '#!/bin/sh\n[ "$1" != plan ] || { echo "{\\"records\\": [{\\"blocks\\": [{\\"name\\": \\"b2\\"}]}]}"; exit 0; }\necho INVALID\nexit 1\n' >"$T/stage/bin/m04"
touch "$T/no-log"
PATH=$T/bin:$PATH m04lab "$T/stage" "$T/stopped"
rm "$T/no-log"
g=$(cat "$T/g0run.pid" 2>/dev/null || true)
if ((rc != 1)) || ! grep -q 'relay-1 carried no media of call A' "$T/stopped/steps.txt" || [[ -z $g ]] || kill -0 "$g" 2>/dev/null ||
  [[ $(cat "$T/at-evidence" 2>/dev/null) != stopped ]]; then
  fail "call A placed at the stop: exit $rc, g0run ${g:-not started}, at the evidence $(cat "$T/at-evidence" 2>/dev/null), $(cat "$T/out")"
  [[ -z $g ]] || kill "$g" 2>/dev/null || true
fi

# judged NAME WHY RELAY BLOCK: run NAME wrote why it stopped, and its
# verdict to run.json.
judged() {
  if ! jq -e --arg why "$2" --arg relay "$3" --arg block "$4" '.why == $why and .relay == $relay and .block == $block' "$T/$1/stopped.json" >/dev/null ||
    ! jq -e '.verdict == "INVALID" and .callAExit == null' "$T/$1/run.json" >/dev/null || [[ $(cat "$T/$1/verdict.txt") != INVALID ]]; then
    fail "$1: exit $rc, $(cat "$T/$1/stopped.json" "$T/$1/run.json" "$T/out")"
  fi
}
judged stopped "stopped after: relay-1 carried no media of call A" "" ""
[[ ! -e $T/locked ]] || fail "samplers with the lab's lock: $(sort -u "$T/locked")"
# sampled NAME: run NAME had started its samplers and has stopped them.
sampled() {
  local pids
  mapfile -t pids <"$T/samplers.pid"
  rm "$T/samplers.pid"
  for _ in $(seq 50); do
    kill -0 "${pids[@]}" 2>/dev/null || return 0
    sleep 0.1
  done
  kill "${pids[@]}" 2>/dev/null || true
  fail "$1: a sampler still ran after the run"
}
sampled stopped
steps=$(wc -l <"$T/stopped/steps.txt")
PATH=$T/bin:$PATH m04lab "$T/stage" "$T/stopped"
if ((rc != 2)) || ! grep -q 'holds a run already' "$T/out" || [[ $(wc -l <"$T/stopped/steps.txt") != "$steps" ]]; then
  fail "a second run into the same OUT: exit $rc, $(cat "$T/out")"
fi
[[ ! -e $T/stopped/summary/node-worker-a.log ]] || fail "a log that kubectl did not read whole was kept"
for f in nodes relays pods resourceslices; do
  [[ -s $T/stopped/$f.json ]] || fail "a stopped run has no $f.json"
done

# A formal run on a stage without SHA256SUMS stops before the revert.
PATH=$T/bin:$PATH M04_PURPOSE=formal M04_ORACLE=$T/oracle.json M04_PLAN=$T/plan.json m04lab "$T/stage" "$T/unlisted"
if ((rc != 1)) || [[ -e $T/unlisted/run.json ]] || ! grep -q 'the stage does not match its SHA256SUMS' "$T/unlisted/steps.txt"; then
  fail "formal, a stage without SHA256SUMS: exit $rc, $(cat "$T/out")"
fi
touch "$T/stage/SHA256SUMS" # from here on m04lab keeps it right

for c in "chart|stopped after: remote jobs drained|" "relay-1|relay-1 did not come up|relay-1"; do
  IFS='|' read -r step why relay <<<"$c"
  touch "$T/no-$step"
  PATH=$T/bin:$PATH M04_PURPOSE=formal M04_ORACLE=$T/oracle.json M04_PLAN=$T/plan.json m04lab "$T/stage" "$T/$step"
  rm "$T/no-$step"
  ((rc == 1)) || fail "no $step: exit $rc"
  judged "$step" "$why" "$relay" ""
  [[ $(jq -c '[.purpose, .oracle]' "$T/$step/run.json") == '["formal",true]' ]] || fail "no $step: run.json $(cat "$T/$step/run.json")"
done
touch "$T/no-drain"
PATH=$T/bin:$PATH m04lab "$T/stage" "$T/undrained"
rm "$T/no-drain"
if ((rc != 75)) || [[ -e $T/undrained/verdict.txt ]]; then fail "remote jobs that do not drain: exit $rc, $(cat "$T/out")"; fi
printf '#!/bin/sh\nexit 1\n' >"$T/state/bin/current/labctl"
PATH=$T/bin:$PATH m04lab "$T/stage" "$T/unreverted"
printf '#!/bin/sh\nexit 0\n' >"$T/state/bin/current/labctl"
((rc == 1)) || fail "a failed revert: exit $rc"
judged unreverted "revert failed" "" ""
[[ ! -e $T/unreverted/pods.json ]] || fail "a failed revert: the lab was read"

# relay-1 carries call A; then block b2 is not Available, or relay-3 does
# not come up.
cp "$T/stage/lib.sh" "$T/lib.sh"
cat >>"$T/stage/lib.sh" <<SH
sleep() { command sleep 0.1; }
wait_for() { [[ \$2 != available* || ! -e $T/no-b2 ]]; }
SH
for c in "b2|block b2 did not become Available||b2" "relay-3|relay-3 did not come up|relay-3|"; do
  IFS='|' read -r step why relay block <<<"$c"
  touch "$T/no-$step"
  PATH=$T/bin:$PATH m04lab "$T/stage" "$T/$step"
  rm "$T/no-$step"
  ((rc == 1)) || fail "no $step: exit $rc"
  judged "$step" "$why" "$relay" "$block"
  [[ -s $T/$step/summary/node-worker-a.log ]] || fail "no $step: the node's log is missing"
  grep -q journal/uid-relay-1/ng.journal "$T/$step/ng-relay-1.journal" || fail "no $step: relay-1's journal is missing"
done
[[ ! -e $T/relay-3/ng-relay-3.journal ]] || fail "a journal that was not read whole was kept"
[[ $(jq -r .claim "$T/relay-3/stopped.json") == uid-relay-3 ]] || fail "stopped.json lacks relay-3's claim"
[[ $(cat "$T/candidate_s") == 600 ]] || fail "relay-3's set gets $(cat "$T/candidate_s") s"

# After the calls, evidence fails once: finish reads it again, and the run
# is not one that stopped early.
printf '#!/bin/sh\nexit 0\n' >"$T/stage/bin/g0run"
touch "$T/no-pods"
PATH=$T/bin:$PATH m04lab "$T/stage" "$T/late"
if ((rc != 1)) || [[ -e $T/no-pods || -e $T/late/stopped.json || ! -s $T/late/pods.json ]] || ! jq -e '.verdict == "INVALID" and .callAExit == 0' "$T/late/run.json" >/dev/null; then
  fail "evidence that fails once after the calls: exit $rc, $(cat "$T/late/run.json" "$T/out")"
fi
# Without g2.cfg at the end the run is judged all the same.
touch "$T/no-cfg"
PATH=$T/bin:$PATH m04lab "$T/stage" "$T/unread"
rm "$T/no-cfg"
if ! grep -q 'g2.cfg was not read back at the end' "$T/unread/steps.txt" || [[ -e $T/unread/stopped.json || ! -s $T/unread/verdict.txt ]]; then
  fail "no g2.cfg at the end: exit $rc, $(cat "$T/out")"
fi
# A run that ends well reads its evidence once.
rm "$T/evidence" "$T/seq"
PATH=$T/bin:$PATH m04lab "$T/stage" "$T/whole"
sampled whole
[[ $(jq -c '[.purpose, .oracle]' "$T/whole/run.json") == '["check",false]' && -s $T/whole/kamailio-pod-at-call.json ]] || fail "a whole run without M04_PURPOSE: run.json $(cat "$T/whole/run.json")"
[[ $(paste -sd, "$T/seq") == "read,blocks,relay-1,relay-3,read,cfg-reads $T/whole" ]] || fail "a whole run: the reads of g2.cfg: $(cat "$T/seq")"
for at in g2-start g2; do
  [[ $(cat "$T/whole/record/$at/kamailio/cfg-get.txt") == "core.debug 2" ]] || fail "a whole run: no settings in $at"
done
[[ $(cat "$T/evidence") == read ]] || fail "a whole run read its evidence $(wc -l <"$T/evidence") times"
[[ $(jq -r .variant "$T/whole/run.json") == main && ! -e $T/whole/ng-relay-2.journal ]] || fail "a whole run: run.json $(cat "$T/whole/run.json"), $(ls "$T/whole")"

# The calls end with the one that relay-3 carries, or with the 30th.
for c in "12 12" "31 30"; do
  read -r at last <<<"$c"
  echo "$at" >"$T/carries"
  d=$T/carries-$at
  PATH=$T/bin:$PATH m04lab "$T/stage" "$d"
  exits=("$d"/call-n*.exit)
  if ((${#exits[@]} != last)) || [[ ! -e $d/call-n$last.exit || ! -s $d/verdict.txt ]]; then
    fail "relay-3 carries call $at: exit $rc, ${#exits[@]} new calls, want $last: $(cat "$T/out")"
  fi
done
echo 1 >"$T/carries"

# In the worker-b variant the block goes to relay-2's record on worker-b.
for b in g0run dra-voip-plan; do printf '#!/bin/sh\necho "$@"\n' >"$T/stage/bin/$b"; done
# shellcheck disable=SC2016 # the fake's own expansion
printf 'on() { echo "$1 $2"; }\n' >>"$T/stage/lib.sh"
rm "$T/relays"
PATH=$T/bin:$PATH M04_WORKERB=1 m04lab "$T/stage" "$T/worker-b"
w=$T/worker-b
[[ $(jq -r .variant "$w/run.json") == worker-b && $(cat "$w/variant.txt") == worker-b ]] || fail "worker-b: exit $rc, run.json $(cat "$w/run.json"), $(cat "$T/out")"
[[ $(paste -sd, "$T/relays") == "voip-ns1 relay-1 worker-a,voip-ns2 relay-2 worker-b,voip-ns2 relay-3 worker-b" ]] || fail "worker-b: the relays: $(cat "$T/relays")"
grep -q -- '^lab m01 .* -duration 200s$' "$w/call-a.log" || fail "worker-b: call A: $(cat "$w/call-a.log")"
[[ $(jq -r .spec.claimUID "$w/before/relayepoch-2.json") == uid-relay-2 && -s $w/before/claim-2.json ]] || fail "worker-b: $(ls "$w/before")"
grep -q -- '-record r2 ' "$w/add-block.txt" || fail "worker-b: add-block: $(cat "$w/add-block.txt")"
[[ -e $w/nft-worker-b-added.batch && ! -e $w/nft-worker-a-added.batch ]] || fail "worker-b: $(ls "$w")"
for f in relays pods; do
  [[ $(jq '[.items[] | select(.metadata.namespace == "voip-ns2")] | length' "$w/$f.json") == 2 ]] || fail "worker-b: $f.json lacks voip-ns2: $(cat "$w/$f.json")"
done
[[ $(cat "$w"/ng-relay-{1,2,3}.journal) == "10.78.0.11 sudo cat /var/lib/dra-voip/journal/uid-relay-1/ng.journal
10.78.0.12 sudo cat /var/lib/dra-voip/journal/uid-relay-2/ng.journal
10.78.0.12 sudo cat /var/lib/dra-voip/journal/uid-relay-3/ng.journal" ]] || fail "worker-b: the journals: $(cat "$w"/ng-relay-*.journal)"
touch "$T/no-relay-2"
PATH=$T/bin:$PATH M04_WORKERB=1 m04lab "$T/stage" "$T/relay-2"
rm "$T/no-relay-2"
jq -e '.why == "relay-2 did not come up" and .relay == "relay-2" and .claim == "uid-relay-2"' "$T/relay-2/stopped.json" >/dev/null ||
  fail "worker-b, no relay-2: exit $rc, $(cat "$T/relay-2/stopped.json" "$T/out")"

# A formal run places call A and the new calls as formal runs of its variant
# under netem, a check with an oracle as checks of M01.
PATH=$T/bin:$PATH DEMO_SEED=7 M04_PURPOSE=formal M04_ORACLE=$T/oracle.json M04_PLAN=$T/plan.json M04_SERIES=2 M04_ATTEMPT=3 m04lab "$T/stage" "$T/formal"
PATH=$T/bin:$PATH DEMO_SEED=7 M04_ORACLE=$T/oracle.json m04lab "$T/stage" "$T/oracle"
for c in "formal|-case M04 -variant main -purpose formal -oracle $T/oracle.json -seed 7 -plan $T/plan.json -series 2 -attempt 3 -netem-delay-ms 150 -netem-jitter-ms 70" \
  "oracle|-case M01 -purpose check -oracle $T/oracle.json -seed 7"; do
  IFS='|' read -r d words <<<"$c"
  for call in call-a call-n1; do
    [[ $(cat "$T/$d/$call.log") == "lab variant $words -state "* ]] || fail "$d: $call: $(cat "$T/$d/$call.log")"
  done
  jq -e .oracle "$T/$d/run.json" >/dev/null || fail "$d: run.json $(cat "$T/$d/run.json")"
done

# The load variant: SIPp calls from ua-1 to ua-2 through the addition.
PATH=$T/bin:$PATH M04_LOAD=1 m04lab "$T/stage" "$T/load"
if ((rc != 2)) || ! grep -q "has no load/ with SIPp's scenarios" "$T/out" || [[ -e $T/load ]]; then
  fail "load, a stage without SIPp: exit $rc, $(cat "$T/out")"
fi
mkdir "$T/stage/load"
echo uac >"$T/stage/load/uac.xml"
cat >>"$T/stage/lib.sh" <<SH
on() {
  echo "\$1 \$2" | tee -a "$T/on"
  [[ \$2 =~ load-(ua.) ]] || return 0
  local name=\${BASH_REMATCH[1]}
  case \$2 in
  *"podman run"*)
    [[ \$name != uac || ! -e $T/uac-fails ]] || return 1
    rm -f "$T/ended-\$name"
    until [[ -e $T/ended-\$name ]]; do sleep 0.1; done
    command sleep 0.5 # SIPp ends some time after its signal
    ;;
  *"podman kill"*)
    if rm "$T/kill-fails-once" 2>/dev/null || [[ -e $T/kill-fails ]]; then return 1; fi
    touch "$T/ended-\$name"
    ;;
  esac
}
put() { echo "put \$1 \${2##*/}" >>"$T/on"; }
sipp_load() { echo "sipp_load \$1" >>"$T/on"; [[ ! -e $T/no-sipp ]] && echo sipp:1; }
g2_manifests() { echo "\$media_ports" >"$T/media_ports"; }
SH
# shellcheck disable=SC2016 # the fake's own expansion
printf '#!/bin/sh\n[ "$1" != plan ] || { echo "{\\"records\\": [{\\"blocks\\": [{\\"name\\": \\"b2\\"}]}]}"; echo plan >>"%s/on"; exit 0; }\necho "$@" >>"%s/judged"\necho INVALID\nexit 1\n' "$T" "$T" >"$T/stage/bin/m04"
PATH=$T/bin:$PATH M04_LOAD=1 DEMO_SEED=7 m04lab "$T/stage" "$T/load"
l=$T/load
[[ $(jq -r .variant "$l/run.json") == load && $(cat "$l/variant.txt" "$l/load/prefix.txt" "$l/load/rc.txt") == $'load\n7-m04load-\nuac 0 uas 0' ]] || fail "load: exit $rc, $(cat "$l/run.json" "$T/out")"
[[ $(cat "$T/media_ports") == 3072 && $(cat "$T/judged") == "judge -load $l" ]] || fail "load: ports $(cat "$T/media_ports"), judge $(cat "$T/judged")"
[[ $(awk '$2 == "SIPp" || $2 == "relay-1" {printf " %s", $2}' "$l/steps.txt") == " SIPp relay-1" ]] || fail "load, SIPp not put before relay-1: $(cat "$l/steps.txt")"
# The UAS and the UAC start at once, in either order. Until SIPp has ended its
# signal is asked for again.
sed -n 's/^\(10[^ ]*\) sudo podman run .* load-ua. .*sipp:1.*/\1 runs SIPp/p; /nft -f\|^plan\|^put\|^sipp_load\|podman kill\|stat.csv/p' "$T/on" |
  sed '/runs SIPp/s/^[^ ]* //' | awk '!/podman kill/ || $0 != last; {last = $0}' >"$T/load-steps"
diff - "$T/load-steps" <<'EOF' || fail "load: the steps"
put 10.78.0.21 uac.xml
put 10.78.0.21 uas.xml
sipp_load 10.78.0.21
put 10.78.0.22 uac.xml
put 10.78.0.22 uas.xml
sipp_load 10.78.0.22
runs SIPp
runs SIPp
plan
10.78.0.11 sudo nft -f -
10.78.0.21 [ -e /tmp/load/uac.told ] || { sudo timeout -k 5 10 podman kill --signal USR1 load-uac && touch /tmp/load/uac.told; }
10.78.0.22 [ -e /tmp/load/uas.told ] || { sudo timeout -k 5 10 podman kill --signal TERM load-uas && touch /tmp/load/uas.told; }
10.78.0.21 cat /tmp/load/stat.csv
EOF
grep -q -- ' sipp -i 10.77.0.23 .* 10.77.0.10:5060 -key callee 10.77.0.24:5060 .* -cid_str 7-m04load-%u@%s .* -r 32 ' "$l/load/uac.out" || fail "load: the UAC: $(cat "$l/load/uac.out")"
# A UA VM without the stage's SIPp ends the run before the block is added.
touch "$T/no-sipp"
: >"$T/on"
PATH=$T/bin:$PATH M04_LOAD=1 m04lab "$T/stage" "$T/no-image"
rm "$T/no-sipp"
if ((rc != 1)) || grep -q '^plan\|podman run' "$T/on"; then fail "load, no SIPp on ua-1: exit $rc, $(cat "$T/on")"; fi
touch "$T/uac-fails"
PATH=$T/bin:$PATH M04_LOAD=1 m04lab "$T/stage" "$T/uac"
rm "$T/uac-fails"
[[ $(cat "$T/uac/load/rc.txt") == "uac 1 uas 0" && -s $T/uac/verdict.txt ]] || fail "load, a UAC that failed: exit $rc, $(cat "$T/out")"
[[ $(grep -l -- ' -timeout 600 ' "$l"/load/ua[cs].out | wc -l) == 2 ]] || fail "load: a SIPp without -timeout"
# The UAC's container is not up at the first signal.
touch "$T/kill-fails-once"
PATH=$T/bin:$PATH M04_LOAD=1 m04lab "$T/stage" "$T/uac-late"
[[ $(cat "$T/uac-late/load/rc.txt") == "uac 0 uas 0" ]] || fail "load, a late container: exit $rc, $(cat "$T/out")"
# No signal gets there: after M04_STOP_SECONDS both are removed.
touch "$T/kill-fails"
: >"$T/on"
PATH=$T/bin:$PATH M04_LOAD=1 M04_STOP_SECONDS=2 m04lab "$T/stage" "$T/stuck"
rm "$T/kill-fails"
[[ $(cat "$T/stuck/load/rc.txt") =~ ^uac\ [1-9][0-9]*\ uas\ [1-9][0-9]*$ && -s $T/stuck/verdict.txt ]] || fail "load, no signal: exit $rc, $(cat "$T/out")"
[[ $(grep -c 'podman rm -f -t 0 load-ua[cs]$' "$T/on") == 2 ]] || fail "load, no signal: $(cat "$T/on")"
mv "$T/lib.sh" "$T/stage/lib.sh"

# A g0run that ignores SIGTERM: after M04_STOP_SECONDS, finish kills it.
rm "$T/g0run.pid"
# shellcheck disable=SC2016 # the fake's own expansion
printf '#!/bin/sh\necho $$ >"%s/g0run.pid"\ntrap "" TERM\nfor _ in $(seq 600); do sleep 0.1; done\n' "$T" >"$T/stage/bin/g0run"
PATH=$T/bin:$PATH M04_STOP_SECONDS=1 m04lab "$T/stage" "$T/killed"
g=$(cat "$T/g0run.pid" 2>/dev/null || true)
# m04lab.sh can exit before the g0run it killed has ended.
for _ in $(seq 50); do
  ! not_alive "$g" || break
  sleep 0.1
done
if ((rc != 1)) || ! grep -q 'call A did not stop in 1 s; killed' "$T/killed/steps.txt" || ! not_alive "$g"; then
  fail "a g0run that ignores SIGTERM: exit $rc, g0run ${g:-not started}, $(cat "$T/out")"
  [[ -z $g ]] || kill -KILL "$g" 2>/dev/null || true
fi

((fails == 0)) || exit 1
echo "m04lab_test: ok"
