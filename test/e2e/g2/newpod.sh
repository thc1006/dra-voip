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

# Usage: test/e2e/g2/newpod.sh upgrade|node OUT_DIR
#
# What a new Kamailio Pod does to the calls in progress, on the cluster
# of the path case with Kamailio on the first worker, and one relay and
# voip-controller on the second. DRAVOIP_DEMO_CLUSTER names the cluster,
# dravoip-g1-g2-newpod by default. While ua-a talks to ua-b and ua-c's
# call rings at ua-d, the Pod is replaced, and ua-e calls ua-f again and
# again. With upgrade a helm upgrade changes the Pod's template. With
# node the Pod's node is stopped until the Pod is evicted, about 6
# minutes, and started again. Once the ControlTerm says Open again, ua-a
# hangs up and ua-d answers. Then the relay is drained, and the run waits
# NEWPOD_DRAIN_SECONDS, 900 by default, for it to end. tcpdump records
# the packets of ua-a and ua-b on the network's bridge in
# capture/bridge.pcap, through podman unshare, so CONTAINER_RUNTIME must
# be podman. OUT_DIR gets what go run ./test/e2e/g2/newpod OUT_DIR
# reads, and in summary the logs of the cluster's parts, also when the
# run stops early.

set -o errexit -o nounset -o pipefail

how=${1:-}
case $how in
  upgrade | node) shift ;;
  *) echo "usage: $0 upgrade|node OUT_DIR" >&2; exit 2 ;;
esac
DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g2-newpod}
# shellcheck source=test/e2e/g2/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
# shellcheck source=test/e2e/g2/capture.sh
source "$(dirname "${BASH_SOURCE[0]}")/capture.sh"

mark() {
  echo "$1 $(date +%s%N)" >>"$out/times.txt"
}

# sipcall DIR LIMIT ARG... places a call between two scripted UAs, in the
# subshell of its caller: a signal to that reaches sipcase, which removes
# its UAs.
sipcall() {
  exec "$bin/sipcase" kind -network "$name" -subnet "$subnet" -kamailio "$cp_ip" -sipua "$bin/sipua" \
    -out "$out/$1" -limit "$2" "${@:3}" >"$out/summary/$1.log" 2>&1
}

# got UA_DIR TEXT: the UA received a message whose start line has TEXT.
got() {
  grep -q " recv .*$2" "$out/$1/out/sip.log"
}

kamailio_pod() {
  "${kubectl[@]}" get pods -n kamailio -l app.kubernetes.io/name=kamailio -o json |
    jq -er 'first(.items[] | select(.metadata.deletionTimestamp == null)) | .metadata.uid'
}

replaced() {
  local uid
  uid=$(kamailio_pod) && [[ $uid != "$old" ]]
}

incarnation() {
  "${kubectl[@]}" get controlterm kamailio-0 -o jsonpath='{.status.incarnation}'
}

# reopened: the ControlTerm says Open of the new Kamailio, not still of
# the old one. If it does not, closed is marked with the time before the look.
reopened() {
  local at ct
  at=$(date +%s%N)
  ct=$("${kubectl[@]}" get controlterm kamailio-0 -o json) || return 1
  jq -e --arg old "$old_incarnation" '.status.fenceAck.term == .spec.term and .status.admission == "Open" and
    (.status.incarnation // "" | . != "" and . != $old)' <<<"$ct" || { echo "closed $at" >>"$out/times.txt"; return 1; }
}

# gone: the API server has no Pod of UID old.
gone() {
  "${kubectl[@]}" get pods -n kamailio -o json | jq -e --arg u "$old" 'all(.items[]; .metadata.uid != $u)'
}

# dialogs FILE writes the Call-ID of each dialog in Kamailio's database.
dialogs() {
  "${kubectl[@]}" exec -n kamailio deploy/kamailio -c postgres -- \
    psql -h /run/postgresql -U kamailio -d kamailio -Atc 'SELECT callid FROM dialog' >"$out/$1"
}

# new_calls places one call after another until one is answered after the
# mark open.
new_calls() {
  local i call=
  trap '[[ -z $call ]] || { kill "$call"; wait "$call"; }; exit' TERM
  for ((i = 1; ; i++)); do
    fresh_neighbors "new-$i" 225 226 || true
    sipcall "new-$i" 8s -a "$out/scripts/new.json" -a-ua ua-e -b-ua ua-f &
    call=$!
    wait "$call" || true
    call=
    ! grep -q '^open ' "$out/times.txt" || ! got "new-$i/ua-e" "SIP/2.0 200" || return 0
  done
}

evicted() {
  "${kubectl[@]}" get pods -n kamailio -o json |
    jq -e --arg u "$old" 'any(.items[]; .metadata.uid == $u and .metadata.deletionTimestamp != null)'
}

address() {
  "$runtime" inspect --format "{{(index .NetworkSettings.Networks \"$name\").IPAddress}}" "$worker"
}

# replace_upgrade and replace_node end the Pod of UID old, and mark gone
# when its Kamailio no longer runs.
replace_upgrade() {
  "$helm" upgrade dra-voip "$root/deployments/helm/dra-voip" --kubeconfig "$out/cluster/kubeconfig" \
    --namespace dra-voip-system --reset-then-reuse-values --set kamailio.resources.kamailio.requests.cpu=101m >"$out/summary/helm-upgrade.log" 2>&1 ||
    fail "helm upgrade failed; see $out/summary/helm-upgrade.log"
  wait_for 120 "end of the old Kamailio Pod" gone
  mark gone
}

replace_node() {
  "$runtime" stop "$worker" >/dev/null
  mark gone
  wait_for 600 "eviction of the old Kamailio Pod" evicted
  mark evicted
  # A plain start gives the node the network's next free address.
  "$runtime" network disconnect "$name" "$worker"
  "$runtime" network connect --ip "$cp_ip" "$name" "$worker"
  "$runtime" start "$worker" >/dev/null
  [[ $(address) == "$cp_ip" ]] || fail "$worker has address $(address) after its start, not $cp_ip"
  wait_for 300 "end of the old Kamailio Pod" gone
}

# new_call_answered: new_calls has returned.
new_call_answered() {
  ! kill -0 "${placing[2]}"
}

# end_run is the EXIT trap from the capture on. It judges the run, also
# one that stopped early; finish reads the run's status from $?.
end_run() {
  local rc=$?
  set +o errexit
  stop_captures
  ((rc == 0)) || "${kubectl[@]}" describe pods -n kamailio >"$out/summary/kamailio-describe.txt"
  if [[ -e $out/times.txt ]]; then
    (cd "$root" && go run ./test/e2e/g2/newpod "$out") | tee "$out/verdict.txt" || rc=1
  fi
  (exit "$rc")
  finish
}

[[ ! -e $out/scripts ]] || fail "$out holds an earlier run"
[[ $runtime == podman ]] || fail "the capture runs through podman unshare; CONTAINER_RUNTIME must be podman"
# voip-controller stays up when Kamailio's node stops.
g2_kamailio_node=$worker g2_relays=1 g2_up 6 --set "controller.nodeSelector.kubernetes\.io/hostname=$worker2"
bin=$root/_output/bin
mkdir -p "$bin" "$out/scripts"
(cd "$root" && CGO_ENABLED=0 go build -o "$bin/" ./test/media/cmd/sipua ./test/e2e/g2/sipcase)
for c in answered ringing; do
  cat >"$out/scripts/$c.json" <<EOF
[{"id": "call", "action": "invite", "to": "sip:callee@$cp_ip", "callid": "newpod-$c"},
 {"id": "end", "file": "/triggers/end", "timeout": "20m", "action": "bye"}]
EOF
done
echo '[{"id": "answer", "file": "/triggers/answer", "timeout": "20m", "action": "answer"}]' >"$out/scripts/answer.json"
echo "[{\"id\": \"call\", \"action\": \"invite\", \"to\": \"sip:callee@$cp_ip\"}, {\"id\": \"end\", \"action\": \"bye\"}]" >"$out/scripts/new.json"

step "the capture"
mkdir -p "$out/capture"
bridge=$("$runtime" network inspect "$name" --format '{{.NetworkInterface}}')
captures=() failed=()
trap end_run EXIT
capture bridge "udp and ($(awk 'NR <= 2 { printf "%shost %s", (NR == 2 ? " or " : ""), $2 }' "$out/ua.list"))"

step "an answered call and a ringing one"
"${kubectl[@]}" get relayepochs --watch --output-watch-events -o json >"$out/relayepochs-watch.json" &
watcher=("$!")
sipcall answered 25m -a "$out/scripts/answered.json" &
placing=("$!")
sipcall ringing 25m -a "$out/scripts/ringing.json" -b "$out/scripts/answer.json" -a-ua ua-c -b-ua ua-d &
placing+=("$!")
wait_for 60 "answer to ua-a" got answered/ua-a "SIP/2.0 200"
wait_for 60 "ringing at ua-c" got ringing/ua-c "SIP/2.0 180"
dialogs dialogs-before.txt
"${kubectl[@]}" get pods -A -o wide >"$out/summary/pods-before.txt"
uid=$(claim "$ns" relay-1 | jq -r .metadata.uid)

step "a new Kamailio Pod"
old=$(kamailio_pod)
old_incarnation=$(incarnation)
mark replace
new_calls &
placing+=("$!")
"replace_$how"
wait_for 300 "new Kamailio Pod" replaced
mark replaced
echo "$how: Kamailio Pod $old, then $(kamailio_pod)" >"$out/pods.txt"
wait_for 360 "ControlTerm that the executor fenced to and opened" reopened
mark open
dialogs dialogs-after.txt

step "ua-a hangs up and ua-d answers"
touch "$out/answered/triggers/end" "$out/ringing/triggers/answer"
wait "${placing[0]}" || echo "the answered call: sipcase exited with $?" >>"$out/notes.txt"
mark hungup
stop_captures
((${#failed[@]} == 0)) || printf '%s\n' "${failed[@]}" >>"$out/notes.txt"
sleep 30
touch "$out/ringing/triggers/end"
(wait_for 90 "new call that is answered" new_call_answered) || true
sleep 10
# A UA whose call Kamailio lost does not end by itself.
kill "${placing[@]:1}" 2>/dev/null || true
wait "${placing[@]:1}" || true
placing=()

step "the drain of relay-1"
"${kubectl[@]}" get relayepochs -o json >"$out/relayepochs-before-drain.json"
# voip-controller deletes relay-1's Pod, and its log, once the relay ends.
"${kubectl[@]}" logs -f -n "$ns" relay-1 -c relay >"$out/summary/relay-relay-1.log" &
watcher+=("$!")
mark drain
drain "$ns" relay-1
ended=
for ((i = 0; i < ${NEWPOD_DRAIN_SECONDS:-900} / 10; i++)); do
  ! relay_ended "$uid" >/dev/null 2>&1 || { ended=1; break; }
  sleep 10
done
# The relay may have ended during the last sleep.
[[ -n $ended ]] || ! relay_ended "$uid" >/dev/null 2>&1 || ended=1
mark drained
# A follower cut short lacks the end of the log; a Pod still there has it all.
# kubectl logs may exit 0 with only an error of kubelet, so the whole log has
# to begin with what was followed.
followed=$out/summary/relay-relay-1.log whole=$out/relay-1.log.part
if "${kubectl[@]}" logs -n "$ns" relay-1 -c relay >"$whole" 2>/dev/null &&
  cmp -s -n "$(stat -c %s "$followed")" "$followed" "$whole"; then
  mv "$whole" "$followed"
fi
rm -f "$whole"
# Cleaning ends within 120 s; only then is the block's state after the drain.
[[ -z $ended ]] || sleep 150
kill "${watcher[@]}" 2>/dev/null || true
watcher=()
relay_epoch "$uid" >"$out/relayepoch.json"
journal "$(jq -r .spec.node "$out/relayepoch.json")" "$uid" "ng-$uid.journal" || echo "no journal of relay-1" >>"$out/notes.txt"
evidence
step "the verdict"
