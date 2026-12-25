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

# Usage: hack/lab/previous-logs_test.sh
#
# Runs previous-logs.sh with a fake kubectl: one container that never
# restarted, one with a log before its restart, one whose log is gone, one
# that kubelet could not read, one that it read in part, one that is empty
# and one of kube-system.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
cat >"$T/kubectl" <<'SH'
#!/bin/bash
pod() { echo '{"metadata": {"namespace": "'"$1"'", "name": "'"$2"'"}, "status": {"containerStatuses": [{"name": "c", "restartCount": '"$3"'}]}}'; }
# No file has its name before it is whole.
[[ $1 != logs || ! -e $OUT/restarts.txt && ! -e $OUT/$3-$4-$6-1.log ]] || echo "$3-$4" >>"$OUT.early"
case "$*" in
"get pods -A -o json")
  [[ -z ${FAKE_DOWN:-} ]] || exit 1
  { pod voip-ns1 kept 0; pod dra-voip-system once 1; pod voip-ns1 gone 3; pod voip-ns1 unread 1; pod voip-ns1 part 1; pod voip-ns1 empty 1; pod kube-system etcd 2; } | jq -s '{items: .}' ;;
"logs -n dra-voip-system once -c c --previous") [[ -z ${FAKE_GONE:-} ]] || exit 1; echo "the log before" ;;
"logs -n voip-ns1 gone -c c --previous") echo "not found" >&2; exit 1 ;;
"logs -n voip-ns1 unread -c c --previous") printf "unable to retrieve container logs for containerd://1" ;;
"logs -n voip-ns1 part -c c --previous") [[ -n ${FAKE_GONE:-} ]] || echo "an earlier line"; printf 'a line\nfailed to open log file "0.log"' ;;
"logs -n voip-ns1 empty -c c --previous") ;;
*) echo "unexpected: $*" >&2; exit 1 ;;
esac
SH
chmod +x "$T/kubectl"
export OUT=$T/out

"$root/hack/lab/previous-logs.sh" "$T/out" "$T/kubectl"
# A second call does not read, or lose, a log that the first one saved, and
# keeps the longer part of one.
FAKE_GONE=1 "$root/hack/lab/previous-logs.sh" "$T/out" "$T/kubectl"
want='dra-voip-system/once c restarted 1 times: dra-voip-system-once-c-1.log
voip-ns1/gone c restarted 3 times: no log: not found
voip-ns1/unread c restarted 1 times: no log: unable to retrieve container logs for containerd://1
voip-ns1/part c restarted 1 times: no log: failed to open log file "0.log"; what came before is in voip-ns1-part-c-1.log.part
voip-ns1/empty c restarted 1 times: no log: it is empty'
[[ $(cat "$T/out/restarts.txt") == "$want" ]] || { echo "FAIL restarts.txt: $(cat "$T/out/restarts.txt")"; exit 1; }
files=("$T/out"/*)
[[ $(cat "$T/out/dra-voip-system-once-c-1.log") == "the log before" && ${#files[@]} == 3 &&
  $(head -n 1 "$T/out/voip-ns1-part-c-1.log.part") == "an earlier line" ]] || { echo "FAIL files: ${files[*]}"; exit 1; }
[[ ! -e $OUT.early ]] || { echo "FAIL a file had its name too early, at: $(tr "\n" " " <"$OUT.early")"; exit 1; }
if FAKE_DOWN=1 "$root/hack/lab/previous-logs.sh" "$T/down" "$T/kubectl" 2>/dev/null; then echo "FAIL no error when the Pods were not read"; exit 1; fi
echo "previous-logs_test: ok"
