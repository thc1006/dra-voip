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
trap 'rm -rf "$T"' EXIT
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
cp "$T/state/bin/current/labctl" "$T/s2/bin/current/"
printf 'NODE=n\nNODE_FAULTS=f\nCONTROLLER=c\nRELAY=r\n' >"$T/stage2/images.env"
for f in scp helm sudo lsmod tc "$T/stage2/bin/manifests" "$T/stage2/bin/nftrules"; do printf '#!/bin/sh\n' >"$F/${f##*/}"; done
mv "$F/manifests" "$F/nftrules" "$T/stage2/bin/"
printf '#!/bin/sh\necho []\n' >"$F/ip"
printf '#!/bin/sh\ntouch "%s"\n' "$T/reset" >"$F/virsh"
cat >"$F/ssh" <<SH
#!/bin/bash
echo "ssh \$*" >>"$T/calls"
case \$* in
*boot_id) if [[ -e $T/reset ]]; then echo b2; else echo b1; fi ;;
*state.db) echo db ;;
*"nft list counter"*) echo 1 ;;
esac
cat >/dev/null
SH
cat >"$F/kubectl" <<SH
#!/bin/bash
case \$* in
*"resourceclaim -n voip-ns1 claim -o json") echo '{"metadata": {"uid": "uid"}}' ;;
*"create -f -") cat >/dev/null ;;
*" logs "*)
  echo 'dravoip-event {"bootID":"b1","kind":"block-state","data":{"block":"allocated","from":"Cleaning","to":"Cooling"}}'
  echo 'dravoip-event {"bootID":"b1","kind":"unprepare-result","data":{"claim":"uid"}}'
  [[ ! -e $T/reset ]] || printf '%s\n' 'dravoip-event {"bootID":"b2","kind":"register"}' \
    'dravoip-event {"bootID":"b2","kind":"block-state","data":{"block":"allocated","from":"Cooling","to":"Available"}}' \
    'dravoip-event {"bootID":"b2","kind":"prepare-result","data":{"claim":"uid"}}' ;;
*"-o name") echo pod/node ;;
*resourceClaimStatuses*) echo claim ;;
*allocation*) echo allocated ;;
*metadata.uid*) echo uid ;;
*Ready*) echo True ;;
*resourceslices*) echo '{"items": [{"spec": {"nodeName": "worker-a", "devices": [{}, {}]}}]}' ;;
*kube-apiserver*) echo '{"items": [{"spec": {"containers": [{"command": ["kube-apiserver"]}]}}]}' ;;
*"get nodes -o jsonpath"*) echo worker-a 10.78.0.11 ;;
*"get node worker-a -o json") echo '{"metadata": {"labels": {}}, "status": {}}' ;;
*) echo '{}' ;;
esac
SH
chmod +x "$F"/* "$T/stage2/bin"/*
for v in starting boot-quiet; do
  rm -f "$T/reset"
  rc=0
  HOME=$T/h2 LAB_STATE=$T/s2 PATH=$F:$PATH "$root/hack/lab/d11.sh" "$v" "$T/stage2" "$T/$v" >"$T/out" 2>&1 </dev/null || rc=$?
  ((rc == 0)) || { echo "FAIL: $v: exit $rc, $(tail -3 "$T/out")" >&2; fails=$((fails + 1)); }
done
for f in starting/before/state starting/after/state-relay-r starting/after/state starting/after/state-c6 \
  boot-quiet/cooling/state boot-quiet/after/state-boot; do
  [[ $(cat "$T/$f.db" 2>/dev/null) == db ]] || { echo "FAIL: no $f.db" >&2; fails=$((fails + 1)); }
done
if grep 'state.db' "$T/calls" | grep -v -q 'dravoip@10.78.0.11 '; then
  echo "FAIL: a state.db read not on worker-a: $(grep 'state.db' "$T/calls" | grep -v 'dravoip@10.78.0.11 ')" >&2
  fails=$((fails + 1))
fi

((fails == 0)) && echo "d11_test.sh: ok"
