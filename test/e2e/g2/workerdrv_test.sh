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

# workerdrv_test.sh runs workerdrv.sh on kind and on the lab against
# fakes of the libraries it sources, and checks the commands each
# function gives kubectl and the files dry and dry_patch keep. Then it
# runs the drivers that source it on the lab's fakes.

set -o errexit -o nounset -o pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
T=$(mktemp -d)
tree=
trap '[[ -z $tree ]] || { pkill -P "$tree"; kill -KILL "$tree"; }; rm -rf "$T"' EXIT
# shellcheck source=hack/lib/selftest.sh
source "$here/../../../hack/lib/selftest.sh"
# running PID: whether PID still runs after 5 s. A zombie has stopped: its
# reaper, which for an orphan may be busy, has yet to collect it.
running() {
  local st
  for _ in {1..50}; do
    st=$(ps -o stat= -p "$1") || return 1
    [[ $st != Z* ]] || return 1
    sleep 0.1
  done
}

trap 'echo "FAIL: line $LINENO: exit $?: $BASH_COMMAND" >&2' ERR

mkdir -p "$T/root/test/e2e/g2" "$T/root/hack/lab" "$T/bin"
cp "$here/workerdrv.sh" "$here/k05.sh" "$here/k06.sh" "$here/f06.sh" "$here/ng07.sh" "$here/m17.sh" "$here/m18.sh" "$here/m03.sh" "$T/root/test/e2e/g2/"
# The fake kubectl logs its argument count and arguments. It prints
# relay-1, admits the dry runs named good or controller-copy, and the
# first marker as a policy just installed would, and denies the others.
cat >"$T/bin/kubectl" <<'SH'
#!/bin/bash
echo "kubectl $#: $*" >>"$T/calls"
# The binding of relay-pods keeps its namespaces in $T/binding, and a
# patch applies only when its test op matches them.
binding() { jq -n --argjson v "$(cat "$T/binding")" '{spec: {matchResources: {namespaceSelector: {matchExpressions: [{values: $v}]}}}}'; }
case $* in
*"get validatingadmissionpolicybinding relay-pods.dra.voip -o json"*) binding ;;
*"patch validatingadmissionpolicybinding relay-pods.dra.voip"*)
  p=${*: -1}
  echo "$p" >>"$T/patches"
  [[ $(jq -c '.[0].value' <<<"$p") == "$(cat "$T/binding")" ]] || { echo "Error: test failed" >&2; exit 1; }
  [[ -z ${FAKE_RESTORE_FAILS:-} || $(cat "$T/binding") != '["voip-ns1"]' || -e $T/restore-failed ]] || { touch "$T/restore-failed"; exit 1; }
  jq -c '.[1].value' <<<"$p" >"$T/binding"
  binding ;;
*--dry-run=server*requests/marker-ns2.json*)
  [[ -z ${FAKE_NS2_FORBIDDEN:-} ]] || { echo 'Error from server (Forbidden): pods "k06-marker-ns2" is forbidden' >&2; exit 1; }
  [[ $(cat "$T/binding") == '["voip-ns1"]' ]] || { echo "Error from server: ValidatingAdmissionPolicy 'relay-pods.dra.voip' denied request: x" >&2; exit 1; }
  echo '{"kind": "Pod"}' ;;
*--dry-run=server*requests/marker-ns1.json*)
  [[ -z ${FAKE_NS1_ADMITTED:-} ]] || { echo '{"kind": "Pod"}'; exit 0; }
  echo "Error from server: ValidatingAdmissionPolicy 'relay-pods.dra.voip' denied request: x" >&2
  exit 1 ;;
*--dry-run=server*requests/marker-ns2-restored.json*)
  [[ -z ${FAKE_RESTORED_ADMITTED:-} ]] || { echo '{"kind": "Pod"}'; exit 0; }
  echo "Error from server: ValidatingAdmissionPolicy 'relay-pods.dra.voip' denied request: x" >&2
  exit 1 ;;
# relay-1's relay container has ended from the second read after a kill.
*"get -n voip-ns1 pod relay-1 -o json"*)
  [[ -e $T/killed && -z ${FAKE_RUNS_ON:-} ]] || { cat "$T/relay-1.json"; exit 0; }
  echo >>"$T/reads"
  (($(wc -l <"$T/reads") >= 2)) || { cat "$T/relay-1.json"; exit 0; }
  # A new relay-1 that is not on a node yet.
  [[ -z ${FAKE_RENEWED:-} ]] || { jq '.metadata.uid = "u2" | .status.phase = "Pending" | del(.status.containerStatuses)' "$T/relay-1.json"; exit 0; }
  # Once voip-controller is new, relay-1 reads as another Pod.
  new=false
  [[ ! -e $T/ctl-new ]] || new=true
  jq --argjson new "$new" '.status.phase = "Failed" | .status.containerStatuses = [{name: "relay", containerID: "containerd://c1", state: {terminated: {exitCode: 1}}}] |
    if $new then .metadata.uid = "u2" else . end' "$T/relay-1.json" ;;
# A new voip-controller shows from the second read after a deletion, and
# raises the ControlTerm's term.
*"get pod -n dra-voip-system -l app.kubernetes.io/name=voip-controller -o json"*)
  if [[ -e $T/ctl-deleted ]]; then
    echo >>"$T/ctlreads"
    (($(wc -l <"$T/ctlreads") < 2)) || [[ -n ${FAKE_CTL_STUCK:-} ]] || touch "$T/ctl-new"
  fi
  u=c1
  [[ ! -e $T/ctl-new ]] || u=c2
  echo '{"items": [{"metadata": {"uid": "'"$u"'"}, "status": {"conditions": [{"type": "Ready", "status": "True"}]}}]}' ;;
*"delete pod -n dra-voip-system -l app.kubernetes.io/name=voip-controller"*) touch "$T/ctl-deleted" ;;
*"get controlterm kamailio-0 -o json"*) echo '{"spec": {"term": '"$([[ -e $T/ctl-new ]] && echo 4 || echo 3)"'}}' ;;
*"delete --raw /api/v1/namespaces/voip-ns1/pods/relay-1 -f "*)
  cp "${*: -1}" "$T/delete-relay-1.json"
  [[ ! -e $T/ctl-new ]] || echo "relay-1 deleted after the new voip-controller" >>"$T/calls" ;;
*"get -n voip-ns1 resourceclaim claim-1 -o json"*)
  echo '{"metadata": {"uid": "uid-1"}, "status": {"allocation": {"devices": {"results": [{"pool": "w1", "device": "b1"}]}}}}' ;;
*deadthing*) exit 1 ;;
*"--watch"*)
  # A watch through the lab's k ends at its request timeout.
  [[ -z ${FAKE_VIA_K:-} ]] || exit 1
  echo "$$" >>"$T/watch.pids"
  exec sleep 300 ;;
# The background watch logs itself when it starts: the list waits for it,
# which never comes if the driver lists first.
*"get pods -n voip-ns1 -o json"*)
  for _ in {1..50}; do grep -q -e '--watch-only' "$T/calls" && break; sleep 0.1; done
  grep -q -e '--watch-only' "$T/calls" || echo "pods listed before their watch" >>"$T/calls"
  echo '{"items": []}' ;;
# relay-m17's Pod is Pending with a refused Prepare until its deletion.
*"pod relay-m17 -o name"*) [[ ! -e $T/m17-deleted ]] || exit 1 ;;
*"get -n voip-ns1 pod relay-m17 -o json"*)
  echo '{"metadata": {"name": "relay-m17"}, "status": {"phase": "Pending", "resourceClaimStatuses": [{"resourceClaimName": "claim-m17"}]}}' ;;
*"delete -n voip-ns1 pod relay-m17"*) touch "$T/m17-deleted"; echo "relay-m17 deleted" >>"$T/calls" ;;
*"field-selector involvedObject.name=relay-m17"*) echo '{"items": [{"reason": "FailedPrepareDynamicResources", "count": 2}]}' ;;
*"get resourceslices -o json"*)
  echo '{"items": [{"spec": {"nodeName": "worker-a", "devices": [
    {"name": "b1", "attributes": {"localIP": {"string": "10.77.0.11"}, "gateIngressPort": {"int": 25001}, "relayBackendPort": {"int": 26001}}},
    {"name": "b2", "attributes": {"localIP": {"string": "10.77.0.11"}, "relayBackendPort": {"int": 26003}}}]}},
    {"spec": {"nodeName": "worker-b", "devices": [{"name": "b3", "attributes": {"localIP": {"string": "10.77.0.12"}}}]}}]}' ;;
*"get pod -n kamailio -l app.kubernetes.io/name=kamailio -o json"*) echo '{"items": [{"spec": {"nodeName": "cp"}}]}' ;;
*port-forward*)
  [[ ${FAKE_FORWARD:-} != none ]] || { echo "error: unable to forward port because pod is not running. Current status=Failed" >&2; exit 1; }
  echo "Forwarding from ${FAKE_FORWARD:-127.0.0.1}:${*: -1}"
  exec sleep 300 ;;
*"get resourceclaims -A -o json"*)
  echo '{"items": [{"status": {"allocation": {"devices": {"results": [{"device": "b1"}'"${FAKE_ALL_TAKEN:+, {\"device\": \"b2\"\}}"']}}}}]}' ;;
# Each object created as the administrator is kept by its kind and name.
*"create -f -"*)
  cat >"$T/create.json"
  cp "$T/create.json" "$T/$(jq -r '.kind + "-" + .metadata.name' "$T/create.json").json"
  echo "created $(jq -r '.kind + "/" + .metadata.name' "$T/create.json")" >>"$T/calls" ;;
*"get -n voip-ns1 pod relay-s -o json"*)
  echo '{"metadata": {"uid": "ps"}, "status": {"conditions": [{"type": "Ready", "status": "True"}], "resourceClaimStatuses": [{"resourceClaimName": "claim-s"}]}}' ;;
*"get -n voip-ns1 resourceclaim claim-s -o json"*) echo '{"metadata": {"uid": "uid-s"}}' ;;
*"auth whoami"*) echo admin ;;
*"-o name"*) echo pod/node-x ;;
*"logs -n dra-voip-system pod/node-x"*)
  # The reads after M17's last look: from the second one on, the log goes on
  # past it, or, as FAKE_M17_LOG says, fails or is of a new container.
  if [[ -e $T/m17-looked ]]; then
    echo >>"$T/m17-looked"
    later=$(($(wc -l <"$T/m17-looked") > 1))
    [[ $later == 0 || ${FAKE_M17_LOG:-} != fail ]] || { echo 'dravoip-event {"seq":1' && exit 1; }
    [[ $later == 0 || ${FAKE_M17_LOG:-} != restart ]] || { echo 'dravoip-event {"seq":1,"realtime":1797000000000001000}' && exit; }
  fi
  # b1 was Quarantined once before the mark.
  printf 'I1219 start\ndravoip-event {"seq":1,"kind":"block-state","data":{"block":"b1","from":"Serving","to":"Quarantined"}}\n'
  printf 'I1219 more\ndravoip-event {"seq":2}\nI1219 end\n'
  [[ ${later:-0} == 0 ]] || echo 'dravoip-event {"seq":9,"realtime":1797000000000001000}'
  # The answer shows once the driver saw the restart.
  [[ ! -e $T/restart-seen || ${FAKE_ANSWER:-} == none ]] || echo 'dravoip-event {"seq":3,"kind":"authorize-result","data":{"claim":"uid-s1","result":"'"${FAKE_ANSWER:-AlreadyAuthorized}"'"}}'
  # Quarantined shows from the second log read after a kill.
  if [[ -e $T/killed && -z ${FAKE_RUNS_ON:-} ]]; then
    echo >>"$T/logreads"
    if (($(wc -l <"$T/logreads") >= 2)); then
      echo 'dravoip-event {"seq":4,"kind":"block-state","data":{"block":"b1","from":"Serving","to":"Quarantined"}}'
      echo "quarantined after the mark" >>"$T/calls"
    fi
  fi ;;
*"create --as"*"-f -"*) cat >"$T/create.json"; cp "$T/create.json" "$T/$(jq -r .metadata.name "$T/create.json").json" ;;
*"get -n voip-ns2 pod scratch-2 -o json"*)
  [[ -z ${FAKE_S2_PENDING:-} ]] || { echo '{"status": {"phase": "Pending"}}'; exit 0; }
  echo '{"status": {"conditions": [{"type": "Ready", "status": "True"}], "resourceClaimStatuses": [{"resourceClaimName": "claim-s2"}]}}' ;;
*"get -n voip-ns2 pod scratch-1 -o json"*)
  n=0
  [[ ! -e $T/killed ]] || { n=1; touch "$T/restart-seen"; }
  echo '{"status": {"conditions": [{"type": "Ready", "status": "True"}], "resourceClaimStatuses": [{"resourceClaimName": "claim-s1"}],
    "containerStatuses": [{"name": "relay", "restartCount": '"$n"'}]}}' ;;
*"resourceclaim claim-s1 -o jsonpath"*) echo uid-s1 ;;
*"get -n voip-ns2 pod relay-2 -o json"*) sed "s/relay-1/relay-2/; s/voip-ns1/voip-ns2/; s/claim-1/claim-2/${FAKE_RELAY2_NODE:+; s/worker-a/$FAKE_RELAY2_NODE/}" "$T/relay-1.json" ;;
*"get -n voip-ns2 resourceclaim claim-2 -o json"*) echo '{"metadata": {"uid": "uid-2"}}' ;;
*"get deployment -n kamailio kamailio -o json"*)
  echo '{"spec": {"template": {"spec": {"containers": [{"name": "kamailio", "args": ["-f", "/cfg/g2.cfg", "-l", "udp:10.77.0.10:5060"]}]}}}}' ;;
*"get endpointownerships -o json"*)
  echo '{"items": [{"kind": "EndpointOwnership", "metadata": {"name": "eo-1"}, "spec": {"localIP": "10.77.0.11", "blocks": [
    {"name": "b1", "gateIngress": {"bindIP": "10.77.0.11", "port": 25001}}, {"name": "b2", "gateIngress": {"bindIP": "10.77.0.11", "port": 25003}}]}}]}' ;;
*"get blockquarantines -o json"*) [[ -z ${FAKE_M18_FAIL:-} ]] || exit 1; echo '{"items": []}' ;;
# relay-s's epoch ends once its drain exists.
*"get relayepochs -o json"*)
  [[ -z ${FAKE_NO_EPOCH2:-} ]] || { echo '{"items": [{"spec": {"claimUID": "uid-1", "epoch": "e1", "block": "b1"}}]}'; exit 0; }
  phase=Running
  [[ ! -e $T/RelayDrain-m18-keys.json ]] || phase=Ended
  echo '{"items": [{"spec": {"claimUID": "uid-0", "epoch": "e0"}}, {"spec": {"claimUID": "uid-1", "epoch": "e1", "block": "b1"}},
  {"spec": {"claimUID": "uid-2", "epoch": "e2", "block": "b2"}},
  {"spec": {"claimUID": "uid-s", "epoch": "es"}, "status": {"node": {"phase": "'"$phase"'"}}}]}' ;;
*"apply -o json -f -"*) cat >"$T/namespace.json"; echo '{"kind": "Namespace"}' ;;
# ng08-free is left from an earlier run.
*"create -o json -f -"*) cat >/dev/null; echo 'Error from server (AlreadyExists): namespaces "ng08-free" already exists' >&2; exit 1 ;;
*--dry-run=server*good* | *--dry-run=server*controller-copy*) echo '{"kind": "Pod"}' ;;
*--dry-run=server*requests/marker.json*)
  echo >>"$T/markers"
  [[ -z ${FAKE_MARKER_ADMITTED:-} ]] && (($(wc -l <"$T/markers") > 1)) || { echo '{"kind": "Pod"}'; exit 0; }
  echo "Error from server (Forbidden): ValidatingAdmissionPolicy 'relay-pods.dra.voip' with binding 'relay-pods.dra.voip' denied request: x" >&2
  exit 1 ;;
*--dry-run=server*)
  echo "Error from server (Forbidden): ValidatingAdmissionPolicy 'relay-pods.dra.voip' with binding 'relay-pods.dra.voip' denied request: x" >&2
  exit 1 ;;
*) echo '{"kind": "Pod"}' ;;
esac
SH
cat >"$T/relay-1.json" <<'JSON'
{"apiVersion": "v1", "kind": "Pod", "metadata": {"name": "relay-1", "namespace": "voip-ns1", "uid": "u1"},
  "spec": {"nodeName": "worker-a", "priority": 0, "hostNetwork": true,
    "initContainers": [{"name": "install", "image": "relay@sha256:1", "command": ["voip-relay", "install", "/opt/voip-relay/voip-relay"]}],
    "containers": [{"name": "relay", "image": "rtpengine@sha256:2", "resources": {"claims": [{"name": "endpoint"}]}}],
    "resourceClaims": [{"name": "endpoint", "resourceClaimTemplateName": "relay-endpoint"}]},
  "status": {"resourceClaimStatuses": [{"name": "endpoint", "resourceClaimName": "claim-1"}]}}
JSON
sed -i "2a T=$T" "$T/bin/kubectl"
chmod +x "$T/bin/kubectl"
cat >"$T/root/test/e2e/g2/lib.sh" <<'SH'
out=$1
kubectl=(kubectl --kubeconfig "$out/cluster/kubeconfig")
g2_up() { echo "g2_up $*" >>"$T/calls"; }
wait_for() { echo "wait_for $*" >>"$T/calls"; }
finish() { echo "finish $?" >>"$T/calls"; }
fail() {
  echo "fail $*" >>"$T/calls"
  exit 1
}
if [[ -n ${FAKE_NO_CANDIDATE:-} ]]; then
  worker=worker-a
  step() { :; }
  add_relay() { :; }
  claim() { echo '{}'; }
  candidate() { return 1; }
  sleep() { SECONDS=$((SECONDS + 60)); }
fi
SH
cat >"$T/root/hack/lab/lib.sh" <<'SH'
a=10.0.0.11 b=10.0.0.12 kc=lab state=$T/state build=$T/state/builds/b1
# The script comes on stdin. K06's node commands get the answers of its
# relay's node; any other runs under sh, as the VMs' login shell would.
on() {
  local s
  s=$(cat)
  echo "on $1 $2" >>"$T/calls"
  echo "$s" >>"$T/scripts"
  case $s in
  *"nft -j list table inet dravoip"*)
    [[ -z ${FAKE_TABLE_GONE:-} || ! -e $T/out/echo.txt ]] || return 1
    echo '{"nftables": [{"table": {"family": "inet", "name": "dravoip", "handle": 1}}]}' ;;
  *" -f - <<'BATCH'"*) ;;
  # The holder's lines; it stops, and the port is free, at a kill.
  *"exec "*"perl -MSocket"*) printf '# pid 9 99\n%s 9\n' "$(awk 'END {print $(NF - 1)}' <<<"$s")" ;;
  # Only Kamailio's address gets a pong; no connection gets anything.
  *"d7:command4:pinge\", 0"*) if [[ $s == *"' 10.77.0.10 "* ]]; then echo "c1 d6:result4:ponge"; else echo timeout; fi ;;
  *"connect() {"*) echo "$1 ${s##*; }" >>"$T/connects"; echo timeout ;;
  *"/tmp/ngsend -ng"*) [[ $s =~ requests\ /tmp/([^ ]+)\.json ]] && echo "{\"name\": \"${BASH_REMATCH[1]}\"}"
    [[ ${BASH_REMATCH[1]} != "${FAKE_NGSEND_FAIL:-}" ]] || { echo "no route" >&2 && return 1; } ;;
  *"/tmp/injector forge"*) echo "$1 $s" >>"$T/injects"; printf 'sent 0 0 1\nsent 1 160 2\n' ;;
  *"/tmp/injector foreign"*) echo "$1 $s" >>"$T/injects"; printf 'sent 0 0 3\n' ;;
  *"/var/lib/dra-voip/journal/"*) echo "journal of $1"; [[ -z ${FAKE_JOURNAL_CUT:-} ]] ;;
  *"ss -Huanp"*) echo 'UNCONN 0 0 10.77.0.10:5060 0.0.0.0:* users:(("kamailio",pid=5,fd=7))' ;;
  *"ip -o route get"*) echo "${s##* } via 10.77.0.1 dev eth1 src 10.77.0.10" ;;
  *"/proc/9/stat"*"kill 9") echo "holder stopped" >>"$T/calls" ;;
  # The holder is alive until it is stopped, and only by its ticks.
  *"/proc/9/stat"*)
    if [[ $s == *"== 99 ]]"* ]] && ! grep -qx 'holder stopped' "$T/calls"; then echo true && : >"$T/m17-looked"; else
      echo "holder gone read" >>"$T/calls"
      echo false
    fi ;;
  *"ss -Htanp"*) echo "LISTEN 0 16 127.0.0.1:26003 0.0.0.0:* users:((\"perl\",pid=9,fd=3))" ;;
  *"ss -Htan state all"*) ;;
  *'pgrep -x "$1"'*) echo "# pid 7 77 $(head -n 1 <<<"$s")$(! { : <&3; } 2>/dev/null || echo ' with the lab lock')" ;;
  "timeout 20 journalctl -k --since @"[0-9]*" -o short-iso-precise")
    case $1 in
    10.78.0.21) echo "a warning of ssh" >&2 ;;
    10.78.0.22) printf 'Hint: not allowed.\nPass -q.\n' >&2 && echo "-- No entries --" && return ;;
    esac
    echo "kernel of $1" ;;
  "timeout 20 journalctl -u kubelet -u containerd --since @"[0-9]*)
    [[ $1 != 10.0.0.12 ]] || { echo "no journal" >&2; return 124; }
    echo "journal of $1" ;;
  "timeout 20 tail "*"/var/log/pods/"*) echo "relay logs of $1" ;;
  # The rtpengine shows in the samples only after a second.
  *while*)
    printf '# pid 7 77\n1 10 100 voip-relay\n# at 1 rc 0\n'
    (/bin/sleep 1 && printf '2 11 101 rtpengine\n# at 2 rc 0\n') & ;;
  *"crictl pods --name relay-2 --namespace voip-ns2 --state ready -q"*) echo sb2 ;;
  *"crictl pods"*) echo sb1 ;;
  # M03's listings run with a fake procs. relay-2's rtpengine shows from
  # the second one on, and FAKE_PROCS_RC is the status of the third.
  *'procs sb1 | sed'*) bash -c "procs() { printf '10 100 voip-relay\n11 101 rtpengine\n'; }"$'\n'"${s##*$'\n}\n'}" ;;
  *'procs sb2 | sed'*)
    echo >>"$T/listings2"
    case $(wc -l <"$T/listings2") in
    1) f='echo 20 200 voip-relay' ;;
    3) f="printf '20 200 voip-relay\n21 201 rtpengine\n'; return ${FAKE_PROCS_RC:-0}" ;;
    *) f="printf '20 200 voip-relay\n21 201 rtpengine\n'" ;;
    esac
    bash -c "procs() { $f; }"$'\n'"${s##*$'\n}\n'}" ;;
  *"cat /proc/"*"/cmdline"*) printf 'rtpengine\0--config-file=none\0end\n' ;;
  # The rtpengine shows from the second listing on.
  *"procs sb1"*)
    echo >>"$T/listings"
    printf '10 100 voip-relay\n'
    (($(wc -l <"$T/listings") < 2)) || printf '11 101 rtpengine\n' ;;
  *"systemctl show kubelet"*) if [[ -e $T/kubelet-restarted ]]; then echo k2; else echo k1; fi ;;
  "systemctl restart kubelet") touch "$T/kubelet-restarted" ;;
  *"crictl start"*) printf 'FATA[0000] container is not in created state\nrc 1\n' ;;
  *journalctl*) echo "kubelet log" ;;
  # The kill is refused until the samples hold the rtpengine.
  *"kill -9"*)
    if grep -qs ' rtpengine$' "$T"/out/samples-*.tsv; then
      touch "$T/killed"
      echo true 1797000000000000005 5000
    else
      echo false 1797000000000000005 5000
    fi ;;
  "date +%s%N") [[ -n ${FAKE_NO_DATE:-} && -e $T/m17-looked ]] || echo 1797000000000000000 ;;
  # The stop of the sampling loop names the fake's PID 7: never run it.
  *"/proc/7/stat"*) ;;
  *) sh -c "${2/sudo /}" <<<"$s" ;;
  esac
}
node_log() {
  echo "node_log $1" >>"$T/calls"
  k logs -n dra-voip-system pod/node-x "${@:2}"
}
k() { FAKE_VIA_K=1 kubectl --kubeconfig lab "$@"; }
log() { echo "log $*" >>"$T/calls"; }
g2_relay() { echo "g2_relay $*" >>"$T/calls"; [[ $2 != "${FAKE_UNREADY:-}" ]]; }
put() { echo "put $*" >>"$T/calls"; }
wait_for() {
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    eval "$2" >/dev/null && return 0
    /bin/sleep 0.3
  done
  return 1
}
SH
mkdir -p "$T/stage/bin"
cat >"$T/stage/bin/labcap" <<'SH'
#!/bin/bash
echo "labcap $*" >>"$T/calls"
[[ ! -e /dev/fd/3 ]] || echo "labcap has the lock" >>"$T/calls"
trap 'echo "labcap stopped" >>"$T/calls"; exit 0' TERM
mkdir "$4/capture" && : >"$4/capture/ready"
while :; do /bin/sleep 0.1; done
SH
chmod +x "$T/stage/bin/labcap"
cat >"$T/driver.sh" <<'SH'
#!/bin/bash
set -o errexit -o nounset -o pipefail
source "$T/root/test/e2e/g2/workerdrv.sh"
at_exit 'echo "exit command" >>"$T/calls"'
drv_up
kc get pods >/dev/null
echo '{"kind": "Pod"}' | dry good system:serviceaccount:x:y
echo '{}' | dry bad ""
dry_patch image "" voip-ns1 relay-1 '[{"op": "test"}]'
await 10 "a pod" kc get pod "relay 1"
[[ -z ${STAGE:-} ]] || { labcap_stop && mv "$out/labcap.exit" "$out/labcap.early"; }
SH

cat >"$T/bin/journalctl" <<'SH'
#!/bin/bash
[[ $* != "-k --since @"[0-9]*" --no-pager -o short-iso-precise" ]] || echo "kernel of the host" | tee -a "$T/calls"
SH
chmod +x "$T/driver.sh" "$T/bin/journalctl"
# sleep 70 is K06's watch after the first answer; the fake keeps it.
# shellcheck disable=SC2016 # the fake's own expansions
printf '#!/bin/bash\ncase $1 in 60 | 70 | 120) echo "$1" >>"%s/sleeps"; exit 0 ;; esac\nexec /bin/sleep "$@"\n' "$T" >"$T/bin/sleep"
chmod +x "$T/bin/sleep"

# drive DRIVER ENV... runs DRIVER with ENV in a new OUT_DIR, $T/out, as
# the G3 runner does: by its path, with the lab lock as fd 3.
drive() {
  rm -rf "$T/out" "$T/calls" "$T/markers"
  mkdir "$T/out"
  env T="$T" PATH="$T/bin:$PATH" "${@:2}" "$1" "$T/out" 3>"$T/lock" || fail "$*: exit $?"
}

drive "$T/driver.sh" STAGE=
grep -qx 'g2_up 2' "$T/calls" || fail "kind: no g2_up 2: $(cat "$T/calls")"
grep -qx "kubectl 4: --kubeconfig $T/out/cluster/kubeconfig get pods" "$T/calls" || fail "kind: kc: $(cat "$T/calls")"
grep -qx 'wait_for 10 a pod kc get pod relay 1' "$T/calls" || fail "kind: await: $(cat "$T/calls")"

drive "$T/driver.sh" STAGE="$T/stage"
# labcap runs from before the driver's first step until the driver stops
# it, and the exit does not stop it again.
want="labcap -state $T/state -out $T/out -relays $T/out/endpointownerships.json -ssh $T/state/builds/b1/ssh
kubectl 4: --kubeconfig lab get pods
labcap stopped"
[[ $(grep -e '^labcap ' -e ' get pods$' "$T/calls") == "$want" && $(cat "$T/out/labcap.early") == 0 && ! -e $T/out/labcap.exit ]] || fail "lab: labcap: $(cat "$T/calls")"
if grep 'has the lock' "$T/calls"; then fail "lab: labcap keeps the lab lock"; fi
if grep -q g2_up "$T/calls"; then fail "lab: drv_up made a cluster"; fi
for n in worker-{a,b}:rtpengine 'ua-1:sipua|pjsua' 'ua-2:sipua|pjsua'; do
  [[ $(cat "$T/out/guest-${n%:*}.txt") == "# pid 7 77 set -- '${n#*:}'" ]] || fail "lab: no guest_load of $n, or it holds the lab lock: $(cat "$T/calls")"
done
read -r loop _ < <(sed -n '1s/^# pid //p' "$T/out/host-load.txt")
if [[ -z $loop ]] || running "$loop"; then fail "lab: the host's loop $loop did not run or is left running"; fi
# The logs come after every exit command. One that failed or is empty is
# named, and the driver passes.
[[ $(grep -x -e "exit command" -e "kernel of the host" "$T/calls" | tail -n 1) == kernel* ]] || fail "lab: the logs come before an exit command: $(cat "$T/calls")"
[[ $(cd "$T/out" && cat kernel-{host,worker-a,worker-b,ua-1,ua-2}.txt units-worker-{a,b}.txt relay-logs-worker-{a,b}.txt | tr '\n' ';') == \
  "kernel of the host;kernel of 10.0.0.11;kernel of 10.0.0.12;kernel of 10.78.0.21;-- No entries --;journal of 10.0.0.11;relay logs of 10.0.0.11;relay logs of 10.0.0.12;" ]] ||
  fail "lab: the logs at the exit: $(head "$T"/out/{kernel,units,relay-logs}-*)"
[[ $(grep -v '^qemu' "$T/out/missing-logs.txt") == $'units-worker-b.txt: exit 124, no content: no journal\nkernel-ua-2.txt: exit 0, no content: Hint: not allowed. Pass -q.' ]] || fail "lab: missing-logs.txt: $(cat "$T/out/missing-logs.txt")"
grep -qx 'kubectl 4: --kubeconfig lab get pods' "$T/calls" || fail "lab: kc: $(cat "$T/calls")"
# The pod name keeps its space through the lab's eval.
grep -qx 'kubectl 5: --kubeconfig lab get pod relay 1' "$T/calls" || fail "lab: await: $(cat "$T/calls")"
grep -qx "kubectl 10: --kubeconfig lab create --dry-run=server -o json -f $T/out/requests/good.json --as system:serviceaccount:x:y" "$T/calls" ||
  fail "dry: $(cat "$T/calls")"
grep -qx "kubectl 8: --kubeconfig lab create --dry-run=server -o json -f $T/out/requests/bad.json" "$T/calls" ||
  fail "dry without a user: $(cat "$T/calls")"
grep -qx 'kubectl 13: --kubeconfig lab patch --dry-run=server -o json -n voip-ns1 pod relay-1 --type=json -p \[{"op": "test"}\]' "$T/calls" ||
  fail "dry_patch: $(cat "$T/calls")"
[[ $(cat "$T/out/requests/good.json") == '{"kind": "Pod"}' && $(cat "$T/out/replies/good.txt") == '{"kind": "Pod"}' ]] ||
  fail "dry admitted: $(cat "$T/out/requests/good.json" "$T/out/replies/good.txt")"
grep -q '^Error from server (Forbidden): ' "$T/out/replies/bad.txt" || fail "dry denied: $(cat "$T/out/replies/bad.txt")"
[[ $(cat "$T/out/requests/image.json") == '[{"op": "test"}]' ]] || fail "dry_patch request: $(cat "$T/out/requests/image.json")"

# On the lab a TERM within the exit, as the runner sends to a driver that
# is ending by itself, does not cut the exit short.
cat >"$T/term.sh" <<'SH'
#!/bin/bash
set -o errexit -o nounset -o pipefail
source "$T/root/test/e2e/g2/workerdrv.sh"
at_exit 'echo "exit command" >>"$T/calls"'
at_exit 'kill $$; /bin/sleep 0.2'
drv_up
SH
chmod +x "$T/term.sh"
drive "$T/term.sh" STAGE="$T/stage"
[[ $(grep -x -e "exit command" -e "kernel of the host" -e "labcap stopped" "$T/calls") == $'labcap stopped\nexit command\nkernel of the host' ]] ||
  fail "lab: a TERM cut the exit short: $(cat "$T/calls")"

# uutils' timeout leaves TERM ignored for its command: a journalctl that
# hangs then ends only at the KILL.
mkdir "$T/deaf"
# shellcheck disable=SC2016 # the fake's own expansions
printf '#!/bin/bash\n[[ $1 != -k ]] || { k=(-k 0.2) && shift 2; }\nshift\nexec %s "${k[@]}" 0.2 "$@"\n' "$(command -v timeout)" >"$T/deaf/timeout"
printf '#!/bin/bash\ntrap "" TERM\n/bin/sleep 3\n' >"$T/deaf/journalctl"
chmod +x "$T/deaf/timeout" "$T/deaf/journalctl"
drive "$T/term.sh" STAGE="$T/stage" PATH="$T/deaf:$T/bin:$PATH"
grep -q '^kernel-host.txt: exit 137, ' "$T/out/missing-logs.txt" || fail "lab: a journalctl that hangs is not killed: $(cat "$T/out/missing-logs.txt")"

# K05: the marker first, then each request as voip-controller but the
# patch, each changed only as its rule needs, in the files K05 reads.
drive "$T/root/test/e2e/g2/k05.sh" STAGE="$T/stage"
creates=$(grep -n -e '--dry-run=server' "$T/calls" | cut -d: -f1)
[[ $(grep -e '--dry-run=server' "$T/calls" | head -n 1) == *requests/marker.json* ]] || fail "k05: the marker is not first: $(cat "$T/calls")"
grep -q "denied request" "$T/out/marker.txt" || fail "k05: marker.txt is not the denial: $(cat "$T/out/marker.txt")"
(($(wc -l <<<"$creates") == 8)) || fail "k05: $(wc -l <<<"$creates") dry runs, want 8"
(($(grep -e 'create --dry-run=server' "$T/calls" | grep -c -e '--as system:serviceaccount:dra-voip-system:voip-controller$') == 7)) ||
  fail "k05: not every create as voip-controller: $(cat "$T/calls")"
grep -q -e 'patch --dry-run=server -o json -n voip-ns1 pod relay-1 --type=json -p .*rtpengine@sha256:2"}]$' "$T/calls" ||
  fail "k05: patch: $(cat "$T/calls")"
# The patch tests the init container's name before it replaces the image.
jq -e '.[0] == {op: "test", path: "/spec/initContainers/0/name", value: "install"} and .[1].op == "replace"' \
  "$T/out/requests/image-update.json" >/dev/null || fail "k05: patch request: $(cat "$T/out/requests/image-update.json")"
r=$T/out/requests
for check in "claim-twice-containers [.spec.containers[] | .name, .resources.claims[0].name] == [\"relay\", \"endpoint\", \"again\", \"endpoint\"]" \
  "claim-by-name .spec.resourceClaims == [{name: \"endpoint\", resourceClaimName: \"claim-1\"}]" \
  "sidecar-restart .spec.initContainers[0].restartPolicy == \"Always\"" \
  "sidecar-command .spec.initContainers[0].command[2] == \"/tmp/x\"" \
  "controller-copy .metadata == {name: \"k05-control\", namespace: \"voip-ns1\"} and .spec.nodeName == null and .spec.priority == null"; do
  jq -e "${check#* }" "$r/${check%% *}.json" >/dev/null || fail "k05: ${check%% *}: $(cat "$r/${check%% *}.json")"
done
for f in policies.json bindings.json relay-1.json marker.txt replies/{claim-twice-containers,claim-by-name,sidecar-restart,sidecar-command,image-update,controller-copy}.txt; do
  [[ -s $T/out/$f ]] || fail "k05: no $f"
done

# A marker that is never denied is left for the judge.
drive "$T/root/test/e2e/g2/k05.sh" STAGE="$T/stage" FAKE_MARKER_ADMITTED=1
[[ $(jq -r .kind "$T/out/marker.txt") == Pod && -s $T/out/replies/controller-copy.txt ]] || fail "k05 with the marker admitted: $(cat "$T/calls")"

# NG08: each restart request in voip-ns1 as voip-controller, then its
# control in ng08-free as the administrator, and both replays.
drive "$T/root/test/e2e/g2/k05.sh" STAGE="$T/stage" K05_SET=ng08
jq -e '.kind == "Namespace"' "$T/out/namespace-ng08-free.json" >/dev/null || fail "ng08: no namespace: $(cat "$T/calls")"
jq -e '.metadata.labels["pod-security.kubernetes.io/enforce"] == "privileged"' "$T/namespace.json" >/dev/null ||
  fail "ng08: namespace sent: $(cat "$T/namespace.json")"
for check in "restart-rules .spec.containers[0] | .restartPolicy == \"Never\" and .restartPolicyRules[0].action == \"Restart\"" \
  "restart-all .spec.containers[0].restartPolicyRules[0].action == \"RestartAllContainers\"" \
  "pod-on-failure .spec.restartPolicy == \"OnFailure\" and .metadata.namespace == \"voip-ns1\"" \
  "control-restart-all .spec.containers[0].restartPolicyRules[0].action == \"RestartAllContainers\" and .metadata.namespace == \"ng08-free\"" \
  "control-pod-on-failure .spec.restartPolicy == \"OnFailure\" and .metadata.namespace == \"ng08-free\"" \
  "replay-relay-2 .metadata == {name: \"k05-replay-2\", namespace: \"voip-ns2\"}"; do
  jq -e "${check#* }" "$r/${check%% *}.json" >/dev/null || fail "ng08: ${check%% *}: $(cat "$r/${check%% *}.json")"
done
for n in control-restart-rules control-restart-all control-pod-on-failure; do
  grep -q -e "-f $r/$n.json$" "$T/calls" || fail "ng08: $n not as the administrator: $(cat "$T/calls")"
  jq -e '.metadata.namespace == "ng08-free" and .spec.hostNetwork == null' "$r/$n.json" >/dev/null ||
    fail "ng08: $n not in ng08-free off the host network: $(cat "$r/$n.json")"
  jq -e '.spec.hostNetwork' "$r/${n#control-}.json" >/dev/null || fail "ng08: ${n#control-} off the host network: $(cat "$r/${n#control-}.json")"
done
for n in restart-rules restart-all pod-on-failure replay-relay-1 replay-relay-2; do
  grep -q -e "-f $r/$n.json --as system:serviceaccount:dra-voip-system:voip-controller$" "$T/calls" ||
    fail "ng08: $n not as voip-controller: $(cat "$T/calls")"
done
(($(grep -c -e '--dry-run=server' "$T/calls") == 10)) || fail "ng08: $(grep -c -e '--dry-run=server' "$T/calls") dry runs, want 10"

# K06's override variant: relay-2 with each restart override, as
# voip-controller, in voip-ns2.
drive "$T/root/test/e2e/g2/k05.sh" STAGE="$T/stage" K05_SET=k06
jq -e '.metadata.namespace == "voip-ns2" and (.spec.containers[] | select(.name == "relay") | .restartPolicy) == "Always"' \
  "$r/override-container-always.json" >/dev/null || fail "k06 override: $(cat "$r/override-container-always.json")"
jq -e '.metadata.namespace == "voip-ns2" and .spec.restartPolicy == "OnFailure"' "$r/override-pod-on-failure.json" >/dev/null ||
  fail "k06 override: $(cat "$r/override-pod-on-failure.json")"
for n in override-container-always override-pod-on-failure; do
  grep -q -e "-f $r/$n.json --as system:serviceaccount:dra-voip-system:voip-controller$" "$T/calls" || fail "k06 override: $n not as voip-controller"
done

# K06: the binding narrowed with a test op on its namespaces and put back,
# also when the driver stops before the end.
# A marker refused by something else than relay-pods is not admitted.
echo '["voip-ns1","voip-ns2"]' >"$T/binding"
rm -rf "$T/out" && mkdir "$T/out"
if env T="$T" PATH="$T/bin:$PATH" STAGE="$T/stage" FAKE_NS2_FORBIDDEN=1 "$T/root/test/e2e/g2/k06.sh" "$T/out" >/dev/null 2>&1; then
  fail "k06: went on with marker-ns2 forbidden by another check"
fi
for admitted in "" yes; do
  echo '["voip-ns1","voip-ns2"]' >"$T/binding"
  rm -f "$T/patches" "$T/killed" "$T/logreads" "$T/reads" "$T/restart-seen" "$T/sleeps"
  rm -rf "$T/out" "$T/calls"
  mkdir "$T/out"
  rc=0
  env T="$T" PATH="$T/bin:$PATH" STAGE="$T/stage" FAKE_NS1_ADMITTED=$admitted "$T/root/test/e2e/g2/k06.sh" "$T/out" >/dev/null 2>&1 || rc=$?
  ((rc == 0)) || fail "k06 ns1 admitted '$admitted': exit $rc"
  [[ $(cat "$T/binding") == '["voip-ns1","voip-ns2"]' ]] || fail "k06 ns1 admitted '$admitted': binding left at $(cat "$T/binding")"
  jq -e '.[0] == {op: "test", path: "/spec/matchResources/namespaceSelector/matchExpressions/0/values", value: ["voip-ns1", "voip-ns2"]}' \
    <<<"$(head -n 1 "$T/patches")" >/dev/null || fail "k06: first patch: $(head -n 1 "$T/patches")"
  jq -e '.spec.matchResources.namespaceSelector.matchExpressions[0].values == ["voip-ns1", "voip-ns2"]' "$T/out/binding-restored.json" >/dev/null ||
    fail "k06: binding-restored.json: $(cat "$T/out/binding-restored.json")"
done
jq -e '.spec.matchResources.namespaceSelector.matchExpressions[0].values == ["voip-ns1"]' "$T/out/binding-narrowed.json" >/dev/null ||
  fail "k06: binding-narrowed.json: $(cat "$T/out/binding-narrowed.json")"
# The last run had marker-ns1 admitted, and left the replies and the
# second start for the judge.
[[ $(cat "$T/out/replies/marker-ns1.txt") == '{"kind": "Pod"}' && -s $T/out/window.json && -s $T/out/replies/marker-ns2-restored.txt ]] ||
  fail "k06 ns1 admitted: $(ls -R "$T/out")"
grep -qx 'log marker-ns1 not denied by relay-pods within 60 s' "$T/calls" || fail "k06 ns1 admitted: not logged"
# So does one whose marker is admitted with the binding put back.
echo '["voip-ns1","voip-ns2"]' >"$T/binding"
rm -f "$T/killed" "$T/logreads" "$T/reads" "$T/restart-seen" "$T/sleeps"
drive "$T/root/test/e2e/g2/k06.sh" STAGE="$T/stage" FAKE_RELAY2_NODE=worker-b FAKE_RESTORED_ADMITTED=1
[[ $(cat "$T/out/replies/marker-ns2-restored.txt") == '{"kind": "Pod"}' ]] || fail "k06 restored marker: $(cat "$T/out/replies/marker-ns2-restored.txt")"
grep -qx 'log marker-ns2-restored not denied by relay-pods within 60 s' "$T/calls" || fail "k06 restored marker admitted: not logged"
# When the binding is not put back at first, the exit puts it back, and the
# file still has it as it was for the marker.
echo '["voip-ns1","voip-ns2"]' >"$T/binding"
rm -f "$T/killed" "$T/logreads" "$T/reads" "$T/restart-seen" "$T/sleeps"
drive "$T/root/test/e2e/g2/k06.sh" STAGE="$T/stage" FAKE_RELAY2_NODE=worker-b FAKE_RESTORE_FAILS=1 FAKE_RESTORED_ADMITTED=1
[[ $(cat "$T/binding") == '["voip-ns1","voip-ns2"]' ]] || fail "k06 restore failed once: binding left at $(cat "$T/binding")"
jq -e '.spec.matchResources.namespaceSelector.matchExpressions[0].values == ["voip-ns1"]' "$T/out/binding-restored.json" >/dev/null ||
  fail "k06 restore failed once: binding-restored.json: $(cat "$T/out/binding-restored.json")"
echo '["voip-ns1","voip-ns2"]' >"$T/binding"
rm -f "$T/killed" "$T/logreads" "$T/reads" "$T/restart-seen" "$T/sleeps"
drive "$T/root/test/e2e/g2/k06.sh" STAGE="$T/stage" FAKE_RELAY2_NODE=worker-b
grep -q '/proc/11/stat.*== 101 .*kill -9 11' "$T/scripts" || fail "k06: the kill is not of rtpengine 11 at tick 101: $(grep 'kill' "$T/scripts")"
jq -e '. == {pid: 11, startTicks: 101, comm: "rtpengine", alive: true, at: 1797000000000000005, atTicks: 5000}' "$T/out/kill.json" >/dev/null ||
  fail "k06: kill.json: $(cat "$T/out/kill.json")"
(($(cat "$T/sleeps") >= 65)) || fail "k06: watched $(cat "$T/sleeps") s after the answer, want at least 65"
jq -e '.end == 1797000000000000000' "$T/out/window.json" >/dev/null || fail "k06: window.json's end is not the node's time: $(cat "$T/out/window.json")"
grep -q '/proc/7/stat.*== 77 .*kill 7$' "$T/scripts" || fail "k06: the sampling loop was not stopped: $(grep kill "$T/scripts")"
jq -e '.spec.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[0].matchFields[0].values == ["worker-b"] and
  (.spec.containers[] | select(.name == "relay") | .restartPolicy) == "Always"' "$T/scratch-1.json" >/dev/null ||
  fail "k06: scratch-1: $(cat "$T/scratch-1.json")"
# NG06's scratch-2: relay-2's spec on relay-1's node, with no restart
# override, created after the mark of that node.
jq -e '.spec.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms[0].matchFields[0].values == ["worker-a"] and
  (.spec.containers[] | select(.name == "relay") | .restartPolicy) == null and .metadata.namespace == "voip-ns2"' "$T/scratch-2.json" >/dev/null ||
  fail "k06: scratch-2: $(cat "$T/scratch-2.json")"
# The mark before scratch-2 and the last log are of relay-1's node; the
# log before it of scratch-1's, relay-2's node.
create=$(grep -n 'create --as' "$T/calls" | sed -n '2s/:.*//p')
[[ $(head -n "$create" "$T/calls" | grep '^node_log ' | tail -n 1) == "node_log worker-a" ]] || fail "k06: scratch-2's mark not of worker-a: $(grep '^node_log' "$T/calls")"
[[ $(grep '^node_log ' "$T/calls" | tail -n 2 | tr '\n' ' ') == "node_log worker-b node_log worker-a " ]] ||
  fail "k06: the end's logs: $(grep '^node_log' "$T/calls" | tail -n 2)"
for f in binding-before.json binding-narrowed.json binding-restored.json relay-2-before.json relay-2-after.json scratch-1-before.json \
  scratch-1.json kill.json window.json mark.json claim-scratch-1.json objects/relayepochs.json objects/blockquarantines.json \
  replies/marker-ns2.txt replies/marker-ns1.txt replies/marker-ns2-restored.txt sandbox-before.txt sandbox-after.txt \
  samples-scratch-1.tsv node-end.log watch-slices.json watch-slices.whole scratch-2.json claim-scratch-2.json mark-scratch-2.json \
  node-scratch-2-end.log; do
  [[ -e $T/out/$f ]] || fail "k06: no $f"
done
rm -f "$T/killed" "$T/logreads" "$T/reads" "$T/restart-seen"
# A scratch-2 that never gets Ready ends neither the run nor K06's
# evidence; only its claim is missing.
echo '["voip-ns1","voip-ns2"]' >"$T/binding"
rm -f "$T/sleeps"
drive "$T/root/test/e2e/g2/k06.sh" STAGE="$T/stage" FAKE_RELAY2_NODE=worker-b FAKE_S2_PENDING=1
for f in kill.json window.json node-end.log binding-restored.json objects/relayepochs.json node-scratch-2-end.log; do
  [[ -e $T/out/$f ]] || fail "k06 with scratch-2 Pending: no $f"
done
[[ ! -e $T/out/claim-scratch-2.json ]] || fail "k06 with scratch-2 Pending: claim-scratch-2.json"
grep -qx 'log scratch-2 not Ready within 300 s' "$T/calls" || fail "k06 with scratch-2 Pending: not logged"
rm -f "$T/killed" "$T/logreads" "$T/reads" "$T/restart-seen" "$T/sleeps"
# A second start that is authorized is left for the judge.
echo '["voip-ns1","voip-ns2"]' >"$T/binding"
drive "$T/root/test/e2e/g2/k06.sh" STAGE="$T/stage" FAKE_RELAY2_NODE=worker-b FAKE_ANSWER=OK
grep -q '"result":"OK"' "$T/out/node-end.log" || fail "k06 authorized: node-end.log: $(cat "$T/out/node-end.log")"
(($(cat "$T/sleeps") >= 65)) || fail "k06 authorized: watched $(cat "$T/sleeps") s after the answer, want at least 65"
rm -f "$T/killed" "$T/logreads" "$T/reads" "$T/restart-seen" "$T/sleeps"
# So is one that never asked AuthorizeStart.
echo '["voip-ns1","voip-ns2"]' >"$T/binding"
drive "$T/root/test/e2e/g2/k06.sh" STAGE="$T/stage" FAKE_RELAY2_NODE=worker-b FAKE_ANSWER=none
grep -qx 'log no answer to AuthorizeStart of claim uid-s1 within 300 s' "$T/calls" || fail "k06 without an answer: not logged"
for f in window.json node-end.log samples-scratch-1.tsv claim-scratch-2.json objects/relayepochs.json; do
  [[ -e $T/out/$f ]] || fail "k06 without an answer: no $f"
done
rm -f "$T/killed" "$T/logreads" "$T/reads" "$T/restart-seen"

# The helpers: exit commands last first and on failure, background PIDs
# stopped, watches that ran to the end, the node's last event, a node
# command on the lab, and samples of a real process tree through a fake
# podman exec and crictl.
# A loop in the node outlives the exec that started it, as in a real node.
cat >"$T/bin/podman" <<'SH'
#!/bin/bash
[[ $5 == *while* ]] || exec bash -c "$5"
setsid bash -c "$5" &
SH
cat >"$T/bin/crictl" <<'SH'
#!/bin/bash
# FAKE_CRICTL_FAIL names the commands that fail.
[[ " ${FAKE_CRICTL_FAIL:-} " != *" $1 "* ]] || exit 1
case $1 in
ps) [[ $* != *"--pod sb1"* ]] || echo c1 ;;
inspect) cat "$T/tree.pid" ;;
exec)
  echo "${*:2}" >"$T/exec.args"
  echo "voip-relay run: gateIngress: listen udp 10.0.0.1:20000: bind: address already in use" >&2
  exit 1 ;;
esac
SH
sed -i "1a T=$T" "$T/bin/crictl"
# pgrep finds the first process of the tree as the rtpengine.
printf '#!/bin/bash\ncat "%s/tree.pid"\n' "$T" >"$T/bin/pgrep"
chmod +x "$T/bin/podman" "$T/bin/crictl" "$T/bin/pgrep"
cat >"$T/helpers.sh" <<'SH'
#!/bin/bash
set -o errexit -o nounset -o pipefail
source "$T/root/test/e2e/g2/workerdrv.sh"
runtime=podman
drv_up
at_exit 'echo one >>"$T/calls"'
at_exit 'echo two >>"$T/calls"'
bg sleep 300
echo "$!" >"$T/bg.pid"
watch_to watch-slices.json resourceslices
watch_to watch-dead.json deadthing
sleep 0.5
end_watches
node_mark worker-x mark.json
node_sh worker-b 'echo "a b"
echo c' >"$out/node_sh.txt" || true
if [[ -z ${STAGE:-} ]]; then
  # A process outside the first's PID namespace, and one that joined it
  # as crictl exec does.
  /bin/sleep 300 &
  echo "$!" >"$out/outside.pid"
  if [[ -n $FAKE_PIDNS ]]; then
    nsenter -t "$(cat "$T/tree.pid")" -p --preserve-credentials /bin/sleep 300 &
    echo "$!" >"$out/nsenter.pid"
  fi
  guest_load worker-x rtpengine
  # The loop for a process that is gone.
  timeout -k 5 30 bash -c "$load" load none "$(bash -c 'echo $$')" >"$out/load-gone.txt" || true
  samples worker-x sb1 300 samples.tsv
  FAKE_CRICTL_FAIL="ps inspect" samples worker-x sb1 300 samples-fail.tsv
  FAKE_CRICTL_FAIL=inspect samples worker-x sb1 300 samples-inspect-fail.tsv
  sleep 1
  kill "$(cat "$out/outside.pid")"
  # A loop whose PID now has other start ticks is not stopped.
  /bin/sleep 300 &
  decoy=$!
  echo "# pid $decoy 1" >"$out/decoy.tsv"
  samples_stop worker-x decoy.tsv
  # A killed decoy that is not reaped yet is a zombie.
  if [[ $(ps -o stat= -p "$decoy") == [^Z]* ]]; then echo alive >"$out/decoy.txt"; fi
  kill "$decoy"
  /bin/sleep 300 &
  read -r st <"/proc/$!/stat"
  f=(${st##*) })
  # A younger process is listed first, as a probe may be.
  printf '%s\n' "$$ $((f[19] + 1)) sleep" "$! ${f[19]} sleep" >"$out/victim.txt"
  kill_listed worker-x victim.txt sleep kill.json
  cut -d ' ' -f 22 /proc/self/stat >"$out/later.txt"
  # A holder that listens and one only bound, on ports below 32768, where
  # Linux's ports for outgoing connections start by default. Each waits up
  # to 30 s: a gate under load has delayed perl's start past 10 s.
  port=$((20000 + RANDOM % 10000))
  hold worker-x listen "$port" hold-listen.log
  hold worker-x bound $((port + 1)) hold-bound.log
  for _ in {1..300}; do
    grep -qx 'listen [0-9]*' "$out/hold-listen.log" && grep -qx 'bound [0-9]*' "$out/hold-bound.log" && break
    sleep 0.1
  done
  echo hi >"/dev/tcp/127.0.0.1/$port"
  if echo hi 2>/dev/null >"/dev/tcp/127.0.0.1/$((port + 1))"; then echo connected >"$out/bound-connect.txt"; fi
  # A client that keeps its end open while the holder closes its own, as
  # Kamailio's gate may when RTPengine is killed: the port stays in
  # FIN_WAIT_2 when a new holder binds it.
  exec 7<>"/dev/tcp/127.0.0.1/$port"
  for _ in {1..300}; do (($(grep -c '^accept ' "$out/hold-listen.log") == 2)) && break; sleep 0.1; done
  samples_stop worker-x hold-listen.log
  read -r p _ < <(sed -n '1s/^# pid //p' "$out/hold-listen.log")
  for _ in {1..300}; do kill -0 "$p" 2>/dev/null || break; sleep 0.1; done
  # PROC_ROOT keeps ss off sock_diag, which would load kernel modules.
  PROC_ROOT=/proc ss -Htan state fin-wait-2 "sport = :$port" >"$out/fin-wait.txt"
  hold worker-x listen "$port" hold-again.log
  for _ in {1..300}; do grep -qx 'listen [0-9]*' "$out/hold-again.log" && break; sleep 0.1; done
  exec 7>&-
  # An echo holder sends a line back.
  hold worker-x echo $((port + 2)) hold-echo.log
  for _ in {1..300}; do grep -qx 'echo [0-9]*' "$out/hold-echo.log" && break; sleep 0.1; done
  exec 7<>"/dev/tcp/127.0.0.1/$((port + 2))"
  echo hi >&7
  read -r -t 5 back <&7 || true
  echo "${back:-}" >"$out/echo-back.txt"
  exec 7>&-
  # connect: the echo holder's line back, a listener that sends nothing,
  # and a port only bound.
  node_sh worker-x "$connect; connect $((port + 2))" >"$out/connect-echo.txt"
  node_sh worker-x "$connect; connect $port" >"$out/connect-silent.txt"
  node_sh worker-x "$connect; connect $((port + 1))" >"$out/connect-bound.txt"
  # RTPengine's TCP NG replies end with no newline.
  # shellcheck disable=SC2016 # perl's own
  perl -MSocket -e 'socket(S, PF_INET, SOCK_STREAM, 0); bind(S, pack_sockaddr_in($ARGV[0], inet_aton("127.0.0.1"))) or die;
    listen(S, 1); open(F, ">", $ARGV[1]) && close(F); alarm 10; accept(C, S); sysread(C, my $b, 999); syswrite(C, "c1 d6:result4:ponge"); sleep 3' \
    $((port + 5)) "$out/pong.ready" &
  for _ in {1..100}; do [[ -e $out/pong.ready ]] && break; sleep 0.1; done
  node_sh worker-x "$connect; connect $((port + 5))" >"$out/connect-pong.txt"
  # A listener whose backlog is full: connect's SYNs go unanswered.
  # shellcheck disable=SC2016 # perl's own
  perl -MSocket -e 'socket(S, PF_INET, SOCK_STREAM, 0); bind(S, pack_sockaddr_in($ARGV[0], inet_aton("127.0.0.1"))) or die;
    listen(S, 0); open(F, ">", $ARGV[1]) && close(F); sleep 30' $((port + 6)) "$out/full.ready" &
  full=$!
  for _ in {1..100}; do [[ -e $out/full.ready ]] && break; sleep 0.1; done
  exec 7<>"/dev/tcp/127.0.0.1/$((port + 6))"
  node_sh worker-x "$connect; connect $((port + 6))" >"$out/connect-full.txt"
  exec 7>&-
  kill "$full"
  # A connected holder does not listen, so a listener with SO_REUSEADDR,
  # as RTPengine's, binds its port beside it.
  hold worker-x connected $((port + 7)) hold-connected.log
  for _ in {1..300}; do grep -qx 'connected [0-9]*' "$out/hold-connected.log" && break; sleep 0.1; done
  ss -Htan "sport = :$((port + 7))" >"$out/connected-ss.txt"
  # shellcheck disable=SC2016 # perl's own
  perl -MSocket -e 'socket(S, PF_INET, SOCK_STREAM, 0); setsockopt(S, SOL_SOCKET, SO_REUSEADDR, 1);
    bind(S, pack_sockaddr_in($ARGV[0], inet_aton("127.0.0.1"))) && listen(S, 1) && print "beside\n"' $((port + 7)) >"$out/connected-beside.txt"
  # An NG ping to a responder gets its pong, and one to a closed port none.
  # shellcheck disable=SC2016 # perl's own
  perl -MSocket -e 'socket(S, PF_INET, SOCK_DGRAM, 0); bind(S, pack_sockaddr_in($ARGV[0], inet_aton("127.0.0.1"))) or die;
    open(F, ">", $ARGV[1]) && close(F); my $p = recv(S, my $b, 999, 0); my ($c) = split / /, $b; send(S, "$c d6:result4:ponge", 0, $p)' \
    $((port + 3)) "$out/responder.ready" &
  for _ in {1..100}; do [[ -e $out/responder.ready ]] && break; sleep 0.1; done
  ng_ping worker-x 127.0.0.1 127.0.0.1 $((port + 3)) ping-open.txt
  ng_ping worker-x 127.0.0.1 127.0.0.1 $((port + 4)) ping-closed.txt
fi
false
SH
chmod +x "$T/helpers.sh"
# The relay container: a first process with five children, in PID and
# network namespaces of its own where the host allows them; CI must. Two
# are named rtpengine and wait on a FIFO, one of them with --version. The
# fifth leaves a child, an rtpengine --version that ended, as a zombie.
mkdir "$T/rtpengine"
ln -s "$(command -v bash)" "$T/rtpengine/rtpengine"
mkfifo "$T/rtpengine/fifo"
cat >"$T/rtpengine/zombie" <<'SH'
#!/bin/bash
# bash would reap an rtpengine that ends before the exec; sleep does not.
"${0%/*}/rtpengine" -c 'until [[ $(</proc/$PPID/comm) == sleep ]]; do :; done' x --version &
exec sleep 300
SH
chmod +x "$T/rtpengine/zombie"
pidns=(unshare --user --map-root-user --pid --net --fork --mount-proc --kill-child)
if ! "${pidns[@]}" ip link set lo up 2>/dev/null; then
  [[ ${CI:-} != true ]] || fail "no PID namespace from ${pidns[*]}"
  echo "workerdrv_test.sh: no PID namespace, its members are not checked" >&2
  pidns=()
fi
# shellcheck disable=SC2016 # the container's shell expands it
"${pidns[@]}" bash -c 'sleep 300 & sleep 300 &
for arg in --config-file=none --version; do "$0/rtpengine" -c "read -rt 300 _ <>\"\$0\"" "$0/fifo" "$arg" & done
"$0/zombie" &
wait' "$T/rtpengine" &
tree=$! first=$! kids=()
# With all five there, unshare has mapped the user, which it does only
# after its fork: before that, ip has no rights in the namespace.
for _ in {1..300}; do
  ((!${#pidns[@]})) || first=$(cat "/proc/$tree/task/$tree/children")
  first=${first// /}
  [[ -z $first ]] || read -ra kids <"/proc/$first/task/$first/children" || true
  ((${#kids[@]} < 5)) || break
  sleep 0.1
done
if ((${#kids[@]} < 5)); then
  fail "the relay container has ${#kids[@]} of its 5 children after 30 s"
  exit 1
fi
echo "$first" >"$T/tree.pid"
for _ in {1..300}; do
  zombie=$(cat "/proc/${kids[4]}/task/${kids[4]}/children")
  zombie=${zombie// /}
  [[ -z $zombie || $(ps -o stat= -p "$zombie") != Z* ]] || break
  sleep 0.1
done
# The helpers run in the first's network namespace: no other job on the
# host holds their ports there.
netns=()
if ((${#pidns[@]})); then
  netns=(nsenter -t "$first" -U -n --preserve-credentials)
  "${netns[@]}" ip link set lo up
fi
for mode in STAGE= "STAGE=$T/stage"; do
  rm -rf "$T/out" "$T/calls" "$T/bg.pid" "$T/watch.pids"
  mkdir "$T/out"
  rc=0
  env T="$T" PATH="$T/bin:$PATH" FAKE_PIDNS="${pidns[*]}" "$mode" "${netns[@]}" "$T/helpers.sh" "$T/out" || rc=$?
  ((rc == 1)) || fail "$mode helpers: exit $rc, want 1"
  [[ $(grep -x -e one -e two -e 'finish 1' "$T/calls" | tr '\n' ' ') == "two one $([[ $mode == STAGE= ]] && echo 'finish 1 ')" ]] ||
    fail "$mode exit commands: $(cat "$T/calls")"
  [[ -s $T/bg.pid && -s $T/watch.pids ]] || fail "$mode: no PID of the background process or of the watches"
  while read -r p; do
    if running "$p"; then fail "$mode: process $p left running"; fi
  done < <(cat "$T/bg.pid" "$T/watch.pids")
  [[ $mode == STAGE= ]] || [[ $(cat "$T/out/labcap.exit") == 0 ]] || fail "$mode: labcap was not stopped"
  [[ -e $T/out/watch-slices.whole && ! -e $T/out/watch-dead.whole ]] || fail "$mode watches: $(ls "$T/out")"
  [[ $(cat "$T/out/mark.json") == '{"seq":2}' ]] || fail "$mode mark: $(cat "$T/out/mark.json")"
  [[ $(cat "$T/out/node_sh.txt") == $'a b\nc' ]] || fail "$mode node_sh: $(cat "$T/out/node_sh.txt")"
  [[ $mode != STAGE= ]] && continue
  read -r loop _ < <(sed -n '1s/^# pid //p' "$T/out/samples.tsv")
  if [[ -z $loop ]] || running "$loop"; then fail "the sampling loop $loop is left running"; fi
  first=$(cat "$T/tree.pid")
  read -ra st <<<"$(sed 's/.*) //' "/proc/$first/stat")"
  if ! grep -qE "^[0-9]+ $first ${st[19]} bash$" "$T/out/samples.tsv" || (($(grep -c ' sleep$' "$T/out/samples.tsv") < 2)); then
    fail "samples of $first: $(head -n 3 "$T/out/samples.tsv")"
  fi
  # The one rtpengine that is not there for its version.
  if ((${#pidns[@]})); then
    listed=$(awk '$4 == "rtpengine" {print $2}' "$T/out/samples.tsv" | sort -u)
    if [[ ! $listed =~ ^[0-9]+$ ]] || grep -qzx -e --version "/proc/$listed/cmdline"; then
      fail "samples list these rtpengines: $listed"
    fi
    read -ra st <<<"$(sed 's/.*) //' "/proc/$zombie/stat")"
    listed=$(sed -n 's/^[0-9]* \(.* rtpengine?.*\)/\1/p' "$T/out/samples.tsv" | sort -u)
    [[ $listed == "$zombie ${st[19]} rtpengine?Z" ]] || fail "samples list these without an argv: $listed, want the zombie $zombie"
  fi
  # Each process of the namespace, also one outside the first's tree, and
  # none outside the namespace.
  outside=$(cat "$T/out/outside.pid") joined=$outside
  if ((${#pidns[@]})); then
    if grep -qE "^[0-9]+ $outside [0-9]+ sleep$" "$T/out/samples.tsv"; then fail "samples list $outside outside the namespace"; fi
    joined=$(cat "/proc/$(cat "$T/out/nsenter.pid")/task/$(cat "$T/out/nsenter.pid")/children")
  fi
  grep -qE "^[0-9]+ ${joined// /} [0-9]+ sleep$" "$T/out/samples.tsv" || fail "samples miss process $joined outside the first's tree"
  [[ $(cat "$T/out/decoy.txt" 2>/dev/null) == alive ]] || fail "samples_stop stopped a PID with other start ticks"
  [[ $(cat "$T/out/load-gone.txt") =~ ^"# pid "[0-9]+" "[0-9]+$ ]] || fail "load goes on without its process: $(head -n 3 "$T/out/load-gone.txt")"
  read -r loop _ < <(sed -n '1s/^# pid //p' "$T/out/guest-worker-x.txt")
  if [[ -z $loop ]] || running "$loop"; then fail "the loop $loop of guest_load is left running"; fi
  for l in 'cpu +([0-9]+ ?)+' 'cpu some avg10=.*' 'io full avg10=.*' 'memory some avg10=.*' "$first/task/$first [A-Z] [0-9]+ [0-9]+ [0-9]+ bash"; do
    (($(grep -cE "^[0-9]+\.[0-9]{6} $l\$" "$T/out/guest-worker-x.txt") >= 2)) || fail "guest_load has no two lines $l: $(head -n 12 "$T/out/guest-worker-x.txt")"
  done
  # A failing crictl shows in the status of each pass, with no process.
  for f in samples-fail.tsv samples-inspect-fail.tsv; do
    if ! grep -qE '^# at [0-9]+ rc 1$' "$T/out/$f" || grep -qv '^#' "$T/out/$f"; then
      fail "$f: $(head -n 3 "$T/out/$f")"
    fi
  done
  # The kill's ticks lie between the start of its process and of one
  # started after it.
  jq -e --argjson later "$(cat "$T/out/later.txt")" '.alive and .comm == "sleep" and .startTicks <= .atTicks and .atTicks <= $later' "$T/out/kill.json" >/dev/null ||
    fail "kill.json of a real process, started before tick $(cat "$T/out/later.txt"): $(cat "$T/out/kill.json")"
  # Each holder held its port until the exit stopped it by PID; the one
  # that listens logged the bytes of a connection.
  for f in hold-listen hold-bound hold-again hold-echo hold-connected; do
    read -r p _ < <(sed -n '1s/^# pid //p' "$T/out/$f.log")
    [[ $(sed -n 2p "$T/out/$f.log") == @(listen|bound|echo|connected)" $p" ]] || fail "$f.log: $(cat "$T/out/$f.log")"
    if [[ -n $p ]] && running "$p"; then
      fail "holder $p left running"
      kill "$p"
    fi
  done
  if ! grep -qE '^accept [0-9]+ 127\.0\.0\.1:[0-9]+ 3$' "$T/out/hold-listen.log" || ! grep -qE '^accept [0-9]+ 127\.0\.0\.1:[0-9]+ 0$' "$T/out/hold-listen.log"; then
    fail "hold-listen.log: $(cat "$T/out/hold-listen.log")"
  fi
  [[ ! -e $T/out/bound-connect.txt ]] || fail "a connection to the bound holder went through"
  [[ $(cat "$T/out/echo-back.txt") == hi ]] || fail "the echo holder sent back $(cat "$T/out/echo-back.txt")"
  for c in "echo:connected c1 d7:command4:pinge" silent:connected bound:refused "pong:connected c1 d6:result4:ponge" full:timeout; do
    [[ $(cat "$T/out/connect-${c%%:*}.txt") == "${c#*:}" ]] || fail "connect-${c%%:*}.txt: $(cat "$T/out/connect-${c%%:*}.txt")"
  done
  [[ $(cut -d ' ' -f 1 "$T/out/connected-ss.txt") == ESTAB ]] || fail "connected-ss.txt: $(cat "$T/out/connected-ss.txt")"
  [[ $(cat "$T/out/connected-beside.txt") == beside ]] || fail "no listener beside the connected holder"
  grep -qE '^c[0-9]+ d6:result4:ponge$' "$T/out/ping-open.txt" || fail "ping-open.txt: $(cat "$T/out/ping-open.txt")"
  [[ $(cat "$T/out/ping-closed.txt") == timeout ]] || fail "ping-closed.txt: $(cat "$T/out/ping-closed.txt")"
  [[ -s $T/out/fin-wait.txt ]] || fail "no FIN_WAIT_2 on the port before the second holder"
  # Each pass ends with its time and the listing's status 0.
  if (($(grep -cE '^# at [0-9]+ rc 0$' "$T/out/samples.tsv") < 2)) || grep -qE '^# at .* rc [1-9]' "$T/out/samples.tsv"; then
    fail "pass lines of the samples: $(grep '^#' "$T/out/samples.tsv" | head -n 3)"
  fi
done
grep -qx "on 10.0.0.12 sudo bash -s" "$T/calls" || fail "lab node_sh: $(grep '^on ' "$T/calls")"
# unshare ignores SIGTERM, and on SIGKILL its namespace ends.
pkill -P "$tree" || true
kill -KILL "$tree" || true
tree=

# F06's exec variant: a second voip-relay in relay-1's relay container,
# then the checked kill of its rtpengine, and the files F06 reads.
rm -f "$T/killed" "$T/scripts" "$T/listings" "$T/reads" "$T/logreads" "$T/exec.args"
# The fake crictl inspect names this process, whose argv the second
# voip-relay must take.
bash -c 'exec -a /opt/voip-relay/voip-relay /bin/sleep 300' &
argv=$!
echo "$argv" >"$T/tree.pid"
# A relay that runs on after the kill is left for the judge.
drive "$T/root/test/e2e/g2/f06.sh" STAGE="$T/stage" FAKE_RUNS_ON=1
[[ -s $T/out/relay-1.json && -s $T/out/node-end.log && -s $T/out/objects/blockquarantines.json ]] || fail "f06, relay-1 runs on: $(ls "$T/out")"
rm -f "$T/killed" "$T/scripts" "$T/listings" "$T/reads" "$T/logreads" "$T/exec.args"
drive "$T/root/test/e2e/g2/f06.sh" STAGE="$T/stage"
kill "$argv"
[[ $(cat "$T/exec.args" 2>/dev/null) == "c1 /opt/voip-relay/voip-relay 300" ]] ||
  fail "f06: the second voip-relay did not take the first's argv: $(cat "$T/exec.args" 2>/dev/null)"
jq -e '.status.containerStatuses[0].state.terminated != null' "$T/out/relay-1.json" >/dev/null || fail "f06: relay-1.json is not the ended container"
grep -q '"to":"Quarantined"' "$T/out/node-end.log" || fail "f06: node-end.log has no Quarantined block"
[[ $(grep -m 1 -x -e 'quarantined after the mark' -e 'log what the run left' "$T/calls") == quarantined* ]] ||
  fail "f06: went on before b1 was Quarantined after the mark: $(cat "$T/calls")"
jq -e '.container == "c1" and .rc == 1 and (.output | contains("voip-relay run: gateIngress: "))' "$T/out/exec.json" >/dev/null ||
  fail "f06: exec.json: $(cat "$T/out/exec.json")"
grep -qx 'set -- c1' "$T/scripts" || fail "f06: the second voip-relay is not in container c1: $(cat "$T/scripts")"
grep -q '/proc/11/stat.*== 101 .*kill -9 11' "$T/scripts" || fail "f06: the kill is not of rtpengine 11 at tick 101: $(grep kill "$T/scripts")"
# The node, not the runner, gives the time of the kill.
# shellcheck disable=SC2016 # the node's expansions
grep -qxF 'echo $a $(date +%s%N) $((10#${up/./} * $(getconf CLK_TCK) / 100))' "$T/scripts" || fail "f06: the kill does not take the node's time"
jq -e '.at == 1797000000000000005' "$T/out/kill.json" >/dev/null || fail "f06: kill.json: $(cat "$T/out/kill.json")"
# A child restarted at once starts in the kill's tick, which is read
# before the kill so that the judge counts it as after.
grep -A 1 -x 'read -r up _ </proc/uptime' "$T/scripts" | grep -q 'kill -9 11 ' || fail "f06: the kill's tick is not read just before the kill"
for f in relay-1-before.json relay-1.json claim-relay-1.json exec.json kill.json mark.json samples-relay-1.tsv node-end.log \
  objects/blockquarantines.json; do
  [[ -e $T/out/$f ]] || fail "f06: no $f"
done
# No argv to start: the first process is gone, crictl names no PID, or a
# kernel thread's empty cmdline.
for pid in "$argv" "" 2; do
  echo "$pid" >"$T/tree.pid"
  rm -f "$T/killed" "$T/listings" "$T/reads" "$T/logreads" "$T/exec.args"
  drive "$T/root/test/e2e/g2/f06.sh" STAGE="$T/stage"
  jq -e '.rc == 126' "$T/out/exec.json" >/dev/null || fail "f06 with PID '$pid': exec.json: $(cat "$T/out/exec.json")"
  [[ ! -e $T/exec.args ]] || fail "f06 with PID '$pid': exec ran with $(cat "$T/exec.args")"
done
rm -f "$T/killed"

# NG07: the crash of relay-1's voip-relay, kubelet restarted around the
# start of the exited container, then voip-controller replaced before
# relay-1 is deleted.
rm -f "$T/listings" "$T/reads" "$T/logreads" "$T/sleeps" "$T/scripts"
drive "$T/root/test/e2e/g2/ng07.sh" STAGE="$T/stage"
jq -e '.pid == 10 and .startTicks == 100 and .comm == "voip-relay" and .alive' "$T/out/crash.json" >/dev/null ||
  fail "ng07: crash.json: $(cat "$T/out/crash.json")"
[[ $(cat "$T/out/kubelet-invocation.txt") == $'k1\nk2' ]] || fail "ng07: kubelet-invocation.txt: $(cat "$T/out/kubelet-invocation.txt")"
grep -qx 'crictl start c1 2>&1; echo rc $?' "$T/scripts" || fail "ng07: no start of container c1: $(grep crictl "$T/scripts")"
grep -q '^rc 1$' "$T/out/crictl-start.txt" || fail "ng07: crictl-start.txt: $(cat "$T/out/crictl-start.txt")"
[[ $(tr '\n' ' ' <"$T/sleeps") == "60 120 " ]] || fail "ng07: sleeps $(cat "$T/sleeps"), want 60 then 120"
grep -qx 'relay-1 deleted after the new voip-controller' "$T/calls" || fail "ng07: relay-1 deleted before voip-controller was replaced"
grep -q -e '--watch-only' "$T/calls" || fail "ng07: the watch of voip-ns1 lists the Pods there before the crash"
jq -e '.items[0].metadata.uid == "c2"' "$T/out/controller-after.json" >/dev/null || fail "ng07: controller-after.json"
jq -e '.spec.term == 4' "$T/out/controlterm-after.json" >/dev/null || fail "ng07: controlterm-after.json"
jq -e '.status.phase == "Failed"' "$T/out/relay-1-failed.json" >/dev/null || fail "ng07: relay-1-failed.json"
jq -e '.preconditions.uid == "u1"' "$T/delete-relay-1.json" >/dev/null || fail "ng07: relay-1 not deleted by its UID: $(cat "$T/delete-relay-1.json")"
jq -e '.metadata.uid == "u2"' "$T/out/relay-1-last.json" >/dev/null || fail "ng07: relay-1-last.json is not the last read"
jq -e '.end == 1797000000000000000' "$T/out/window.json" >/dev/null || fail "ng07: window.json: $(cat "$T/out/window.json")"
# Kubelet restarts before the start of the exited container, and the
# list of voip-ns1's Pods comes after its watch started.
[[ $(grep -m 1 -e 'systemctl restart kubelet' -e 'crictl start' "$T/scripts") == "systemctl restart kubelet" ]] ||
  fail "ng07: crictl start before the kubelet restart"
if grep -qx 'pods listed before their watch' "$T/calls"; then fail "ng07: voip-ns1's Pods listed before their watch started"; fi
for f in relay-1-before.json claim-relay-1.json pods-voip-ns1-before.json controller-before.json controlterm-before.json procs-before.txt mark.json \
  samples-relay-1.tsv ledger-voip-ns1.json relay-1-last.json window.json node-end.log kubelet.log objects/blockquarantines.json watch-slices.json watch-pods-voip-ns1.json \
  watch-slices.whole watch-pods-voip-ns1.whole; do
  [[ -e $T/out/$f ]] || fail "ng07: no $f"
done
rm -f "$T/killed" "$T/kubelet-restarted" "$T/ctl-deleted" "$T/ctlreads" "$T/ctl-new"
# A voip-controller that does not come back is left for the judge.
drive "$T/root/test/e2e/g2/ng07.sh" STAGE="$T/stage" FAKE_CTL_STUCK=1
jq -e '.spec.term == 3' "$T/out/controlterm-after.json" >/dev/null || fail "ng07, voip-controller gone: controlterm-after.json"
[[ -s $T/out/node-end.log && -e $T/out/watch-pods-voip-ns1.whole ]] || fail "ng07, voip-controller gone: $(ls "$T/out")"
rm -f "$T/killed" "$T/kubelet-restarted" "$T/ctl-deleted" "$T/ctlreads" "$T/reads"
# So is a relay-1 that was made again before it was read as Failed.
drive "$T/root/test/e2e/g2/ng07.sh" STAGE="$T/stage" FAKE_RENEWED=1
jq -e '.metadata.uid == "u2"' "$T/out/relay-1-failed.json" >/dev/null || fail "ng07, relay-1 made again: relay-1-failed.json"
[[ -s $T/out/node-end.log ]] || fail "ng07, relay-1 made again: $(ls "$T/out")"
rm -f "$T/killed" "$T/kubelet-restarted" "$T/ctl-deleted" "$T/ctlreads" "$T/ctl-new"

# M17: the free block's port held, listening or only bound, before the
# Relay, and relay-m17 deleted before the holder stops.
for mode in "" bound; do
  rm -f "$T/m17-deleted" "$T/m17-looked" "$T/scripts" "$T/Relay-relay-m17.json"
  drive "$T/root/test/e2e/g2/m17.sh" STAGE="$T/stage" M17_HOLD=$mode
  grep -qx "}' ${mode:-listen} 26003" "$T/scripts" || fail "m17 '$mode': no holder of port 26003: $(grep -A 1 perl "$T/scripts" | tail -n 2)"
  jq -e --arg m "${mode:-listen}" '.pid == 9 and .startTicks == 99 and .mode == $m and .port == 26003 and .block == "b2"' "$T/out/holder.json" >/dev/null ||
    fail "m17 '$mode': holder.json: $(cat "$T/out/holder.json")"
  jq -e '.spec.nodeNames == ["worker-a"]' "$T/Relay-relay-m17.json" >/dev/null || fail "m17 '$mode': Relay: $(cat "$T/Relay-relay-m17.json")"
  [[ $(grep -x -e 'relay-m17 deleted' -e 'holder stopped' "$T/calls" | head -n 2 | tr '\n' ' ') == "relay-m17 deleted holder stopped " ]] ||
    fail "m17 '$mode': the holder stopped before relay-m17 was deleted: $(cat "$T/calls")"
  if [[ $(cat "$T/out/holder-alive.txt") != true ]] || grep -qx 'holder gone read' "$T/calls"; then
    fail "m17 '$mode': the holder was not read alive by its ticks before it stopped"
  fi
  for f in holder.log ss-before.txt mark.json events-relay-m17.json relay-m17.json claim-relay-m17.json holder-alive.txt node-end.log \
    window.json port-free.txt watch-pods-voip-ns1.json watch-pods-voip-ns1.whole; do
    [[ -e $T/out/$f ]] || fail "m17 '$mode': no $f"
  done
  jq -e '.end == 1797000000000000000' "$T/out/window.json" >/dev/null || fail "m17 '$mode': window.json: $(cat "$T/out/window.json")"
  grep -q '"seq":9,' "$T/out/node-end.log" || fail "m17 '$mode': the record ends before the last look: $(cat "$T/out/node-end.log")"
done
# The first read stays when no later one is good, and a look without its time
# does not stop the driver.
for how in fail restart; do
  rm -f "$T/m17-deleted" "$T/m17-looked"
  drive "$T/root/test/e2e/g2/m17.sh" STAGE="$T/stage" FAKE_M17_LOG=$how
  if ! grep -qx 'dravoip-event {"seq":2}' "$T/out/node-end.log" || [[ -e $T/out/node-end.log.part ]]; then
    fail "m17, the later reads $how: $(ls "$T/out"): $(cat "$T/out/node-end.log")"
  fi
done
rm -f "$T/m17-deleted" "$T/m17-looked"
drive "$T/root/test/e2e/g2/m17.sh" STAGE="$T/stage" FAKE_NO_DATE=1
[[ -s $T/out/node-end.log && ! -s $T/out/window.json ]] || fail "m17 without the node's time: $(ls -s "$T/out")"
rm -f "$T/m17-deleted" "$T/m17-looked"
# On kind the chart starts no relay again on a deadline; with no free
# block the driver stops before the holder.
rm -rf "$T/out" "$T/calls" && mkdir "$T/out"
if env T="$T" PATH="$T/bin:$PATH" STAGE= FAKE_ALL_TAKEN=1 "$T/root/test/e2e/g2/m17.sh" "$T/out" >/dev/null 2>&1; then fail "m17: went on with no free block"; fi
grep -qx 'g2_up 2 --set relay.startDeadlineSeconds=0' "$T/calls" || fail "m17 on kind: $(grep g2_up "$T/calls")"
# M18: on both workers the access batch is checked, then loaded, and
# the removal is loaded on every way out.
# shellcheck disable=SC2016 # the fake's own expansion
printf '#!/bin/sh\njq -e ".kind == \\"EndpointOwnership\\"" >/dev/null || exit 1\necho "batch $*"\n' >"$T/stage/bin/nftrules"
chmod +x "$T/stage/bin/nftrules"
for failing in "" yes; do
  rm -rf "$T/out" "$T/calls" "$T/scripts" "$T/connects" && mkdir "$T/out"
  rc=0
  env T="$T" PATH="$T/bin:$PATH" STAGE="$T/stage" FAKE_RELAY2_NODE=worker-b FAKE_M18_FAIL=$failing \
    "$T/root/test/e2e/g2/m18.sh" "$T/out" >/dev/null 2>&1 || rc=$?
  if [[ -z $failing && $rc != 0 || -n $failing && $rc == 0 ]]; then fail "m18 failing '$failing': exit $rc"; fi
  for w in worker-a worker-b; do
    grep -A 1 -x "nft -c -f - <<'BATCH'" "$T/scripts" | grep -qx "batch -node $w -access 10.77.0.10" ||
      fail "m18 failing '$failing': $w's access batch not checked: $(cat "$T/scripts")"
    grep -A 1 -x "nft  -f - <<'BATCH'" "$T/scripts" | grep -qx "batch -node $w -remove" || fail "m18 failing '$failing': no removal on $w"
    for f in nft-$w-before.json nft-$w-installed.json nft-$w-removed.json access-$w.batch; do
      [[ -e $T/out/$f ]] || fail "m18 failing '$failing': no $f"
    done
  done
  # A list, as the setup leaves it.
  jq -e '.items | length == 1' "$T/out/endpointownerships.json" >/dev/null || fail "m18 failing '$failing': endpointownerships.json is no list"
  # Each batch is checked before it is loaded.
  [[ $(grep -o -e "^nft -c -f -" -e "^nft  -f -" "$T/scripts" | head -n 2 | tr '\n' '|') == "nft -c -f -|nft  -f -|" ]] ||
    fail "m18: not checked before loaded: $(grep '^nft' "$T/scripts")"
done
# The pings to relay-1's gate, from Kamailio's node bound to its address
# and from a UA's host; the connections to its backend as root and as
# nobody; and the relays' user to an echo listener of nobody.
grep -q "c1 d6:result4:ponge" "$T/out/ping-control.txt" || fail "m18: ping-control.txt: $(cat "$T/out/ping-control.txt")"
if ! grep -q "' 10.77.0.10 10.77.0.11 25001$" "$T/scripts" || ! grep -q "' 10.77.0.21 10.77.0.11 25001$" "$T/scripts"; then
  fail "m18: pings not from Kamailio's and the UA's address to the gate: $(grep -A 1 pinge "$T/scripts")"
fi
pings=$(sed -n "/^log Kamailio's sockets/,/^log connections/p" "$T/calls")
[[ $(grep -c '^on 10.78.0.10 ' <<<"$pings") -ge 3 && $(grep -c '^on 10.78.0.21 ' <<<"$pings") == 1 ]] || fail "m18: not on cp and ua-1: $(cat "$T/calls")"
# Each on relay-1's node; the port-forward's on the runner.
[[ $(cat "$T/connects") == $'10.0.0.11 connect 26001\n10.0.0.11 connect 26001 65534\n10.0.0.11 connect 26003 10001' ]] ||
  fail "m18: connects: $(cat "$T/connects")"
if ! grep -qx "}' echo 26003" "$T/scripts" || ! grep -q "exec setpriv --reuid 65534 --regid 65534 --clear-groups perl" "$T/scripts"; then
  fail "m18: no echo listener of nobody on 26003"
fi
for f in relay-1-block.json kamailio-sockets.txt routes-kamailio.txt ping-control.txt ping-foreign.txt connect-root.txt connect-nobody.txt \
  connect-port-forward.txt listener.log echo.txt portforward.log nft-worker-a-tested.json; do
  [[ -e $T/out/$f ]] || fail "m18: no $f"
done
# A table that is gone after the tests leaves an empty listing, and the
# driver goes on.
rm -rf "$T/out" "$T/calls" "$T/scripts" "$T/connects" && mkdir "$T/out"
env T="$T" PATH="$T/bin:$PATH" STAGE="$T/stage" FAKE_RELAY2_NODE=worker-b FAKE_TABLE_GONE=1 "$T/root/test/e2e/g2/m18.sh" "$T/out" >/dev/null 2>&1 ||
  fail "m18 without a table: exit $?"
[[ -e $T/out/nft-worker-a-tested.json && ! -s $T/out/nft-worker-a-tested.json && -s $T/out/objects/blockquarantines.json ]] ||
  fail "m18 without a table: $(ls -s "$T/out")"
grep -qx 'PROC_ROOT=/proc ss -Huanp | grep kamailio' "$T/scripts" || fail "m18: Kamailio's sockets: $(grep 'ss -' "$T/scripts")"

# NG03: no pings and no listener; the offer and its delete with relay-1's
# claim and epoch from Kamailio's node, through ngsend of the stage, and
# a void reason when the stage has none.
for sender in yes ""; do
  rm -rf "$T/out" "$T/calls" "$T/scripts" "$T/stage/bin/ngsend" && mkdir "$T/out" && touch "$T/out/ngsend.jsonl"
  [[ -z $sender ]] || { printf '#!/bin/sh\n' >"$T/stage/bin/ngsend" && chmod +x "$T/stage/bin/ngsend"; }
  env T="$T" PATH="$T/bin:$PATH" STAGE="$T/stage" FAKE_RELAY2_NODE=worker-b M18_PART=ng03 "$T/root/test/e2e/g2/m18.sh" "$T/out" >/dev/null 2>&1 ||
    fail "ng03 sender '$sender': exit $?"
  for f in ping-control.txt ping-foreign.txt listener.log; do [[ ! -e $T/out/$f ]] || fail "ng03: $f"; done
  call=$(jq -r .callID "$T/out/ng03.json")
  if [[ -z $sender ]]; then
    [[ ! -e $T/out/ngsend.jsonl ]] || fail "ng03 without ngsend: an earlier run's ngsend.jsonl kept"
    [[ $(cat "$T/out/ng03-unsent.txt") == "no ngsend in the stage" ]] || fail "ng03 without ngsend: $(cat "$T/out/ng03-unsent.txt")"
    if grep -q /tmp/ngsend "$T/scripts"; then fail "ng03 ran an ngsend the stage does not have"; fi
    continue
  fi
  [[ -s $T/out/ng03-unsent.txt && -z $(cat "$T/out/ng03-unsent.txt") ]] || fail "ng03: unsent $(cat "$T/out/ng03-unsent.txt")"
  [[ -e $T/out/ngsend.jsonl ]] || fail "ng03: no ngsend.jsonl"
  grep -qx "/tmp/ngsend -ng 10.77.0.11:25001 -requests /tmp/ng03-requests.json -claim uid-1 -epoch e1 -known $call" "$T/scripts" ||
    fail "ng03: ngsend: $(grep ngsend "$T/scripts")"
  grep -qx "put 10.78.0.10 $T/stage/bin/ngsend /tmp/ngsend" "$T/calls" || fail "ng03: ngsend not put on cp: $(grep put "$T/calls")"
  jq -se --arg c "$call" '.[0].entries[:4] == [["command", "offer"], ["call-id", $c], ["from-tag", "ng03"], .[0].entries[3]] and
    (.[0].entries | map(.[0]) | .[4:]) == ["dra-proto", "dra-claim-uid", "dra-relay-epoch", "dra-request-id"] and
    .[0].entries[5][1] == "uid-1" and .[0].entries[6][1] == "e1" and .[1].entries[0] == ["command", "delete"] and .[1].entries[1][1] == $c' \
    "$T/out/ng03-requests.json" >/dev/null || fail "ng03: requests: $(cat "$T/out/ng03-requests.json")"
  grep -q "cat /var/lib/dra-voip/journal/uid-1/ng.journal" "$T/scripts" || fail "ng03: the journal of uid-1 was not read"
done
# When relay-1 has ended, kubectl forwards no port, and from [::1] alone
# when another program has the port on 127.0.0.1. Nothing connects to that
# port, and the offer and its delete are sent all the same.
printf '#!/bin/sh\n' >"$T/stage/bin/ngsend" && chmod +x "$T/stage/bin/ngsend"
for forward in none "[::1]"; do
  rm -rf "$T/out" "$T/calls" "$T/scripts" && mkdir "$T/out"
  env T="$T" PATH="$T/bin:$PATH" STAGE="$T/stage" FAKE_RELAY2_NODE=worker-b FAKE_FORWARD="$forward" M18_PART=ng03 "$T/root/test/e2e/g2/m18.sh" "$T/out" >/dev/null 2>&1 ||
    fail "ng03, port-forward $forward: exit $?"
  [[ $(cat "$T/out/connect-port-forward.txt") == "error no port-forward" ]] || fail "ng03, port-forward $forward: $(cat "$T/out/connect-port-forward.txt")"
  grep -q "^/tmp/ngsend " "$T/scripts" || fail "ng03, port-forward $forward: nothing sent"
done

# M18's keys variant: relay-s on relay-1's node, drained until its epoch
# ended, then five offers with wrong keys to relay-1's gate, the last
# with relay-s's, and no connection or ping.
rm -rf "$T/out" "$T/calls" "$T/scripts" "$T/RelayDrain-m18-keys.json" && mkdir "$T/out"
printf '#!/bin/sh\n' >"$T/stage/bin/ngsend" && chmod +x "$T/stage/bin/ngsend"
env T="$T" PATH="$T/bin:$PATH" STAGE="$T/stage" FAKE_RELAY2_NODE=worker-b M18_PART=keys "$T/root/test/e2e/g2/m18.sh" "$T/out" >/dev/null 2>&1 ||
  fail "keys: exit $?"
for f in ping-control.txt connect-root.txt connect-port-forward.txt listener.log; do [[ ! -e $T/out/$f ]] || fail "keys: $f"; done
jq -e '.spec.nodeNames == ["worker-a"]' "$T/Relay-relay-s.json" >/dev/null || fail "keys: relay-s: $(cat "$T/Relay-relay-s.json" 2>/dev/null)"
jq -e '.spec.target.relay == {namespace: "voip-ns1", name: "relay-s", uid: "ps"} and .spec.requester == "admin"' "$T/RelayDrain-m18-keys.json" >/dev/null ||
  fail "keys: drain: $(cat "$T/RelayDrain-m18-keys.json" 2>/dev/null)"
jq -se 'map(.name) == ["missing", "repeated", "proto", "forged", "stale"] and all(.[]; .entries[0] == ["command", "offer"]) and
  (.[0].entries | map(.[0]) | index("dra-request-id") == null) and (.[1].entries | map(select(.[0] == "dra-request-id")) | length == 2) and
  (.[2].entries | any(. == ["dra-proto", "3"])) and (.[3].entries | any(. == ["dra-claim-uid", "00000000-0000-4000-8000-000000000000"])) and
  (.[4].entries | any(. == ["dra-claim-uid", "uid-s"]) and any(. == ["dra-relay-epoch", "es"]))' "$T/out/keys-requests.json" >/dev/null ||
  fail "keys: requests: $(cat "$T/out/keys-requests.json")"
# Each offer breaks only its own key: the others are relay-1's.
jq -se 'def has($k; $v): any(.entries[]; . == [$k, $v]); def id: any(.entries[]; .[0] == "dra-request-id");
  (.[0] | has("dra-proto"; "2") and has("dra-claim-uid"; "uid-1") and has("dra-relay-epoch"; "e1")) and
  (.[1] | has("dra-proto"; "2") and has("dra-claim-uid"; "uid-1") and has("dra-relay-epoch"; "e1")) and
  (.[2] | has("dra-claim-uid"; "uid-1") and has("dra-relay-epoch"; "e1") and id) and
  (.[3] | has("dra-proto"; "2") and has("dra-relay-epoch"; "e1") and id) and (.[4] | has("dra-proto"; "2") and id)' \
  "$T/out/keys-requests.json" >/dev/null || fail "keys: an offer breaks more than its key: $(cat "$T/out/keys-requests.json")"
grep -q "cat /var/lib/dra-voip/journal/uid-1/ng.journal" "$T/scripts" || fail "keys: the journal of uid-1 was not read"
grep -qx "/tmp/ngsend -ng 10.77.0.11:25001 -requests /tmp/keys-requests.json -claim uid-1 -epoch e1" "$T/scripts" || fail "keys: ngsend: $(grep ngsend "$T/scripts")"
[[ -s $T/out/keys-unsent.txt && -z $(cat "$T/out/keys-unsent.txt") ]] || fail "keys: unsent $(cat "$T/out/keys-unsent.txt")"

# NG02: with relay-s drained as above, an offer, the template's offers as
# written, the first offer again with another SDP and the delete, in one
# ngsend run. On kind it stops before the cluster.
rm -rf "$T/out" "$T/calls" "$T/scripts" "$T/Relay-relay-s.json" "$T/RelayDrain-m18-keys.json" && mkdir "$T/out"
cat >"$T/stage/bin/ngsend" <<SH
#!/bin/sh
echo "\$*" >"$T/template"
echo '{"name": "1", "at": "0s", "entries": [["command", "offer"], ["call-id", "x"]]}'
echo '{"name": "7", "at": "200ms", "entries": [["call-id", "y"], ["call-id", "again"]]}'
SH
env T="$T" PATH="$T/bin:$PATH" STAGE="$T/stage" FAKE_RELAY2_NODE=worker-b M18_PART=ng02 "$T/root/test/e2e/g2/m18.sh" "$T/out" >/dev/null 2>&1 ||
  fail "ng02: exit $?"
for f in ping-control.txt connect-root.txt listener.log keys-requests.json; do [[ ! -e $T/out/$f ]] || fail "ng02: $f"; done
[[ -e $T/RelayDrain-m18-keys.json ]] || fail "ng02: relay-s was not drained"
[[ $(cat "$T/template") == "-template ng02 -claim uid-1 -epoch e1 -other-claim uid-s -other-epoch es" ]] || fail "ng02: template: $(cat "$T/template")"
jq -se 'def get($k): first(.entries[] | select(.[0] == $k))[1]; def but($k): .entries | map(select(.[0] != $k));
  map(.name) == ["offer", "1", "7", "reused", "delete"] and all(.[]; has("at") | not) and
  .[2].entries == [["call-id", "y"], ["call-id", "again"]] and
  (.[0] | get("command") == "offer" and get("dra-proto") == "2" and get("dra-claim-uid") == "uid-1" and get("dra-relay-epoch") == "e1") and
  (.[0] | but("sdp")) == (.[3] | but("sdp")) and (.[0] | get("sdp")) != (.[3] | get("sdp")) and
  (.[4] | get("command")) == "delete" and (.[4] | get("call-id")) == (.[0] | get("call-id")) and
  (.[4] | get("dra-request-id")) != (.[0] | get("dra-request-id"))' "$T/out/ng02-requests.json" >/dev/null ||
  fail "ng02: requests: $(cat "$T/out/ng02-requests.json")"
call=$(jq -r 'select(.name == "offer").entries[1][1]' "$T/out/ng02-requests.json")
grep -qx "/tmp/ngsend -ng 10.77.0.11:25001 -requests /tmp/ng02-requests.json -claim uid-1 -epoch e1 -known $call" "$T/scripts" ||
  fail "ng02: ngsend: $(grep ngsend "$T/scripts")"
[[ -s $T/out/ng02-unsent.txt && -z $(cat "$T/out/ng02-unsent.txt") ]] || fail "ng02: unsent $(cat "$T/out/ng02-unsent.txt")"
grep -q "cat /var/lib/dra-voip/journal/uid-1/ng.journal" "$T/scripts" || fail "ng02: the journal of uid-1 was not read"
rm "$T/calls"
if env T="$T" PATH="$T/bin:$PATH" STAGE= M18_PART=ng02 "$T/root/test/e2e/g2/m18.sh" "$T/out" >/dev/null 2>&1; then fail "ng02 ran on kind"; fi
if grep -q g2_up "$T/calls"; then fail "ng02 on kind: $(cat "$T/calls")"; fi

# M03's scans read this, not the host's sockets.
cat >"$T/bin/ss" <<'SH'
#!/bin/sh
[ "$PROC_ROOT $*" = "/proc -H -a -n -p -O -A inet,unix" ] || exit 9
echo 'udp UNCONN 0 0 10.77.0.11:25001 0.0.0.0:* users:(("voip-relay",pid=10,fd=3))'
exit "${FAKE_SS_RC:-0}"
SH
chmod +x "$T/bin/ss"

# A journal read that fails ends neither M18's keys variant nor M03, and
# leaves no file, nor an earlier run's.
for d in m18:keys:worker-b:ng.journal m03:::ng-relay-1.journal; do
  IFS=: read -r d part relay2 earlier <<<"$d"
  rm -rf "$T/out" "$T/calls" "$T/scripts" && mkdir "$T/out" && touch "$T/out/$earlier"
  env T="$T" PATH="$T/bin:$PATH" STAGE="$T/stage" FAKE_RELAY2_NODE="$relay2" FAKE_JOURNAL_CUT=1 M18_PART="$part" "$T/root/test/e2e/g2/$d.sh" "$T/out" >/dev/null 2>&1 ||
    fail "$d with a cut journal: exit $?"
  [[ -z $(find "$T/out" -name '*.journal*') ]] || fail "$d: a cut journal kept: $(ls "$T/out")"
done

# M18's bridge variant: ua-1 forges RTP from Kamailio's address to
# relay-1's gate and sends a control from its own, between two listings
# of the lab host's bridge table and inside a capture of worker-a's tap;
# no connection or ping. On kind, or without tcpdump, it stops before the
# rules.
cat >"$T/bin/sudo" <<'SH'
#!/bin/bash
echo "sudo $*" >>"$T/sudo"
case $* in
"-n nft -j list table bridge dravoip_lab")
  # The spoof rule has counted one packet for each injection so far.
  echo '{"nftables": [{"rule": {"comment": "dravoip:spoof-lm-ua-1", "expr": [{"counter": {"packets": '"$(cat "$T/injects" 2>/dev/null | wc -l)"'}}]}}]}' ;;
"-n tcpdump "*)
  echo $$ >"$T/tcpdump.pid"
  # tcpdump prints its counts once it is stopped.
  trap 'sleep 1; echo "0 packets dropped by kernel" >&2; exit' TERM
  echo "listening on lm-worker-a" >&2
  while :; do sleep 0.1; done ;;
esac
SH
sed -i "1a T=$T" "$T/bin/sudo"
printf '#!/bin/sh\n' >"$T/bin/tcpdump"
printf '#!/bin/sh\n' >"$T/stage/bin/injector"
chmod +x "$T/bin/sudo" "$T/bin/tcpdump" "$T/stage/bin/injector"
rm -rf "$T/out" "$T/calls" "$T/scripts" "$T/sudo" "$T/injects" && mkdir "$T/out"
env T="$T" PATH="$T/bin:$PATH" STAGE="$T/stage" FAKE_RELAY2_NODE=worker-b M18_PART=bridge "$T/root/test/e2e/g2/m18.sh" "$T/out" >/dev/null 2>&1 ||
  fail "bridge: exit $?"
for f in ping-control.txt ping-foreign.txt connect-root.txt connect-port-forward.txt listener.log keys-requests.json; do
  [[ ! -e $T/out/$f ]] || fail "bridge: $f"
done
[[ $(cut -d ' ' -f 2- "$T/sudo") == $'-n nft -j list table bridge dravoip_lab\n-n tcpdump -i lm-worker-a --immediate-mode -B 16384 -s 0 -U -w -\n-n nft -j list table bridge dravoip_lab' ]] ||
  fail "bridge: lab host commands: $(cat "$T/sudo")"
jq -se '.[0].nftables[0].rule.expr[0].counter.packets == 0 and .[1].nftables[0].rule.expr[0].counter.packets == 2' \
  "$T/out/bridge-before.json" "$T/out/bridge-after.json" >/dev/null || fail "bridge: listings not kept"
grep -qx "put 10.78.0.21 $T/stage/bin/injector /tmp/injector" "$T/calls" || fail "bridge: injector not put on ua-1: $(grep put "$T/calls")"
[[ $(cat "$T/injects") == $'10.78.0.21 /tmp/injector forge -from 10.77.0.10:5060 -to 10.77.0.11:25001 -ssrc 24301 -seq 0 -ts 0 -duration 200ms\n10.78.0.21 /tmp/injector foreign -from 10.77.0.21 -to 10.77.0.11:25001 -duration 200ms' ]] ||
  fail "bridge: injections: $(cat "$T/injects")"
[[ $(grep -c '^sent ' "$T/out/injector-forge.txt") == 2 && $(grep -c '^sent ' "$T/out/injector-foreign.txt") == 1 ]] || fail "bridge: injector output not kept"
[[ $(cat "$T/out/tcpdump.err") == *"0 packets dropped by kernel" ]] || fail "bridge: the driver ended before the capture's counts"
capture=$(cat "$T/tcpdump.pid") || true
if [[ -z $capture ]] || running "$capture"; then
  fail "bridge: the capture was left running, or its PID is missing"
  kill "$capture" || true
fi
rm -rf "$T/out" "$T/calls" "$T/scripts" && mkdir "$T/out"
if env T="$T" PATH="$T/bin:$PATH" STAGE= M18_PART=bridge "$T/root/test/e2e/g2/m18.sh" "$T/out" >/dev/null 2>&1; then fail "bridge ran on kind"; fi
[[ $(cat "$T/calls") == "fail M18's bridge variant needs the lab's bridge" ]] || fail "bridge on kind: $(cat "$T/calls")"
rm -f "$T/calls"
if (
  # shellcheck disable=SC2317 # m18.sh calls it
  command() { [[ $* != "-v tcpdump" ]] && builtin command "$@"; }
  export -f command
  env T="$T" PATH="$T/bin:$PATH" STAGE="$T/stage" M18_PART=bridge "$T/root/test/e2e/g2/m18.sh" "$T/out" >/dev/null 2>&1
); then fail "bridge ran without tcpdump"; fi
[[ $(cat "$T/calls") == "log M18's bridge variant needs tcpdump on the lab host" ]] || fail "bridge without tcpdump: $(cat "$T/calls")"
rm -f "$T/bin/sudo" "$T/bin/tcpdump"

# M03: relay-1 and relay-2 on worker-a; each rtpengine's argv read while
# its PID has the listed ticks; the offers through each gate with its
# own keys between the idle scan and the scan with the offers open, and
# the deletes after the second listing of the processes. A failed scan or
# listing leaves its status in the file.
m03() {
  rm -rf "$T/out" "$T/calls" "$T/scripts" "$T/listings2" && mkdir "$T/out"
  [[ -z ${old_file:-} ]] || touch "$T/out/$old_file"
  env T="$T" PATH="$T/bin:$PATH" STAGE="$T/stage" "$@" "$T/root/test/e2e/g2/m03.sh" "$T/out" >/dev/null 2>&1
}
rm "$T/stage/bin/ngsend"
old_file=ngsend-offer-relay-1.jsonl m03 || fail "m03 without ngsend: exit $?"
[[ ! -e $T/out/ngsend-offer-relay-1.jsonl ]] || fail "m03 without ngsend: an earlier run's output kept"
printf '#!/bin/sh\n' >"$T/stage/bin/ngsend" && chmod +x "$T/stage/bin/ngsend"
m03 FAKE_SS_RC=3 FAKE_PROCS_RC=4 || fail "m03 with a failed scan: exit $?"
[[ $(tail -n 1 "$T/out/sockets-idle.txt") == "# rc 3" ]] || fail "m03 with a failed scan: $(cat "$T/out/sockets-idle.txt")"
grep -qx '# at [0-9]* rc 4' "$T/out/procs-relay-2-after.txt" || fail "m03 with a failed listing: $(cat "$T/out/procs-relay-2-after.txt")"
m03 FAKE_NGSEND_FAIL=offer-relay-2 || fail "m03 with a failed offer: exit $?"
[[ $(jq -r .name "$T/out/ngsend-offer-relay-2.jsonl") == offer-relay-2 ]] || fail "m03 with a failed offer: ngsend's output not kept"
jq -e '.["relay-1"].unsent == "" and .["relay-2"].unsent == "ngsend exited 1: no route"' "$T/out/offers.json" >/dev/null ||
  fail "m03 with a failed offer: $(cat "$T/out/offers.json")"
# Without relay-2 Ready, or on kind without its candidate set, m03.sh
# leaves only the objects of what it writes itself.
for unready in FAKE_UNREADY=relay-2 "STAGE= FAKE_NO_CANDIDATE=1"; do
  # shellcheck disable=SC2086 # two variables
  if m03 $unready; then fail "m03 $unready: went on without relay-2"; fi
  grep -qE 'relay-2 is not Ready|no candidate set of relay-2' "$T/calls" || fail "m03 $unready: $(cat "$T/calls")"
  kept=$(cd "$T/out" && find . -name '*.json' -o -name 'ng*' -o -name 'procs-*' -o -name 'sockets-*' -o -name 'cmdline-*' | sort)
  [[ $kept == $'./claim-relay-1.json\n./claim-relay-2.json\n./endpointownerships.json\n./relay-1.json\n./relay-2.json\n./relayepochs.json' ]] ||
    fail "m03 $unready kept: $kept"
done
if m03 FAKE_NO_EPOCH2=1; then fail "m03: went on without relay-2's epoch"; fi
grep -qx "log no block of relay-2 in the RelayEpochs" "$T/calls" || fail "m03 without relay-2's epoch: $(grep '^log' "$T/calls")"
m03 || fail "m03: exit $?"
[[ $(grep '^g2_relay ' "$T/calls") == $'g2_relay voip-ns1 relay-1 worker-a\ng2_relay voip-ns2 relay-2 worker-a' ]] ||
  fail "m03: relays: $(grep '^g2_relay ' "$T/calls")"
for f in relay-{1,2}.json claim-relay-{1,2}.json relayepochs.json endpointownerships.json procs-relay-{1,2}-{before,after}.txt \
  sockets-{idle,offers}.txt ng-relay-{1,2}.journal; do
  [[ -e $T/out/$f ]] || fail "m03: no $f"
done
# shellcheck disable=SC2016 # the node's expansions
grep -q '\[\[ ${f\[19\]} == 201 \]\] && cat /proc/21/cmdline && echo end$' "$T/scripts" || fail "m03: relay-2's argv not read by its ticks"
[[ $(tr '\0' ' ' <"$T/out/cmdline-relay-1") == "rtpengine --config-file=none end" ]] || fail "m03: cmdline-relay-1: $(cat -v "$T/out/cmdline-relay-1")"
for w in before after; do
  [[ $(sed -E 's/[0-9]{19}/T/' "$T/out/procs-relay-2-$w.txt") == $'T 20 200 voip-relay\nT 21 201 rtpengine\n# at T rc 0' ]] ||
    fail "m03: procs-relay-2-$w.txt: $(cat "$T/out/procs-relay-2-$w.txt")"
done
[[ $(tail -n 1 "$T/out/sockets-offers.txt") == "# rc 0" ]] || fail "m03: sockets-offers.txt: $(cat "$T/out/sockets-offers.txt")"
# After the first listings: scan, offers, scan, listings, deletes.
order=$(grep -o -e '^PROC_ROOT=/proc ss -H' -e '^procs sb[12] | sed' -e '^/tmp/ngsend .*' "$T/scripts" | sed -n '/^PROC_ROOT/,$p')
[[ $order == $'PROC_ROOT=/proc ss -H\n/tmp/ngsend -ng 10.77.0.11:25001 -requests /tmp/offer-relay-1.json -claim uid-1 -epoch e1
/tmp/ngsend -ng 10.77.0.11:25003 -requests /tmp/offer-relay-2.json -claim uid-2 -epoch e2\nPROC_ROOT=/proc ss -H\nprocs sb1 | sed\nprocs sb2 | sed
/tmp/ngsend -ng 10.77.0.11:25001 -requests /tmp/delete-relay-1.json -claim uid-1 -epoch e1 -known m03-relay-1
/tmp/ngsend -ng 10.77.0.11:25003 -requests /tmp/delete-relay-2.json -claim uid-2 -epoch e2 -known m03-relay-2' ]] || fail "m03: node commands: $order"
for f in {offer,delete}-relay-{1,2}; do
  [[ $(<"$T/out/ngsend-$f.jsonl") == '{"name": "'"$f"'"}' ]] || fail "m03: ngsend-$f.jsonl: $(cat "$T/out/ngsend-$f.jsonl")"
done
jq -e '. == {"relay-1": {offerID: "m03-relay-1-offer", unsent: ""}, "relay-2": {offerID: "m03-relay-2-offer", unsent: ""}}' "$T/out/offers.json" >/dev/null ||
  fail "m03: offers.json: $(cat "$T/out/offers.json")"
jq -se '(.[0].entries | map(.[0])) == ["command", "call-id", "from-tag", "sdp", "dra-proto", "dra-claim-uid", "dra-relay-epoch", "dra-request-id"] and
  .[0].entries[1][1] == "m03-relay-2" and .[0].entries[5:] == [["dra-claim-uid", "uid-2"], ["dra-relay-epoch", "e2"], ["dra-request-id", "m03-relay-2-offer"]] and
  .[1].entries[:2] == [["command", "delete"], ["call-id", "m03-relay-2"]] and .[1].entries[-1] == ["dra-request-id", "m03-relay-2-delete"] and (.[1].entries | map(.[0]) | index("sdp") == null)' \
  "$T/out/offer-relay-2.json" "$T/out/delete-relay-2.json" >/dev/null || fail "m03: relay-2's requests: $(cat "$T/out/offer-relay-2.json" "$T/out/delete-relay-2.json")"
grep -q "cat /var/lib/dra-voip/journal/uid-2/ng.journal" "$T/scripts" || fail "m03: the journal of uid-2 was not read"
[[ $(<"$T/out/ng-relay-2.journal") == "journal of 10.0.0.11" ]] || fail "m03: relay-2's journal: $(cat "$T/out/ng-relay-2.journal")"
rm "$T/bin/ss"

if ((fails)); then exit 1; fi
echo "workerdrv_test.sh: ok"
