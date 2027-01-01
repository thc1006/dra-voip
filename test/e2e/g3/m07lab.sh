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

# Usage: M07_VARIANT=sigterm|sigkill [M07_CALL=new|api|ringing|bye|ack] KUBECONFIG=FILE LAB_STATE=DIR STAGE=DIR test/e2e/g3/m07lab.sh OUT_DIR 3<LAB_LOCK
#
# M07 on the lab, on the G2 path that hack/lab/g3.sh installed with one
# block on each worker: Kamailio restarted while calls run. g0run's item
# crosstalk different-relay places two oracle calls of 120 s, and 95 s
# more for its tries, one through relay-1 on worker-a and one through
# relay-2 on worker-b. Once both sides' media reach both relays,
# Kamailio's dialogs are listed, its process on the VM of its node gets
# SIGTERM or SIGKILL, which restarts its container in the same Pod and
# keeps the Pod's database, and once the Pod is Ready again the dialogs
# are listed again; marks.tsv has the times. A Pod that is not Ready
# within M07_READY_WITHIN seconds, 120 by default, is recorded as it is,
# without the second listing. The install has load-uas and 256 media ports
# a block: once the old process is gone, SIPp on ua-1 places 2 calls a
# second until the Pod is Ready and a call has completed, whose time
# new-call.json has. When the calls from before the kill have ended, an
# oracle call of 20 s follows on a Ready Pod. With M07_CALL=new, no call
# runs at the kill. M07_CALL=api is that with the API server on cp stopped
# before the kill, and started once 50 of SIPp's calls got 503 or 120 s are
# over. With M07_CALL=ringing, bye or ack, scripted UAs of sipcase lab have
# a call through relay-1, the only relay, at the kill. Its callee holds the
# 200 to the INVITE or the BYE, or its caller the ACK, until the Pod is
# Ready. The call of ack ends with a BYE 10 s or more after its ACK, and
# relay-1's log is copied once it has a delete, or after M07_DELETE_WITHIN
# seconds, 60 by default.
# With M07_OBSERVE_API=1, a check of api-sigkill also gets readyz.tsv, a
# service-NODE.tsv for each node, kube-apiserver.log and kube-proxy.log,
# which the judge does not read, and leaves kube-proxy at --v=4.
# OUT_DIR, named for the variant, gets what go run ./test/e2e/g3/cmd/judge M07 OUT_DIR reads.

set -o errexit -o nounset -o pipefail

out=$(realpath -e "$1") stage=${STAGE:?}
# shellcheck source=hack/lab/lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/../../../hack/lab/lib.sh"
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
# The approved oracle with G0b's batch.
oracle=$root/test/media/oracle/approved/d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae.json
variant=${M07_VARIANT:-}
case $variant in
sigterm | sigkill) ;;
*) echo "m07lab.sh: M07_VARIANT is $variant, not sigterm or sigkill" >&2 && exit 2 ;;
esac

case ${M07_CALL:=} in
'' | new | api | ringing | bye | ack) ;;
*) echo "m07lab.sh: M07_CALL is $M07_CALL, not new, api, ringing, bye or ack" >&2 && exit 2 ;;
esac

kamailio() { k get pods -n kamailio -l app.kubernetes.io/name=kamailio -o json; }
mark() { printf '%s\t%s\n' "$1" "$(date +%s.%N)" >>"$out/marks.tsv"; }
dialogs() { k exec -n kamailio deploy/kamailio -c kamailio -- kamcmd dlg.list >"$out/dialogs-$1.txt" && echo '# end' >>"$out/dialogs-$1.txt"; }
# restarted OLD: Kamailio's one Pod is Ready, and its containers
# restarted more than OLD times in all.
restarted() {
  kamailio | jq -e --argjson old "$1" '.items | length == 1 and (.[0] |
    ([.status.containerStatuses[].restartCount] | add) > $old and any(.status.conditions[]; .type == "Ready" and .status == "True"))'
}

# new_calls has SIPp place calls until it gets USR1. Its statistics have
# a row a second. RTPengine keeps a call's 4 ports for about 30 s after its
# delete. With 2 calls a second it had up to 248 ports in use, and relay-1
# has 256.
new_calls() {
  sipp_ua "$ua1" uac-new 10.77.0.21 10.77.0.10:5060 -sf uac.xml -key callee 10.77.0.22:5070 -set media 0 \
    -cid_str "m07-new-%u@%s" -r 2 -rp 1000 -l 200 -d 0 -trace_stat -stf new.csv -fd 1
}
new_csv() { on "$ua1" 'cat /tmp/load/new.csv' </dev/null >"$out/new.csv"; }
# completed prints the time of new.csv's first row with a successful call.
completed() {
  awk -F';' 'NR == 1 { for (i = 1; i <= NF; i++) c[$i] = i; next }
    !at && $c["SuccessfulCall(C)"] > 0 { split($c["CurrentTime"], t, "\t"); at = t[3] } END { if (!at) exit 1; print at }' "$out/new.csv"
}
# placed prints how many calls SIPp placed, by new.csv's last row.
placed() { awk -F';' 'NR == 1 { for (i = 1; i <= NF; i++) if ($i == "TotalCallCreated") k = i } END { print $k + 0 }' "$out/new.csv"; }

# first_call ends SIPp's calls once one has completed on a Ready Pod, and
# writes new-call.json, which also says whether SIPp or its UAS had ended
# before. It fails, without that file, when SIPp's statistics are missing.
first_call() {
  local first ended=false
  if [[ -z $gone ]]; then
    # The old process could have completed SIPp's calls, so it placed none.
    echo '{"placed": 0, "firstCompleted": null}' >"$out/new-call.json"
    return
  fi
  [[ -z $back || -z $placing ]] || wait_for 120 'new_csv && completed' || true
  [[ -n $placing ]] || ended=true
  sipp_answers || ended=true
  on "$ua1" 'sudo podman kill --signal USR1 dravoip-load-uac-new && sudo podman wait dravoip-load-uac-new' >/dev/null || ended=true
  new_csv || return
  first=$(completed) || first=null
  jq -Rn --argjson first "$first" --argjson ended "$ended" --argjson placed "$(placed)" '[inputs / "\t" | {(.[0]): (.[1] | tonumber)}] | add |
    {placed: $placed, firstCompleted: $first, ended: $ended} + if $first and .ready then {secondsFromKill: ($first - .kill), secondsFromReady: ($first - .ready)} else {} end' \
    "$out/marks.tsv" >"$out/new-call.json"
}

# refused: 50 of SIPp's calls got the 503 of a shut gate.
refused() {
  on "$ua1" 'cat /tmp/load/uac-new.err' </dev/null >"$out/uac-new.err" &&
    (($(grep -c "received 'SIP/2.0 503 Not Ready" "$out/uac-new.err") >= 50))
}
# api_server stops or starts the API server on cp.
api_server() { "$stage/bin/g0run" apiserver "$1" -state "$state" -lock-fd 3 >"$out/api-$1.json"; }

# service_ready reads /readyz at the API server's Service address on
# Kamailio's node, for a line of readyz.tsv: the read's start and end on the
# clock of marks.tsv, curl's exit status, or 255 of ssh and 124 after 5 s,
# and the HTTP status.
service_ready() {
  local began code rc=0
  began=$(date +%s.%N)
  code=$(timeout --foreground -k 1 5 ssh "${ssh_opts[@]}" "dravoip@$ip" -- \
    "sudo curl -s -m 2 --cacert /etc/kubernetes/pki/ca.crt -o /dev/null -w '%{http_code}' https://10.96.0.1/readyz" </dev/null) || rc=$?
  printf '%s\t%s\t%s\t%s\n' "$began" "$(date +%s.%N)" "$rc" "$code" >>"$out/readyz.tsv"
  [[ $code == 200 ]]
}
# sample_nodes reads on each node, about once a second for up to 15 minutes,
# kube-proxy's rules for the API server's Service, the time it last synced
# its rules and its requests to the API server by result, and on cp the
# Service's EndpointSlice. A line of service-NODE.tsv has a read's start and
# end on the node's clock, its name, its exit status and its output on one
# line.
sample_nodes() {
  local n ip
  while read -r n ip; do
    ssh "${ssh_opts[@]}" "dravoip@$ip" -- "sudo timeout -k 5 900 bash -s $n" >"$out/service-$n.tsv" 3>&- <<'EOS' &
set -o pipefail
every_second() {
  local began text rc
  while began=$EPOCHREALTIME rc=0; do
    text=$("$1" 2>&1) || rc=$?
    printf '%s\t%s\t%s\t%s\t%s\n' "$began" "$EPOCHREALTIME" "$1" "$rc" "${text//$'\n'/ | }"
    sleep 1
  done
}
rules() { iptables-save | grep -F default/kubernetes:https; }
requests() { curl -sS -m 2 http://127.0.0.1:10249/metrics | grep -E '^(rest_client_requests_total|kubeproxy_sync_proxy_rules_last_timestamp_seconds)'; }
slice() {
  kubectl --kubeconfig /etc/kubernetes/admin.conf --request-timeout=2s get endpointslices -n default kubernetes \
    -o 'jsonpath={.metadata.resourceVersion} {.endpoints}'
}
every_second rules &
every_second requests &
[[ $1 != cp ]] || every_second slice &
wait
EOS
    sampling[$!]=$n
  done < <(k get nodes -o 'jsonpath={range .items[*]}{.metadata.name} {.status.addresses[?(@.type=="InternalIP")].address}{"\n"}{end}')
}
# observed ends the reads of /readyz and those on the nodes, and copies the
# API server's log and kube-proxy's. The last line of a node's reads that
# went on until now, and of a whole log, is "# end".
observed() {
  local c
  { kill "$reading"; wait "$reading"; } 2>/dev/null || true
  for c in "${!sampling[@]}"; do
    kill "$c" 2>/dev/null || { log "the reads on ${sampling[$c]} ended early"; continue; }
    wait "$c" 2>/dev/null || true
    echo '# end' >>"$out/service-${sampling[$c]}.tsv"
  done
  for c in component=kube-apiserver k8s-app=kube-proxy; do
    timeout --foreground -k 5 30 kubectl --kubeconfig "$kc" logs -n kube-system -l "$c" --prefix --timestamps --tail=-1 >"$out/${c#*=}.log" ||
      { log "no whole log of ${c#*=}"; continue; }
    echo '# end' >>"$out/${c#*=}.log"
  done
}

# by_oracle DIR judges the run in DIR of OUT by the oracle, in its run.json.
by_oracle() { "$stage/bin/g0run" judge -dir "$out/$1" -oracle "$oracle" >"$out/$1.judge" 2>&1 || log "g0run judge exited $?"; }
# oracle_call DIR places the call after the restart, once Kamailio admits
# calls, and judges it.
oracle_call() {
  wait_for 120 reopened || true
  g2_call "$1" 20s -case M01 -purpose check -oracle "$oracle"
  by_oracle "$1"
}

# held_call places the call in which ua-b holds its 200 to the INVITE, with
# bye its 200 to the BYE, or with ack ua-a its ACK, until the trigger file
# release is there.
# shellcheck disable=SC2016 # wait_for evaluates it
held_call() {
  local a='{"id": "call", "action": "invite", "to": "sip:ua-b", "callid": "m07-held"}' held200=answer b=()
  [[ $M07_CALL != ack ]] || a+=', {"id": "ack", "action": "ack", "file": "/triggers/release", "timeout": "10m"}'
  if [[ $M07_CALL != ringing ]]; then
    a+=', {"id": "end", "action": "bye", "file": "/triggers/bye", "timeout": "10m"}' held200=answerbye
  fi
  echo "[$a]" >"$out/ua-a.json"
  if [[ $M07_CALL != ack ]]; then
    echo '[{"id": "200", "action": "'$held200'", "file": "/triggers/release", "timeout": "10m"}]' >"$out/ua-b.json"
    b=(-b "$out/ua-b.json")
  fi
  "$stage/bin/sipcase" lab -ssh "$build/ssh" -sipua "$stage/bin/sipua" -out "$out/held" \
    -a "$out/ua-a.json" "${b[@]}" -limit 15m >"$out/sipcase.txt" 2>&1 &
  held=$!
  if [[ $M07_CALL == ringing ]]; then
    wait_for 120 'sip_logs && grep "recv SIP/2.0 180 " "$out/ua-a-before.log"'
    return
  elif [[ $M07_CALL == ack ]]; then
    wait_for 120 'sip_logs && grep "recv SIP/2.0 200 " "$out/ua-a-before.log"'
    return
  fi
  wait_for 120 'sip_logs && grep "recv ACK " "$out/ua-b-before.log"'
  k logs -n voip-ns1 relay-1 -c relay >"$out/relay-1-before.log"
  # From the BYE on, Kamailio lists the dialog without its variables.
  dialogs before
  touch "$out/held/triggers/bye"
  wait_for 60 'sip_logs && grep "recv BYE " "$out/ua-b-before.log"'
}
# sip_logs copies what both UAs have logged so far.
sip_logs() {
  local run
  run=/var/lib/dravoip/runs/$(cat "$out/held/run-id") &&
    on "$ua1" "sudo cat $run/ua-a/out/sip.log" </dev/null >"$out/ua-a-before.log" &&
    on "$ua2" "sudo cat $run/ua-b/out/sip.log" </dev/null >"$out/ua-b-before.log"
}
# held_stop ends sipcase lab, which stops its UAs and copies their logs.
held_stop() {
  [[ -z $held ]] || { kill "$held"; wait "$held"; } 2>/dev/null || true
  held=
}
# reopened: Kamailio admits calls, in another incarnation than $old_inc.
reopened() {
  k get controlterm kamailio-0 -o json |
    jq -e --arg old "$old_inc" '.status | .admission == "Open" and .fenceAck.incarnation != $old'
}

call='' held='' api_stopped='' after=call observe='' reading='' sampling=()
if [[ $M07_CALL-$variant == api-sigkill && ${G3_PURPOSE:-check} == check && ${M07_OBSERVE_API:-} == 1 ]]; then observe=1; fi
# g2_call runs in a subshell; its g0run holds the lab lock on fd 3.
# shellcheck disable=SC2329 # the trap calls it
finish() {
  [[ -z $call ]] || { pkill -TERM -P "$call"; wait "$call"; } 2>/dev/null || true
  held_stop
  [[ -z $api_stopped ]] || api_server start || true
  [[ -z $observe ]] || observed || true
}
trap finish EXIT

sipp_vms
g2_relay voip-ns1 relay-1 worker-a
if [[ $M07_CALL == @(ringing|bye|ack) ]]; then
  held_call
else
  g2_relay voip-ns2 relay-2 worker-b
fi
if [[ -z $M07_CALL ]]; then
  after=after
  g2_call call 120s -case crosstalk -variant different-relay -purpose check -oracle "$oracle" &
  call=$!
  # The second call is placed again, for up to 85 s, until its relay is not
  # the first's, and has its To tag once answered.
  # shellcheck disable=SC2016 # call_media evaluates it
  call_media "$call" 'jq -e .toTag "$out/call/lab/second-call.json" && relay_media voip-ns1 relay-1 && relay_media voip-ns2 relay-2'
fi

log "the restart of Kamailio, $variant"
kamailio >"$out/kamailio-before.json"
[[ $M07_CALL == bye ]] || dialogs before
# shellcheck disable=SC2034 # wait_for reads it
old=$(jq '[.items[0].status.containerStatuses[].restartCount] | add' "$out/kamailio-before.json")
node=$(jq -r '.items[0].spec.nodeName' "$out/kamailio-before.json")
ip=$(node_ip "$node")
# shellcheck disable=SC2034 # reopened reads it
old_inc=$(k get controlterm kamailio-0 -o json | jq -re .status.fenceAck.incarnation)
if [[ $M07_CALL == api ]]; then
  if [[ -n $observe ]]; then
    # At --v=4 kube-proxy logs that a watch closed or was refused.
    { k patch -n kube-system daemonset kube-proxy --type=json -p '[{"op": "add", "path": "/spec/template/spec/containers/0/command/-", "value": "--v=4"}]' &&
      k rollout status -n kube-system daemonset kube-proxy --timeout=2m; } >/dev/null || log "kube-proxy does not run with --v=4"
    sample_nodes
    service_ready || log "/readyz is not ok on $node before the stop"
  fi
  api_stopped=1
  api_server stop
  mark api-down
fi
mark kill
mark "$variant"
# The oldest kamailio process is the container's first, which starts the
# others. No call may complete before it is gone. Kamailio ends itself 60 s
# after SIGTERM at the latest (DEFAULT_SER_KILL_TIMEOUT). The judge says
# what a process that is still there means.
signal=${variant#sig}
gone=1
on "$ip" "sudo sh -s ${signal^^}" <<'EOS' || gone=
pid=$(pgrep -o -x kamailio) && kill -s "$1" "$pid" || exit
for _ in $(seq 700); do [ -e "/proc/$pid" ] || exit 0; sleep 0.1; done
echo "kamailio $pid is still there 70 s after $1" >&2
exit 1
EOS
placing=
if [[ -n $gone ]]; then
  if new_calls; then placing=1; else log "SIPp did not start"; fi
fi
if [[ $M07_CALL == api ]]; then
  [[ -z $gone ]] || wait_for 120 refused || true
  mark api-up
  # The reads do not hold the lab lock.
  if [[ -n $observe ]]; then wait_for 120 service_ready 3>&- & reading=$!; fi
  api_server start
  api_stopped=
fi
back=
# shellcheck disable=SC2016 # wait_for evaluates it
if wait_for "${M07_READY_WITHIN:-120}" 'restarted "$old"'; then
  mark ready
  back=1
  # Readiness can come before kamcmd's socket is up again. kamcmd prints
  # an error and exits 0.
  # shellcheck disable=SC2016 # wait_for evaluates it
  if wait_for 30 'dialogs after && ! grep "^error" "$out/dialogs-after.txt"'; then mark listed; fi
fi
kamailio >"$out/kamailio-after.json"

[[ -z $held || -z $back ]] || touch "$out/held/triggers/release"
first_call || log "no statistics of SIPp's calls"
if [[ -n $held ]]; then
  # The judge wants 5 s of the UAs' logs after what was held.
  [[ -z $back ]] || sleep 10
  if [[ -n $back && $M07_CALL == ack ]]; then
    # Without the copy, no delete could be told from one before the BYE.
    k logs -n voip-ns1 relay-1 -c relay >"$out/relay-1-before.log" && touch "$out/held/triggers/bye"
    # shellcheck disable=SC2016 # wait_for evaluates it
    wait_for "${M07_DELETE_WITHIN:-60}" 'k logs -n voip-ns1 relay-1 -c relay | grep "\[m07-held.* command .delete"' || true
  fi
  # A UA that is stopped may send a BYE of its own, which brings a delete too.
  mark logged
  k logs -n voip-ns1 relay-1 -c relay >"$out/relay-1-after.log" && echo '# end' >>"$out/relay-1-after.log"
  # shellcheck disable=SC2016 # wait_for evaluates it
  [[ -z $back || $M07_CALL != ack ]] || wait_for 10 '! kill -0 "$held"' || true
  held_stop
elif [[ -n $call ]]; then
  wait "$call"
  call=
  by_oracle call
fi
[[ -z $back ]] || oracle_call "$after"
log "done"
