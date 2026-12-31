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

# d11_test.sh checks what d11.sh refuses before it touches the lab.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
T=$(mktemp -d)
job=
held=
trap 'kill $job $held 2>/dev/null || true; rm -rf "$T"' EXIT
fails=0
# refused runs d11.sh with its arguments and wants exit status 2, the
# usage, and nothing made in OUT.
refused() {
  local rc=0
  LAB_STATE=$T/none "$root/hack/lab/d11.sh" "$@" >"$T/out" 2>&1 || rc=$?
  if ((rc != 2)) || ! grep -q '^usage: d11.sh ' "$T/out" || [[ -e $T/run ]]; then
    echo "FAIL: d11.sh $*: exit $rc, $(cat "$T/out")" >&2
    fails=$((fails + 1))
  fi
}
mkdir "$T/stage"
refused
refused starting "$T/stage"
refused starting "$T/stage" "$T/run" extra
refused restarting "$T/stage" "$T/run"
LAB_PURPOSE=robustness refused starting "$T/stage" "$T/run"
DEMO_SEED=0 G0RUN_VARIANT=-case refused serving "$T/stage" "$T/run"
DEMO_SEED=7 G0RUN_VARIANT='' refused serving "$T/stage" "$T/run"

# labctl revert takes the lab lock, as the real one does; the state has
# no build.json, so a run that gets the lock stops at its first record.
H=$T/home
mkdir -p "$H/dra-voip-remote" "$T/state/builds/b1" "$T/state/bin/current"
echo b1 >"$T/state/current"
cat >"$T/state/bin/current/labctl" <<'SH'
#!/bin/bash
exec 8>>"$HOME/.dra-voip-lab.lock"
flock -n 8 || { echo "labctl: the lab is locked ($HOME/.dra-voip-lab.lock)"; exit 1; }
SH
chmod +x "$T/state/bin/current/labctl"
# d11 OUT runs d11.sh's variant starting into OUT and puts its status in rc.
d11() {
  rc=0
  HOME=$H LAB_STATE=$T/state "$root/hack/lab/d11.sh" starting "$T/stage" "$T/$1" >"$T/out" 2>&1 </dev/null || rc=$?
}

# With the lock held elsewhere, also by the revert: 75, QUIET stays.
touch "$H/dra-voip-remote/QUIET"
timeout -k 5 60 flock "$H/.dra-voip-lab.lock" sleep 60 &
holder=$!
for _ in $(seq 50); do
  flock -n "$H/.dra-voip-lab.lock" true || break
  sleep 0.1
done
d11 locked
((rc == 75)) || { echo "FAIL: with the lock held: exit $rc, $(cat "$T/out")" >&2; fails=$((fails + 1)); }
[[ -e $H/dra-voip-remote/QUIET ]] || { echo "FAIL: with the lock held: QUIET removed" >&2; fails=$((fails + 1)); }
kill "$holder"
wait "$holder" || true

# A run that stops keeps QUIET that another set and marks the lab to
# revert; one that set QUIET removes it.
d11 other
[[ -e $H/dra-voip-remote/QUIET ]] || { echo "FAIL: a run removed QUIET that another set" >&2; fails=$((fails + 1)); }
jq -e '.runID == "d11-starting"' "$T/state/builds/b1/needs-revert" >/dev/null ||
  { echo "FAIL: no needs-revert mark, exit $rc, $(cat "$T/out")" >&2; fails=$((fails + 1)); }
rm "$H/dra-voip-remote/QUIET"
d11 own
[[ ! -e $H/dra-voip-remote/QUIET ]] || { echo "FAIL: a run left its own QUIET" >&2; fails=$((fails + 1)); }
# A lab host without dra-voip-remote gets it.
rm -r "$H/dra-voip-remote"
d11 fresh
grep -q 'QUIET set' "$T/fresh/steps.txt" || { echo "FAIL: no dra-voip-remote: exit $rc, $(cat "$T/out")" >&2; fails=$((fails + 1)); }
# A SIGKILL leaves the mark, written before the first record, which
# blocks here on a FIFO in place of build.json.
rm -f "$T/state/builds/b1/needs-revert"
mkfifo "$T/state/builds/b1/build.json"
HOME=$H LAB_STATE=$T/state "$root/hack/lab/d11.sh" starting "$T/stage" "$T/killed" >"$T/out" 2>&1 </dev/null &
g=$!
for _ in $(seq 100); do
  [[ -e $T/state/builds/b1/needs-revert ]] && break
  sleep 0.1
done
kill -KILL "$g"
{ wait "$g"; } 2>/dev/null || true
# Unblock the reader the kill left behind.
# shellcheck disable=SC2016 # $1 is the inner shell's
timeout -k 5 5 sh -c 'echo "{}" >"$1"' sh "$T/state/builds/b1/build.json" || true
jq -e '.runID == "d11-starting"' "$T/state/builds/b1/needs-revert" >/dev/null ||
  { echo "FAIL: no needs-revert mark after a SIGKILL" >&2; fails=$((fails + 1)); }
# Runs past their first record, on fakes, read each state.db from
# worker-a: starting's before the reset, after it, relay-r's and C6's,
# and boot-quiet's while the block cools and in the new boot.
F=$T/fake
mkdir -p "$F" "$T/s2/builds/b1" "$T/s2/bin/current" "$T/h2" "$T/stage2/bin"
echo b1 >"$T/s2/current"
echo '{"commit": "c"}' >"$T/s2/builds/b1/build.json"
echo '{"images": []}' >"$T/s2/builds/b1/images.json"
cp "$T/state/bin/current/labctl" "$T/s2/bin/current/"
printf 'NODE=n\nNODE_FAULTS=f\nCONTROLLER=c\nRELAY=r\nEXECUTOR=e\nPOSTGRES=p\n' >"$T/stage2/images.env"
echo c >"$T/stage2/commit"
for f in scp sudo lsmod tc "$T/stage2/bin/manifests" "$T/stage2/bin/nftrules" "$T/stage2/bin/path"; do printf '#!/bin/sh\n' >"$F/${f##*/}"; done
mv "$F/manifests" "$F/nftrules" "$F/path" "$T/stage2/bin/"
printf '#!/bin/sh\necho "manifests $*" >>"%s"\n' "$T/calls" >"$T/stage2/bin/manifests"
printf '#!/bin/sh\necho "$*" >>"%s"\n' "$T/helm.args" >"$F/helm"
# shellcheck source=hack/lab/fakeprobes.sh
source "$root/hack/lab/fakeprobes.sh"
fake_probes "$F/sleep" "$T/stage2/bin/probe" "$T/probe.args"
# Each g0run logs its words. With $T/hold, call 2's runs past the reset
# until a second after the journal is read, or until the run says that
# there is no reset, and logs a stop under QUIET. call2.over marks its end.
cat >"$T/stage2/bin/g0run" <<SH
#!/bin/bash
echo "g0run \$*" >>"$T/calls"
[[ \$* == *call-2* ]] || exit 0
echo \$\$ >"$T/g0run.pid"
trap '[[ ! -e $T/h2/dra-voip-remote/QUIET ]] || echo "g0run stopped under QUIET" >>"$T/calls"; exit 143' TERM
: >"$T/call2"
[[ -e $T/hold ]] || { : >"$T/call2.over"; exit 0; }
while [[ -e $T/hold ]]; do
  ! grep -q -s "Z no reset: " "$T/\$(cat "$T/run")/steps.txt" || exit 0
  sleep 0.1
done
until [[ -e $T/journal ]]; do sleep 0.1; done
sleep 1
: >"$T/call2.over"
SH
printf '#!/bin/sh\necho []\n' >"$F/ip"
# virsh version is read for the lab's state; any other call is the reset.
cat >"$F/virsh" <<SH
#!/bin/sh
case \$* in
"-c qemu:///system version") printf 'Using library: libvirt 11.3.0\\nRunning hypervisor: QEMU 10.0.2\\n' ;;
*) echo virsh >>"$T/calls"; touch "$T/reset"; rm -f "$T/hold" ;;
esac
SH
# With $T/copies, worker-a is gone from the fourth copy of state.db after
# the reset on: capture's second.
cat >"$F/ssh" <<SH
#!/bin/bash
echo "ssh \$*" >>"$T/calls"
if [[ -e $T/copies && -e $T/reset ]]; then
  [[ \$* != *state.db ]] || echo >>"$T/copies"
  ((\$(wc -l <"$T/copies") < 4)) || exit 255
fi
case \$* in
*dravoip@10.78.0.10*"images import"*) echo "c sha256:c0c0" ;;
*"images import"*) printf '%s sha256:0123\\n' c one:1 two:2 ;;
*boot_id) if [[ -e $T/reset ]]; then echo b2; else echo b1; fi ;;
*state.db) echo db ;;
*"stat -f"*) echo tmpfs ;;
*journalctl*) touch "$T/journal" ;;
*"crictl inspecti"* | *"crictl pods"* | *"nft list counter"*) PATH=$T/vm:\$PATH bash -c "\${@: -1}" || exit ;;
esac
cat >/dev/null
SH
# worker-a's relay-1 has a container of the boot before and one of this,
# and one more once kubelet has tried its Pod again.
mkdir "$T/vm"
printf '#!/bin/sh\nexec "$@"\n' >"$T/vm/sudo"
b=$(awk '/^btime /{print $2}' /proc/stat)
cat >"$T/vm/crictl" <<SH
#!/bin/bash
case \$* in
inspecti*) [[ ! -e $T/noinspect || \$* != *one:1 ]] || exit 4; echo "\$*" ;;
pods*) echo p1 ;;
*-q) printf 'c1\\nc2\\n' ;;
*) printf '{\\n  "containers": [\\n'
  printf '    {\\n      "id": "%s",\\n      "createdAt": "%s000000000"\\n    },\\n' c1 $((b - 60)) c2 $((b + 60))
  [[ ! -e $T/tried ]] || printf '    {\\n      "id": "c3",\\n      "createdAt": "%s000000000"\\n    },\\n' $((b + 120))
  printf '  ]\\n}\\n' ;;
esac
SH
# With $T/nonft it fails once call 2 has started.
cat >"$T/vm/nft" <<SH
#!/bin/bash
[[ ! -e $T/nonft || ! -e $T/call2 ]] || exit 1
if [[ ! -e $T/frozen ]]; then
  echo >>"$T/packets"
elif [[ -e $T/call2 ]]; then
  # Call 2's media reaches the counter from the second read since it
  # started, in as many reads as $T/media says if it is there.
  echo >>"$T/call2"
  n=\$(wc -l <"$T/call2")
  ((n < 2 || n > 1 + \$(cat "$T/media" 2>/dev/null || echo 99))) || echo >>"$T/packets"
  ((n != 2)) || echo media >>"$T/calls"
fi
printf 'table inet dravoip {\n\tcounter media-x {\n\t\tpackets %s bytes 0\n\t}\n}\n' "\$(wc -l <"$T/packets")"
SH
chmod +x "$T/vm/sudo" "$T/vm/crictl" "$T/vm/nft"
# After the reset relay-1's Pod cannot be read. Pod P's claim is claim-P,
# with the device claim-P-b0 before the reset and claim-P-b1 after it.
# With $T/dies, the API server is gone from the first call after the reset
# that has its words: that call prints a part and fails, and so do the
# others without a part, but kubectl logs prints an error and exits 0.
# With $T/c6, relay-new's claim cannot be patched and is then in the list.
cat >"$F/kubectl" <<SH
#!/bin/bash
if [[ -e $T/dead ]]; then
  [[ \$* != *" logs "* ]] || { echo lost; exit 0; }
  exit 1
elif [[ -e $T/reset && -s $T/dies && \$* == *"\$(cat "$T/dies")"* ]]; then
  touch "$T/dead"
  echo part
  exit 1
fi
case \$* in
*"patch -n voip-ns1 resourceclaim"*) [[ ! -e $T/c6 ]] || { echo relay-new >"$T/c6"; exit 1; } ;;
*"get resourceclaims -A -o json") echo "{\$(cat "$T/c6" 2>/dev/null)}" ;;
*"get pod -n voip-ns1 relay-1 -o json")
  [[ ! -e $T/reset ]] && echo '{"apiVersion": "v1", "kind": "Pod", "metadata": {"namespace": "voip-ns1", "name": "relay-1"}, "spec": {"nodeName": "worker-a"}}' ;;
*"cat /cfg/g2.cfg") echo "record/g2, call 2 \$([[ -e $T/\$(cat "$T/run")/call-2.exit ]] && echo ended || echo running)" >>"$T/calls" ;;
*"resourceclaim -n voip-ns1 claim-"*" -o json") echo '{"metadata": {"uid": "uid"}}' ;;
*"resourceclaim -o json claim-"*) [[ -e $T/reset ]] && b=1 || b=0
  echo '{"metadata": {"name": "'\${*: -1}'", "uid": "uid"}, "status": {"allocation": {"devices": {"results": [{"device": "'\${*: -1}-b\$b'"}]}}}}' ;;
*"create -f -")
  grep -q relay-r || exit 0
  echo "create relay-r" >>"$T/calls"
  [[ ! -e $T/norelayr ]] ;;
*"jsonpath={.status.addresses"*) echo 10.78.0.11 ;;
*"controlterm kamailio-0 -o json") echo '{"spec": {"term": 1}, "status": {"fenceAck": {"term": 1}, "admission": "Open"}}' ;;
*"get setauthorities -o json") echo '{"items": [{"spec": {"claimUID": "uid", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}]}' ;;
*" logs "*)
  echo 'dravoip-event {"bootID":"b1","kind":"block-state","data":{"block":"allocated","from":"Cleaning","to":"Cooling"}}'
  echo 'dravoip-event {"bootID":"b1","kind":"unprepare-result","data":{"claim":"uid"}}'
  [[ ! -e $T/reset ]] || printf '%s\n' 'dravoip-event {"bootID":"b2","kind":"register"}' \
    'dravoip-event {"bootID":"b2","kind":"prepare-result","data":{"claim":"uid"}}'
  [[ ! -e $T/reset || -e $T/stuck ]] ||
    echo 'dravoip-event {"bootID":"b2","kind":"block-state","data":{"block":"allocated","from":"Cooling","to":"Available"}}'
  if [[ " \$* " == *" -f "* && ! -e $T/unfollowed ]]; then
    echo \$\$ >"$T/follow.pid"
    exec tail -f /dev/null
  fi ;;
# kubelet tries relay-1 again after call 2 is over, and the Pod fails.
*status.phase*)
  if [[ -e $T/tried ]]; then echo Failed; else echo Running; fi
  [[ ! -e $T/call2.over ]] || : >"$T/tried" ;;
*"get pods -n kamailio"*) echo '{"items": [{"metadata": {"uid": "u1"}, "status": {"containerStatuses": [{"name": "kamailio", "restartCount": 0, "containerID": "c1"}]}}]}' ;;
*"get pods -A -o json") echo "{\"items\": [], \"reset\": \"\$([[ ! -e $T/reset ]] || echo done)\"}" ;;
*"-o name") echo pod/node ;;
*resourceClaimStatuses*) [[ \$* =~ relay-[a-z0-9]+ ]] && echo "claim-\${BASH_REMATCH[0]}" ;;
*allocation*) echo allocated ;;
*metadata.uid*) echo uid ;;
*Ready*) echo True ;;
*resourceslices*) echo '{"items": [{"spec": {"nodeName": "worker-a", "devices": [{}, {}]}}, {"spec": {"nodeName": "worker-b", "devices": [{}, {}]}}]}' ;;
*kube-apiserver*) echo '{"items": [{"spec": {"containers": [{"command": ["kube-apiserver"]}]}}]}' ;;
*"get nodes -o jsonpath"*) echo worker-a 10.78.0.11 ;;
*"get node worker-a -o json") echo '{"metadata": {"labels": {}}, "status": {}}' ;;
*) echo '{}' ;;
esac
SH
chmod +x "$F"/* "$T/stage2/bin"/*
for v in starting boot-quiet register-early; do
  rm -f "$T/reset"
  rc=0
  HOME=$T/h2 LAB_STATE=$T/s2 PATH=$F:$PATH "$root/hack/lab/d11.sh" "$v" "$T/stage2" "$T/$v" >"$T/out" 2>&1 </dev/null || rc=$?
  ((rc == 0)) || { echo "FAIL: $v: exit $rc, $(tail -3 "$T/out")" >&2; fails=$((fails + 1)); }
done
# A build without a commit stops the run before dra-voip is installed.
echo '{}' >"$T/s2/builds/b1/build.json"
rm -f "$T/reset"
rc=0
HOME=$T/h2 LAB_STATE=$T/s2 PATH=$F:$PATH "$root/hack/lab/d11.sh" starting "$T/stage2" "$T/nocommit" >"$T/out" 2>&1 </dev/null || rc=$?
if ((rc == 0)) || [[ -e $T/nocommit/images.env ]]; then
  echo "FAIL: a build without a commit: exit $rc, $(tail -3 "$T/out")" >&2
  fails=$((fails + 1))
fi
echo '{"commit": "c"}' >"$T/s2/builds/b1/build.json"
for f in starting/before/state starting/after/state-relay-r starting/after/state starting/after/state-c6 \
  boot-quiet/cooling/state boot-quiet/after/state-boot; do
  [[ $(cat "$T/$f.db" 2>/dev/null) == db ]] || { echo "FAIL: no $f.db" >&2; fails=$((fails + 1)); }
done
# register-early renames faults.json into place.
grep -q -F 'sudo tee /var/lib/dra-voip/faults.json.tmp && sudo mv /var/lib/dra-voip/faults.json.tmp /var/lib/dra-voip/faults.json &&' "$T/calls" ||
  { echo "FAIL: register-early: faults.json not renamed into place" >&2; fails=$((fails + 1)); }
# Each install runs voip-controller on cp, from the image cp imported.
want='--set images.controller=c@sha256:c0c0 --set-json controller.nodeSelector={"node-role.kubernetes.io/control-plane": ""}'
want+=' --set-json controller.tolerations=[{"key": "node-role.kubernetes.io/control-plane", "operator": "Exists", "effect": "NoSchedule"}]'
if [[ $(grep -c -F -- "$want" "$T/helm.args") != 3 ]]; then
  echo "FAIL: voip-controller not on cp: $(cat "$T/helm.args")" >&2
  fails=$((fails + 1))
fi
# inspected checks that run $1 inspected each image of worker-a.
inspected() {
  [[ $(cat "$T/$1/images-worker-a.json" 2>/dev/null) == "$(printf 'inspecti -o json %s\n' c one:1 two:2)" ]] ||
    { echo "FAIL: $1: not each image of worker-a inspected" >&2; fails=$((fails + 1)); }
}
inspected starting
# C6's Pod and its claim's allocation are relay-1's from before the reset.
got=$(jq -c '[.kind, .metadata.name, .spec]' "$T/starting/relay-new.json"; jq -c '.status | [.allocation.devices.results[0].device, .reservedFor[0].uid]' "$T/starting/relay-new-patch.json")
[[ $got == $'["Pod","relay-new",{"nodeName":"worker-a"}]\n["claim-relay-1-b0","uid"]' ]] ||
  { echo "FAIL: starting: C6's Pod and patch are $got" >&2; fails=$((fails + 1)); }
if grep 'state.db' "$T/calls" | grep -v -q 'dravoip@10.78.0.11 '; then
  echo "FAIL: a state.db read not on worker-a: $(grep 'state.db' "$T/calls" | grep -v 'dravoip@10.78.0.11 ')" >&2
  fails=$((fails + 1))
fi
# followed checks that run $1 has the log followed up to the reset in
# file $2 and not in $3, and that nothing follows it any more.
followed() {
  if ! grep -q '"bootID":"b1"' "$T/$1/before/$2" || [[ -e $T/$1/before/$3 ]] || kill -0 "$(cat "$T/follow.pid")" 2>/dev/null; then
    echo "FAIL: $1: the node log followed: $(ls "$T/$1/before")" >&2
    fails=$((fails + 1))
  fi
}
for v in starting boot-quiet register-early; do followed "$v" dra-voip-node-followed.log dra-voip-node-followed.log.ended; done
rm -f "$T/reset"
touch "$T/unfollowed"
rc=0
HOME=$T/h2 LAB_STATE=$T/s2 PATH=$F:$PATH "$root/hack/lab/d11.sh" starting "$T/stage2" "$T/ended" >"$T/out" 2>&1 </dev/null || rc=$?
rm "$T/unfollowed"
((rc == 0)) || { echo "FAIL: ended: exit $rc, $(tail -3 "$T/out")" >&2; fails=$((fails + 1)); }
followed ended dra-voip-node-followed.log.ended dra-voip-node-followed.log
# A run that stops in the new boot, here at its first scp, collects its
# records, keeps the exit status and says where it stopped.
rm -f "$T/reset"
printf '#!/bin/sh\n[ ! -e "%s" ] || exit 7\n' "$T/reset" >"$F/scp"
rc=0
HOME=$T/h2 LAB_STATE=$T/s2 PATH=$F:$PATH "$root/hack/lab/d11.sh" starting "$T/stage2" "$T/stopped" >"$T/out" 2>&1 </dev/null || rc=$?
printf '#!/bin/sh\n' >"$F/scp"
if ((rc != 7)) || [[ $(tail -1 "$T/stopped/steps.txt") != *"Z stopped, exit 7, after: relay-r's Prepare again" ]] ||
  [[ $(cat "$T/stopped/before/cdi-fs.txt") != tmpfs || ! -s $T/stopped/after/dra-voip-node.log || ! -s $T/stopped/after/claims.json || ! -e $T/stopped/after/observer.txt || ! -e $T/stopped/after/journal.txt ]]; then
  echo "FAIL: a run stopped in the new boot: exit $rc, $(tail -2 "$T/stopped/steps.txt"), $(ls "$T/stopped/after")" >&2
  fails=$((fails + 1))
fi
# When the API server goes away in the new boot, at capture's snapshot, at
# worker-b's log or at the events, what was read before is kept, and so is
# the part that the failed read gave.
n=0
while IFS=: read -r dies kept; do
  n=$((n + 1))
  rm -f "$T/reset" "$T/dead"
  echo "$dies" >"$T/dies"
  rc=0
  HOME=$T/h2 LAB_STATE=$T/s2 PATH=$F:$PATH "$root/hack/lab/d11.sh" starting "$T/stage2" "$T/gone$n" >"$T/out" 2>&1 </dev/null || rc=$?
  ((rc == 1)) || { echo "FAIL: the API gone at $dies: exit $rc, $(tail -2 "$T/out")" >&2; fails=$((fails + 1)); }
  for f in $kept; do
    [[ -s $T/gone$n/after/$f && $(cat "$T/gone$n/after/$f") != lost ]] || { echo "FAIL: the API gone at $dies: $f is lost" >&2; fails=$((fails + 1)); }
  done
done <<'EOF'
blockquarantines:claims.json node-boot-id.txt snapshot.json
spec.nodeName=worker-b:claims.json snapshot.json dra-voip-node.log dra-voip-node-previous.log
get events:claims.json snapshot.json dra-voip-node.log dra-voip-node-previous.log dra-voip-node-worker-b.log events.json
EOF
rm -f "$T/dies" "$T/dead"
# When worker-a goes away between capture's two copies of state.db, the
# first is kept, and what was read before it.
rm -f "$T/reset"
: >"$T/copies"
rc=0
HOME=$T/h2 LAB_STATE=$T/s2 PATH=$F:$PATH "$root/hack/lab/d11.sh" starting "$T/stage2" "$T/nossh" >"$T/out" 2>&1 </dev/null || rc=$?
rm "$T/copies"
if ((rc != 255)) || [[ ! -s $T/nossh/after/state.db || ! -s $T/nossh/after/boot-id.txt || ! -s $T/nossh/after/claims.json ]]; then
  echo "FAIL: worker-a gone at the second copy of state.db: exit $rc, $(cd "$T/nossh/after" && wc -c state.db boot-id.txt claims.json)" >&2
  fails=$((fails + 1))
fi
# A run that stops after capture does not read the claims again, which
# would then have relay-new's.
rm -f "$T/reset"
touch "$T/c6"
rc=0
HOME=$T/h2 LAB_STATE=$T/s2 PATH=$F:$PATH "$root/hack/lab/d11.sh" starting "$T/stage2" "$T/c6stopped" >"$T/out" 2>&1 </dev/null || rc=$?
if ((rc == 0)) || [[ ! -s $T/c6stopped/after/claims.json || ! -s $T/c6stopped/after/dra-voip-node.log ]] || grep -q relay-new "$T/c6stopped/after/claims.json"; then
  echo "FAIL: a run stopped at C6: exit $rc, claims.json $(cat "$T/c6stopped/after/claims.json")" >&2
  fails=$((fails + 1))
fi
rm "$T/c6"
# An image that cannot be inspected, not the last one, stops the run.
rm -f "$T/reset"
touch "$T/noinspect"
rc=0
HOME=$T/h2 LAB_STATE=$T/s2 PATH=$F:$PATH "$root/hack/lab/d11.sh" starting "$T/stage2" "$T/uninspected" >"$T/out" 2>&1 </dev/null || rc=$?
rm "$T/noinspect"
if ((rc != 4)) || [[ -e $T/uninspected/helm.txt ]]; then
  echo "FAIL: an image not inspected: exit $rc, $(tail -2 "$T/uninspected/steps.txt")" >&2
  fails=$((fails + 1))
fi
# boot-quiet with a block that stays in Cooling goes on to its end. Each
# wait takes 1 s at most here.
mkdir "$T/quick"
cp "$root/hack/lab/d11.sh" "$root/hack/lab/relayident.sh" "$T/quick/"
# shellcheck disable=SC2016 # sed reads it
sed 's/SECONDS + \$1/SECONDS + 1/' "$root/hack/lab/lib.sh" >"$T/quick/lib.sh"
rm -f "$T/reset"
touch "$T/stuck"
rc=0
HOME=$T/h2 LAB_STATE=$T/s2 PATH=$F:$PATH "$T/quick/d11.sh" boot-quiet "$T/stage2" "$T/cooling" >"$T/out" 2>&1 </dev/null || rc=$?
rm "$T/stuck"
if ((rc != 0)) || [[ ! -s $T/cooling/after/quarantines.json || ! -s $T/cooling/after/dra-voip-node.log ]] ||
  ! grep -q 'Z allocated is still in Cooling$' "$T/cooling/steps.txt"; then
  echo "FAIL: a block that stays in Cooling: exit $rc, $(tail -2 "$T/cooling/steps.txt")" >&2
  fails=$((fails + 1))
fi
# A remote job of this home holds the run back, and QUIET removed
# meanwhile comes back, twice; once the job ends, the run goes on.
mkdir -p "$T/h2/dra-voip-remote/jobs/j"
(cd "$T/h2/dra-voip-remote/jobs/j" && exec timeout -k 5 120 tail -f /dev/null) &
job=$!
rm -f "$T/reset"
HOME=$T/h2 LAB_STATE=$T/s2 PATH=$F:$PATH timeout -k 5 180 "$root/hack/lab/d11.sh" starting "$T/stage2" "$T/held" >"$T/out" 2>&1 </dev/null &
held=$!
for _ in $(seq 100); do
  grep -qs 'QUIET set' "$T/held/steps.txt" && break
  sleep 0.1
done
for i in 1 2; do
  rm -f "$T/h2/dra-voip-remote/QUIET"
  for _ in $(seq 300); do
    [[ ! -e $T/h2/dra-voip-remote/QUIET ]] || break
    sleep 0.1
  done
  [[ -e $T/h2/dra-voip-remote/QUIET ]] || { echo "FAIL: own job: QUIET not set again in 30 s, time $i" >&2; fails=$((fails + 1)); }
done
if grep -q 'remote jobs drained' "$T/held/steps.txt"; then
  echo "FAIL: own job: drained while it runs" >&2
  fails=$((fails + 1))
fi
kill "$job" || true
wait "$job" || true
job=
rc=0
wait "$held" || rc=$?
held=
if ((rc != 0)) || ! grep -q 'remote jobs drained' "$T/held/steps.txt"; then
  echo "FAIL: own job: exit $rc, $(grep -c 'remote jobs drained' "$T/held/steps.txt") drains logged, $(tail -3 "$T/out")" >&2
  fails=$((fails + 1))
fi

# serving: both calls have G0RUN_VARIANT's words; call 1 runs to its end, and
# call 2 is in progress at the reset, which comes after relay-r's steps; both
# hold the lab lock on fd 9. A run that stops stops call 2's g0run before
# it removes QUIET. Only call 2 moves the counter. $2 is the directory of
# d11.sh, hack/lab when unset.
serving() {
  rm -f "$T/reset" "$T/calls" "$T/g0run.pid" "$T/call2" "$T/call2.over" "$T/tried" "$T/journal"
  : >"$T/probe.args"
  echo "$1" >"$T/run"
  touch "$T/frozen"
  rc=0
  HOME=$T/h2 LAB_STATE=$T/s2 PATH=$F:$PATH DEMO_SEED=7 G0RUN_VARIANT='-case M01 -purpose formal -oracle /o.json' \
    timeout -k 5 120 "${2:-$root/hack/lab}/d11.sh" serving "$T/stage2" "$T/$1" >"$T/out" 2>&1 </dev/null || rc=$?
  rm "$T/frozen"
}
touch "$T/hold"
serving serving
((rc == 0)) || { echo "FAIL: serving: exit $rc, $(tail -3 "$T/out")" >&2; fails=$((fails + 1)); }
inspected serving
grep -q '^manifests -seed 7 ' "$T/calls" || { echo "FAIL: serving: no manifests -seed 7" >&2; fails=$((fails + 1)); }
w="-state $T/s2 -out $T/serving/call-%s -lock-fd 9 -g2 $T/serving -g2-mark d11-serving -duration %s"
# shellcheck disable=SC2059 # w is the format
for c in "$(printf -- "$w" 1 20s)" "$(printf -- "$w" 2 3m)"; do
  c="variant -case M01 -purpose formal -oracle /o.json -seed 7 $c"
  grep -q -x -F "g0run lab $c" "$T/calls" || { echo "FAIL: serving: no g0run lab $c: exit $rc, $(tail -3 "$T/out")" >&2; fails=$((fails + 1)); }
done
order=$(grep -E -o '^(g0run lab variant|media|create relay-r|virsh|record/g2, call 2 ended)' "$T/calls" | tr '\n' '|')
[[ $order == "g0run lab variant|g0run lab variant|media|create relay-r|virsh|record/g2, call 2 ended|" ]] || { echo "FAIL: serving: steps $order" >&2; fails=$((fails + 1)); }
[[ $(cat "$T/serving/before/call-2.txt" 2>/dev/null) == running ]] || { echo "FAIL: serving: call 2 not in progress at the reset" >&2; fails=$((fails + 1)); }
cmp -s "$T/s2/builds/b1/images.json" "$T/serving/lab-images.json" || { echo "FAIL: serving: no lab-images.json" >&2; fails=$((fails + 1)); }
[[ $(jq -r .reset "$T/serving/record/pods.json") == "done" ]] || { echo "FAIL: serving: no Pods from after the reset" >&2; fails=$((fails + 1)); }
[[ -e $T/serving/record/g2/kamailio/g2.cfg ]] || { echo "FAIL: serving: no record/g2" >&2; fails=$((fails + 1)); }
# Kamailio's g2.cfg and Pod as installed, which NoteG2 needs.
got=$(cat "$T/serving/record/g2-start/logs/kamailio-restarts.txt" 2>/dev/null || true)
[[ $got == "u1 0 c1 -" && -e $T/serving/record/g2-start/kamailio/g2.cfg ]] ||
  { echo "FAIL: serving: no g2.cfg in record/g2-start, or its Pod is ${got@Q}" >&2; fails=$((fails + 1)); }
# record/g2's clock probes to each VM, then their sleep 10.
want="10.78.0.11 9500 2000 $T/serving/record/g2/clock/probe-cp.txt
10.78.0.11 9500 2000 $T/serving/record/g2/clock/probe-worker-a.txt
10.78.0.11 9500 2000 $T/serving/record/g2/clock/probe-worker-b.txt
10.78.0.21 9500 2000 $T/serving/record/g2/clock/probe-ua-1.txt
10.78.0.22 9500 2000 $T/serving/record/g2/clock/probe-ua-2.txt
10"
[[ $(head -5 "$T/probe.args" | sort; tail -n +6 "$T/probe.args") == "$want" ]] ||
  { echo "FAIL: serving: clock probes $(cat "$T/probe.args")" >&2; fails=$((fails + 1)); }
n=$(cat "$T/serving/after/relay-1-containers.txt" 2>/dev/null)
[[ $n == 1 ]] || { echo "FAIL: serving: relay-1's containers of this boot: got '$n', want 1" >&2; fails=$((fails + 1)); }
n=$(cat "$T/serving/record/relay-1-containers.txt" 2>/dev/null || true)
[[ $n == 2 ]] || { echo "FAIL: serving: relay-1's containers after its Pod failed: got '$n', want 2" >&2; fails=$((fails + 1)); }
n=$(cat "$T/serving/before/packets-first.txt" "$T/serving/before/packets.txt" 2>/dev/null | tr '\n' ' ' || true)
if ! [[ $n =~ ^([0-9]+)\ [0-9]+\ ([0-9]+)\ [0-9]+\ $ ]] || ((BASH_REMATCH[2] <= BASH_REMATCH[1])); then
  echo "FAIL: serving: relay-1's packets before the reset: got '$n', want a count and a time twice, the count growing" >&2
  fails=$((fails + 1))
fi
v=$(cat "$T/serving/lab/before/libvirt-version.txt" "$T/serving/lab/before/qemu-version.txt" 2>/dev/null | tr '\n' ' ' || true)
[[ $v == "11.3.0 10.0.2 " ]] || { echo "FAIL: serving: libvirt and QEMU: got '$v', want 11.3.0 10.0.2" >&2; fails=$((fails + 1)); }
n=$(wc -l 2>/dev/null <"$T/serving/lab/before/cpu-model.txt" || true)
[[ $n == 1 ]] || { echo "FAIL: serving: cpu-model.txt has '$n' lines, want 1" >&2; fails=$((fails + 1)); }
# noreset checks that run $1 stopped without the reset, with the G2 record
# that call 1 is judged with, taken after call 2 ended.
noreset() {
  if ((rc != 1)) || grep -q '^virsh' "$T/calls" || ! grep -q 'Z no reset: call 2 ' "$T/$1/steps.txt" ||
    ! grep -qx 'record/g2, call 2 ended' "$T/calls" ||
    [[ ! -s $T/$1/record/pods.json || ! -e $T/$1/record/g2/kamailio/g2.cfg ]]; then
    echo "FAIL: serving $1: exit $rc, $(grep -c '^virsh' "$T/calls") resets, record $(ls "$T/$1/record"), $(grep '^record/g2' "$T/calls"), $(tail -3 "$T/out")" >&2
    fails=$((fails + 1))
  fi
}
# A call 2 that ended before the reset is recorded so and stops the run,
# and a counter that is not read leaves its file empty.
touch "$T/nonft"
serving ended
rm "$T/nonft"
noreset ended
[[ $(cat "$T/ended/before/call-2.txt" 2>/dev/null) == ended ]] || { echo "FAIL: serving: call 2 ended, not recorded so" >&2; fails=$((fails + 1)); }
for f in packets-first packets; do
  [[ -e $T/ended/before/$f.txt && ! -s $T/ended/before/$f.txt ]] ||
    { echo "FAIL: serving: the counter was not read, $f.txt is '$(cat "$T/ended/before/$f.txt")'" >&2; fails=$((fails + 1)); }
done
# It stops the run also when the block still counts packets.
serving over
noreset over
# A call 2 whose media ended before the reset stops the run too.
echo 1 >"$T/media"
touch "$T/hold"
serving silent
noreset silent
# So does one whose media never comes, after a wait longer than g0run's
# 15 min for the clocks. Each wait takes 1 s at most here.
echo 0 >"$T/media"
touch "$T/hold"
serving never "$T/quick"
rm "$T/media"
noreset never
n=$(sed -n 's/.*Z not within \([0-9]*\) s: .*call-2.exit.*/\1/p' "$T/never/steps.txt")
((${n:-0} > 900)) || { echo "FAIL: serving never: waited '$n' s for call 2's media, want over 900" >&2; fails=$((fails + 1)); }
touch "$T/norelayr" "$T/hold"
serving stopped
p=$(cat "$T/g0run.pid" 2>/dev/null) || true
if ((rc != 1)) || [[ -z $p ]] || kill -0 "$p" 2>/dev/null || ! grep -q 'g0run stopped under QUIET' "$T/calls"; then
  echo "FAIL: serving stopped at relay-r: exit $rc, call 2's g0run ${p:-not started}, $(grep -c 'stopped under QUIET' "$T/calls") stops under QUIET, $(tail -3 "$T/out")" >&2
  fails=$((fails + 1))
fi
rm -f "$T/norelayr" "$T/hold"

((fails == 0)) && echo "d11_test.sh: ok"
