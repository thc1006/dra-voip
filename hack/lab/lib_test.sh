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

# lib_test.sh checks lib.sh's log, node_restart against a fake kubectl,
# state_db, sipp_load and media_flags against a fake ssh, g2cfg_sha256,
# stage_matches, take_block, g2_call's exit status, call_media, and
# clock_probes with a probe that TERM does not stop, with a fake of uutils'
# timeout, with a probe that ends early and in a stopped run.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
# shellcheck source=hack/lib/selftest.sh
source "$root/hack/lib/selftest.sh"
mkdir -p "$T/bin" "$T/out" "$T/state/builds/b1"
echo b1 >"$T/state/current"

# The fake serves boot b1 for worker-a and dra-voip-node's Pod there:
# pod/old with old.log until a delete, pod/new with new.log after it.
# The files nopod, nodelete and kept make the Pod missing, the delete
# fail, and the delete leave the old Pod in place; with late, the new Pod
# shows only from the third read after the delete. In namespace ns, Pod
# P's claim is claim-P, with allocation b-claim-P. A call that contains
# what the file failon holds fails.
cat >"$T/bin/kubectl" <<'SH'
#!/bin/bash
shift 3
echo "$*" >>"$T/calls"
[[ ! -e $T/failon || $* != *"$(<"$T/failon")"* ]] || exit 1
case $* in
"get node worker-a -o jsonpath={.status.nodeInfo.bootID}") echo b1 ;;
"get node "*InternalIP*) echo 10.78.0.11 ;;
"get pod -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node --field-selector spec.nodeName=worker-a -o name")
  if [[ -e $T/nopod ]]; then
    :
  elif [[ -e $T/late && $(wc -l <"$T/reads") -lt 2 ]]; then
    if [[ -e $T/deleted ]]; then echo >>"$T/reads"; else echo pod/old; fi
  elif [[ -e $T/deleted ]]; then
    echo pod/new
  else
    echo pod/old
  fi ;;
"delete -n dra-voip-system pod/old")
  [[ ! -e $T/nodelete ]] || exit 1
  [[ -e $T/kept ]] || touch "$T/deleted" ;;
"logs -n dra-voip-system pod/old") cat "$T/old.log" ;;
"logs -n dra-voip-system pod/new") cat "$T/new.log" ;;
"get pod -n ns relay-1 -o json") echo '{"apiVersion": "v1", "kind": "Pod", "metadata": {"name": "relay-1", "namespace": "ns", "uid": "u1"}, "spec": {"nodeName": "worker-a"}}' ;;
"get pod -n ns relay-new -o jsonpath={.metadata.uid}") echo u2 ;;
"get -n ns pod "*ClaimName}) echo "claim-$5" ;;
"get -n ns resourceclaim -o json claim-"*)
  echo "{\"metadata\": {\"name\": \"${*: -1}\", \"uid\": \"c\"}, \"status\": {\"allocation\": \"b-${*: -1}\"}}" ;;
"apply -f -" | "auth can-i "* | "--as system:serviceaccount:dra-voip-system:voip-controller create -f $T/out/relay-new.json") ;;
"--as system:serviceaccount:default:e2e-allocation-writer patch -n ns resourceclaim claim-relay-new --subresource status --type merge --patch-file $T/out/relay-new-patch.json") ;;
"get relayepochs -o json" | "get endpointownerships -o json" | "get pods -A -o json") echo '{}' ;;
*) exit 1 ;;
esac
SH
chmod +x "$T/bin/kubectl"
export T PATH=$T/bin:$PATH
LAB_STATE=$T/state out=$T/out
# shellcheck source=hack/lab/lib.sh
source "$root/hack/lab/lib.sh"

# The date of uutils 0.10.0 prints 45 ms as .450 for %3N.
line=$(
  date() { case $* in *%3N*) echo 2026-12-25T10:00:01.450Z ;; *) echo 2026-12-25T10:00:01.045000716 ;; esac }
  log hello 2>&1 >/dev/null
)
[[ $line == "2026-12-25T10:00:01.045Z hello" ]] || fail "log printed $line"

# event KIND BOOT DATA prints an event line of dra-voip-node.
event() { echo "dravoip-event {\"seq\":1,\"process\":\"P\",\"bootID\":\"$2\",\"kind\":\"$1\",\"data\":$3}"; }
ok=$(event register-result b1 '{"attempt":1}') cap=3

# restart OLD NEW [FILE...] runs node_restart worker-a with a cap of $cap s,
# the events OLD in the old Pod's log and NEW in the new one's and the
# files FILE of the fake, and puts its exit status in rc.
restart() {
  rm -f "$T/calls" "$T/deleted" "$T/nopod" "$T/nodelete" "$T/kept" "$T/late"
  : >"$T/reads"
  echo "$1" >"$T/old.log"
  echo "$2" >"$T/new.log"
  for f in "${@:3}"; do touch "$T/$f"; done
  rc=0
  node_restart worker-a "$cap" 2>"$T/err" || rc=$?
}

restart "$ok" "$(event register b1 '{"attempt":1}'; echo "$ok")"
((rc == 0)) || fail "a new process registered in the same boot: exit $rc, $(cat "$T/err")"
grep -q -x 'delete -n dra-voip-system pod/old' "$T/calls" || fail "no delete of worker-a's Pod: $(cat "$T/calls")"

cap=5
restart "$ok" "$ok" late
cap=3
((rc == 0)) || fail "the new Pod showed on a later read: exit $rc, $(cat "$T/err")"
restart "$ok" ""
((rc == 1)) || fail "only the old Pod registered: exit $rc"
restart "$ok" "$ok" nodelete
# It ends at once, not at the cap.
if ((rc != 1)) || grep -q 'not within' "$T/err"; then fail "the delete failed: exit $rc, $(cat "$T/err")"; fi
restart "$ok" "$ok" kept
((rc == 1)) || fail "the old Pod still there after the delete: exit $rc"
restart "" "$ok" nopod
((rc == 1)) || fail "no Pod on worker-a: exit $rc"
restart "" "$(event register-result b1 '{"attempt":1,"error":"refused"}')"
((rc == 1)) || fail "a register-result with an error: exit $rc"
restart "" "$(event register b1 '{"attempt":1}'; event register-result b1 '{"attempt":1,"error":"refused"}')"
((rc == 1)) || fail "a register without error and a register-result with one: exit $rc"
restart "" "$(event register-result b2 '{"attempt":1}')"
((rc == 1)) || fail "a new process registered in another boot: exit $rc"

# media_flags reads the arguments of a relay's RTPengine, here a child of a
# process that crictl names, and Kamailio's flags. FAKE_MEDIA relay makes
# the relay's container have no RTPengine, kamailio Kamailio not answer.
# shellcheck disable=SC2016 # the scripts expand them
{
  printf '#!/bin/bash\nread -r -t 60 <>"$FIFO"\n' >"$T/rtpengine"
  printf '#!/bin/bash\necho "$RELAY_PID"\n' >"$T/bin/crictl"
}
chmod +x "$T/rtpengine" "$T/bin/crictl"
mkfifo "$T/fifo"
FIFO=$T/fifo bash -c '"$T/rtpengine" --foreground --endpoint-learning=delayed & wait' &
relay=$!
until pgrep -P "$relay" -x rtpengine >/dev/null; do sleep 0.1; done
media() (
  on() { RELAY_PID=$([[ ${FAKE_MEDIA:-} == relay ]] && echo $$ || echo "$relay") bash -s; }
  node_ip() { echo 10.78.0.11; }
  kamailio_restarts() { echo "u9 0 c9 -"; }
  k() {
    case $* in
      "get pods -A -o json") echo '{"items": [{"metadata": {"namespace": "ns", "name": "relay-1", "uid": "u1"}, "spec": {"nodeName": "worker-a"}, "status":
        {"containerStatuses": [{"name": "relay", "imageID": "sha256:e1", "containerID": "containerd://c1", "state": {"running": {}}}]}},
        {"metadata": {"namespace": "ns", "name": "relay-0"}, "status": {"containerStatuses": [{"name": "relay", "state": {"terminated": {}}}]}}]}' ;;
      *"kamcmd pv.shvGet ngf") [[ ${FAKE_MEDIA:-} != kamailio ]] && echo "value: replace-origin strict-source" ;;
    esac
  }
  media_flags "$1" 2>/dev/null
)
export RELAY_PID=
# On a kernel without CONFIG_PROC_CHILDREN media_flags fails, and the
# checks below have pgrep give what the files of all threads would hold.
if [[ ! -e /proc/thread-self/children ]]; then
  if media bare; then fail "media_flags succeeded without children files"; fi
  cat() { if [[ $* == "/proc/$RELAY_PID/task/*/children" ]]; then pgrep -P "$RELAY_PID"; else command cat "$@"; fi; }
  export -f cat
fi
media upgrade || fail "media_flags: exit $?"
[[ $(cat "$T/out/media-upgrade/argv.txt") =~ ^"ns/relay-1 u1 sha256:e1 "[^$'\n']*"rtpengine --foreground --endpoint-learning=delayed "?$ ]] ||
  fail "media_flags wrote argv.txt: $(cat "$T/out/media-upgrade/argv.txt")"
[[ $(cat "$T/out/media-upgrade/offer-flags.txt") == $'u9 0 c9 -\nvalue: replace-origin strict-source' ]] || fail "offer-flags.txt: $(cat "$T/out/media-upgrade/offer-flags.txt")"
for f in relay kamailio; do if FAKE_MEDIA=$f media "$f"; then fail "media_flags succeeded without what $f gives"; fi; done
unset -f cat
pkill -P "$relay" -x rtpengine
wait "$relay" || true

# The fake ssh logs each VM it reaches; state.db changes on every read
# before read $T/same, then stays "same".
cat >"$T/bin/ssh" <<'SH'
#!/bin/bash
host=${*: -3:1}
echo "$host" >>"$T/ssh-hosts"
n=$(wc -l <"$T/ssh-hosts")
if ((n >= $(cat "$T/same"))); then echo same; else echo "$host $n"; fi
SH
chmod +x "$T/bin/ssh"
# copies SAME runs state_db with state.db the same from read SAME on.
copies() {
  : >"$T/ssh-hosts"
  : >"$T/out/steps.txt"
  echo "$1" >"$T/same"
  state_db 10.78.0.12 "$T/out/state" 2>"$T/err"
}
copies 9
[[ $(sort -u "$T/ssh-hosts") == dravoip@10.78.0.12 ]] || fail "state_db read $(sort -u "$T/ssh-hosts" | tr '\n' ' ')"
if ! grep -q 'no two of five copies' "$T/out/steps.txt" || (($(wc -l <"$T/ssh-hosts") != 5)); then
  fail "state_db of a state.db that always changes: $(wc -l <"$T/ssh-hosts") reads, $(cat "$T/out/steps.txt")"
fi
for same in 1 2; do
  copies "$same"
  if grep -q 'no two of five copies' "$T/out/steps.txt" || [[ $(cat "$T/out/state.db") != same ]] ||
    (($(wc -l <"$T/ssh-hosts") != same + 1)); then
    fail "state_db of a state.db the same from read $same: $(wc -l <"$T/ssh-hosts") reads, state.db $(cat "$T/out/state.db"), $(cat "$T/out/steps.txt")"
  fi
done

# sipp_load prints the image's name only when the VM has the stage's.
# shellcheck disable=SC2016 # the fake expands it
printf '#!/bin/bash\n[[ ${*: -1} == *"podman load"*"inspect"*sipp:v1 ]] && cat "$T/loaded"\n' >"$T/bin/ssh"
# shellcheck disable=SC2016 # the fake expands it
printf '#!/bin/bash\necho "${*: -2}" >"$T/scp"\n' >"$T/bin/scp"
chmod +x "$T/bin/scp"
mkdir -p "$T/stage/sipp"
echo '{"image": "localhost/dra-voip/sipp:v1", "imageID": "aa11"}' >"$T/stage/sipp/sipp.json"
for id in aa11 bb22; do
  echo "$id" >"$T/loaded"
  got=$(stage=$T/stage sipp_load 10.78.0.21 2>"$T/err") && rc=0 || rc=$?
  case $id in
  aa11) if ((rc != 0)) || [[ $got != localhost/dra-voip/sipp:v1 ]]; then fail "sipp_load: exit $rc, $got, $(cat "$T/err")"; fi ;;
  *) if ((rc == 0)) || ! grep -q "is bb22, not the stage's aa11" "$T/err"; then fail "sipp_load of another image: exit $rc, $(cat "$T/err")"; fi ;;
  esac
done
[[ $(cat "$T/scp") == "$T/stage/sipp/sipp.oci.tar dravoip@10.78.0.21:/tmp/sipp.oci.tar" ]] || fail "sipp_load copied $(cat "$T/scp")"

# The chart's template drops every final newline of g2.cfg.
for f in $'a\nb\n' $'a\nb' $'a\nb\n\n'; do
  printf %s "$f" >"$T/g2.cfg"
  [[ $(g2cfg_sha256 "$T/g2.cfg") == "$(printf 'a\nb' | sha256sum | cut -d' ' -f1)" ]] || fail "g2cfg_sha256 of ${f@Q}"
done

# stage_matches refuses a name that ends in a newline, also as find's last,
# and a grep that fails.
mkdir "$T/listed"
echo a >"$T/listed/a"
(cd "$T/listed" && sha256sum a >SHA256SUMS)
(stage=$T/listed; stage_matches) || fail "stage_matches refused a stage as SHA256SUMS lists it"
(stage=$T/listed; find() { printf 'a\na\n\n'; }; stage_matches) && fail "stage_matches took a file named a and a newline"
(stage=$T/listed; grep() { return 2; }; stage_matches) && fail "stage_matches took a grep that exits 2"

# relay-new gets relay-1's spec, and its claim relay-1's allocation.
claim_of() { printf 'get -n ns pod %s -o jsonpath={.status.resourceClaimStatuses[0].resourceClaimName}\nget -n ns resourceclaim -o json claim-%s\n' "$1" "$1"; }
as=system:serviceaccount
calls() {
  echo 'apply -f -'
  [[ $1 == files ]] || echo 'get pod -n ns relay-1 -o json'
  echo "--as $as:dra-voip-system:voip-controller create -f $T/out/relay-new.json"
  claim_of relay-new
  echo 'get pod -n ns relay-new -o jsonpath={.metadata.uid}'
  [[ $1 == files ]] || claim_of relay-1
  echo "auth can-i patch resourceclaims.resource.k8s.io --subresource status -n ns --as $as:default:e2e-allocation-writer"
  claim_of relay-new
  echo "--as $as:default:e2e-allocation-writer patch -n ns resourceclaim claim-relay-new --subresource status --type merge --patch-file $T/out/relay-new-patch.json"
}
: >"$T/calls"
take_block ns relay-1 relay-new || fail "take_block returned $?"
diff <(calls live) "$T/calls" >&2 || fail "take_block's kubectl calls differ"
[[ $(jq -c '[.metadata, .spec]' "$T/out/relay-new.json") == '[{"name":"relay-new","namespace":"ns"},{"nodeName":"worker-a"}]' ]] ||
  fail "relay-new.json is $(cat "$T/out/relay-new.json")"
[[ $(jq -c . "$T/out/relay-new-patch.json") == '{"status":{"allocation":"b-claim-relay-1","reservedFor":[{"resource":"pods","name":"relay-new","uid":"u2"}]}}' ]] ||
  fail "relay-new-patch.json is $(cat "$T/out/relay-new-patch.json")"
# With the files, neither relay-1 nor its claim is read.
echo '{"apiVersion": "v1", "kind": "Pod", "metadata": {"name": "relay-1", "namespace": "ns"}, "spec": {"nodeName": "worker-b"}}' >"$T/pod.json"
echo '{"status": {"allocation": "saved"}}' >"$T/claim.json"
: >"$T/calls"
take_block ns relay-1 relay-new "$T/pod.json" "$T/claim.json" || fail "take_block with the files returned $?"
diff <(calls files) "$T/calls" >&2 || fail "take_block's kubectl calls with the files differ"
[[ $(jq -r '.spec.nodeName' "$T/out/relay-new.json") == worker-b && $(jq -r '.status.allocation' "$T/out/relay-new-patch.json") == saved ]] ||
  fail "take_block did not take the Pod and claim of the files"
# A file that is missing or empty stops it before its first call.
: >"$T/empty"
: >"$T/calls"
for f in none empty; do
  take_block ns relay-1 relay-new "$T/$f" "$T/claim.json" 2>/dev/null && fail "take_block returned 0 with the Pod's file $f"
  take_block ns relay-1 relay-new "$T/pod.json" "$T/$f" 2>/dev/null && fail "take_block returned 0 with the claim's file $f"
done
[[ ! -s $T/calls ]] || fail "take_block called kubectl without its files: $(cat "$T/calls")"
# A step that fails ends take_block. Its waits try only once here.
while read -r step; do
  echo "$step" >"$T/failon"
  : >"$T/calls"
  (
    wait_for() { eval "$2" >/dev/null 2>&1; }
    take_block ns relay-1 relay-new
  ) && fail "take_block returned 0 when '$step' failed"
  [[ $step == patch* ]] || ! grep -q 'writer patch ' "$T/calls" || fail "take_block patched the claim after '$step' failed"
done <<'EOF'
apply -f -
get pod -n ns relay-1 -o json
create -f
get -n ns pod relay-new
get pod -n ns relay-new -o jsonpath={.metadata.uid}
resourceclaim -o json claim-relay-1
auth can-i
patch -n ns resourceclaim
EOF
rm "$T/failon"

# g2_call keeps g0run's exit status when a read after the call fails, as
# the fake's reads of the SetAuthorities do, under errexit.
mkdir -p "$T/stage/bin"
printf '#!/bin/bash\nexit 3\n' >"$T/stage/bin/g0run"
chmod +x "$T/stage/bin/g0run"
echo '{"runID": "m1"}' >"$T/state/builds/b1/needs-revert"
# shellcheck disable=SC2016 # the child shell expands them
stage=$T/stage bash -c 'set -o errexit; LAB_STATE=$T/state out=$T/out; . "$1"; g2_call call-x 1s' _ "$root/hack/lab/lib.sh" 2>/dev/null &&
  fail "g2_call returned 0 when a read failed"
[[ $(cat "$T/out/call-x.exit" 2>/dev/null) == 3 ]] || fail "g2_call kept no exit status 3 of g0run"

# media LOOKS PID prints call_media's status and its looks for a call as PID
# whose media the look after LOOKS shows. The looks are 40 s apart.
media() (
  rc=0 looks=0
  sleep() { SECONDS=$((SECONDS + 20 * $1)); }
  call_media "$2" "((++looks > $1))" 2>/dev/null || rc=$?
  echo "$rc $looks"
)
[[ $(media 25 $$) == "0 26" ]] || fail "call_media did not find media 1000 s after the call's start"
[[ $(media 99 $$) == "1 28" ]] || fail "call_media did not stop after 1080 s"
true &
wait $!
[[ $(media 1 $!) == "0 2" ]] || fail "call_media missed the media of a call that has ended"
[[ $(media 99 $!) == "1 2" ]] || fail "call_media waited for a call that ended without media"

# The probes ignore TERM, and the measurement ends once all five do.
cat >"$T/stage/bin/probe" <<'SH'
#!/bin/bash
trap '' TERM
echo "$$" >>"$T/probes"
while :; do sleep 0.1; done
SH
chmod +x "$T/stage/bin/probe"
: >"$T/probes"
rc=0
# shellcheck disable=SC2016 # the child shell expands them
LAB_STATE=$T/state out=$T/out stage=$T/stage timeout -k 5 60 bash -c '. "$1"
  sleep() { while (($(wc -l <"$T/probes") < 5)); do command sleep 0.1; done; }
  clock_probes "$T/out" /dev/null' _ "$root/hack/lab/lib.sh" || rc=$?
((rc == 1)) || fail "clock_probes with probes that ignore TERM: exit $rc, want 1"
while read -r p; do
  if kill -KILL "$p" 2>/dev/null; then fail "clock_probes left probe $p running"; fi
done <"$T/probes"

# With -k, uutils' timeout returns 124 after a TERM, also when the probe
# then returns 0. Here clock_probes fails only when a probe did.
mkdir "$T/uutils"
cat >"$T/uutils/timeout" <<'SH'
#!/bin/bash
trap 'kill -TERM $!; wait; exit 124' TERM
"${@:5}" &
wait $!
SH
chmod +x "$T/uutils/timeout"
for want in 0 1; do
  # shellcheck disable=SC2016 # the probe expands them
  printf '#!/bin/bash\ntrap "exit %s" TERM\necho $$ >>"$T/probes"\nwhile :; do sleep 0.1; done\n' "$want" >"$T/stage/bin/probe"
  : >"$T/probes"
  rc=0
  # shellcheck disable=SC2016 # the child shell expands them
  LAB_STATE=$T/state out=$T/out stage=$T/stage timeout -k 5 60 bash -c '. "$1"
    PATH=$T/uutils:$PATH
    sleep() { [[ $1 != 10 ]] || while (($(wc -l <"$T/probes") < 5)); do command sleep 0.1; done; }
    clock_probes "$T/out" /dev/null' _ "$root/hack/lab/lib.sh" || rc=$?
  ((rc == want)) || fail "clock_probes with uutils' timeout and probes that exit $want: exit $rc"
done

# One probe that ends before the TERM fails the measurement, also with
# status 0.
cat >"$T/stage/bin/probe" <<'SH'
#!/bin/bash
[[ $4 != */probe-worker-a.txt ]] || exit 0
trap 'exit 0' TERM
echo "$$" >>"$T/probes"
while :; do sleep 0.1; done
SH
: >"$T/probes"
rc=0
# shellcheck disable=SC2016 # the child shell expands them
LAB_STATE=$T/state out=$T/out stage=$T/stage timeout -k 5 60 bash -c '. "$1"
  sleep() { [[ $1 != 10 ]] || while (($(wc -l <"$T/probes") < 4 || $(jobs -r | wc -l) > 4)); do command sleep 0.1; done; }
  clock_probes "$T/out" /dev/null' _ "$root/hack/lab/lib.sh" || rc=$?
((rc == 1)) || fail "clock_probes with a probe that ends early: exit $rc, want 1"

# A signal to the run's process group, as from Ctrl-C, ends the probes too:
# timeout sends TERM to the group it runs in.
cat >"$T/stage/bin/probe" <<'SH'
#!/bin/bash
trap 'exit 0' INT TERM
ps -o args= -p "$PPID" >>"$T/limits"
echo "$$" >>"$T/probes"
while :; do sleep 0.1; done
SH
: >"$T/probes"
rc=0
# shellcheck disable=SC2016 # the child shell expands them
LAB_STATE=$T/state stage=$T/stage timeout -k 5 5 bash -c '. "$1"
  clock_probes "$T/out" /dev/null' _ "$root/hack/lab/lib.sh" || rc=$?
((rc == 124)) || fail "the stopped run: exit $rc, want 124"
sleep 1
(($(wc -l <"$T/probes") == 5)) || fail "the stopped run started $(wc -l <"$T/probes") probes, want 5"
(($(grep -c -- ' -k 5 60 ' "$T/limits") == 5)) || fail "the probes do not run under a limit of 60 s: $(cat "$T/limits")"
while read -r p; do
  if kill -KILL "$p" 2>/dev/null; then fail "probe $p ran on after its run was stopped"; fi
done <"$T/probes"

# remote_jobs fails, printing no count, when pgrep does or prints anything
# but one PID a line. drained stops at once then, without waiting for jobs.
for list in fail "" " " 0 oops "$$"$'\n'oops oops$'\n'"$$" "$$ $$"; do
  pgrep() { [[ $list != fail ]] && echo "$list"; }
  if n=$(remote_jobs); then fail "remote_jobs: $n with a pgrep that gives '$list'"; fi
  rc=0
  (sleep() { exit 9; } && HOME=$T && drained) >/dev/null 2>&1 || rc=$?
  ((rc == 75)) || fail "drained with a pgrep that gives '$list': exit $rc"
done
# Processes that are no jobs count as 0.
pgrep() { printf '%s\n' "$$" "$$" "$$"; }
n=$(remote_jobs) || fail "remote_jobs with a list of three processes: exit $?"
[[ $n == 0 ]] || fail "remote_jobs: $n with three processes that are no jobs"
unset -f pgrep

((fails == 0)) && echo "lib_test.sh: ok"
