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


# lab.sh against a fake ssh that runs the remote command with the local
# sh in a directory standing for the lab host's home, where a fake labctl
# writes its arguments NUL-separated. Nothing leaves this machine.

set -o errexit -o nounset -o pipefail

dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0
fail() {
  echo "FAIL: $*" >&2
  fails=$((fails + 1))
}

export REC=$tmp/rec REMOTE=$tmp/remote
mkdir -p "$REC" "$REMOTE/dra-voip-lab/bin/c1" "$tmp/bin"
ln -s c1 "$REMOTE/dra-voip-lab/bin/current"
cat >"$REMOTE/dra-voip-lab/bin/c1/labctl" <<'FAKE'
#!/bin/sh
printf '%s\0' "$@" >"$REC/$2.argv"
case $2 in
start) echo "job 20261208T010203Z-ab12" ;;
wait) echo "out of the job"; exit "${WAIT_EXIT:-0}" ;;
status) echo running; exit 3 ;;
cancel) echo canceled ;;
esac
FAKE
cat >"$tmp/bin/ssh" <<'FAKE'
#!/bin/sh
: >"$REC/ssh.opts"
while [ "$1" != "--" ]; do printf '%s\n' "$1" >>"$REC/ssh.opts"; shift; done
shift
case $1 in *"'job' 'wait'"*) [ -z "${SSH_DROP:-}" ] || exit 255 ;; esac
cd "$REMOTE" && exec sh -c "$1"
FAKE
chmod +x "$REMOTE/dra-voip-lab/bin/c1/labctl" "$tmp/bin/ssh"
export PATH=$tmp/bin:$PATH LAB_HOST=labhost

# Each argument reaches labctl unchanged, as bytes.
args=(g0run lab m01 '' 'a b' "it's" $'a\tb' $'a\nb' '*' 'sip:10.77.0.10;lr')
rc=0
"$dir/lab.sh" run "${args[@]}" >"$tmp/out" 2>"$tmp/err" || rc=$?
printf '%s\0' job start -state dra-voip-lab -- "${args[@]}" >"$tmp/want"
cmp -s "$tmp/want" "$REC/start.argv" || fail "job start got $(tr '\0' '|' <"$REC/start.argv")"
printf '%s\0' job wait -state dra-voip-lab 20261208T010203Z-ab12 >"$tmp/want"
cmp -s "$tmp/want" "$REC/wait.argv" || fail "job wait got $(tr '\0' '|' <"$REC/wait.argv")"
[[ $rc == 0 && $(<"$tmp/out") == "out of the job" ]] || fail "run: exit $rc, $(<"$tmp/out")"
[[ $(<"$REC/ssh.opts") == labhost ]] || fail "ssh options $(<"$REC/ssh.opts")"

# The job's exit status is lab.sh's; a dropped ssh is 6, the job unknown.
rc=0
WAIT_EXIT=1 "$dir/lab.sh" run check >/dev/null 2>&1 || rc=$?
[[ $rc == 1 ]] || fail "a job that exits 1: lab.sh exit $rc"
rc=0
SSH_DROP=1 "$dir/lab.sh" run g0run lab m01 >/dev/null 2>"$tmp/err" || rc=$?
if [[ $rc != 6 ]] || ! grep -q 'lab.sh status 20261208T010203Z-ab12' "$tmp/err"; then
  fail "dropped ssh: exit $rc, $(<"$tmp/err")"
fi

# status and cancel; the ssh config; no LAB_HOST.
rc=0
LAB_SSH_CONFIG=$tmp/cfg "$dir/lab.sh" status J1 >"$tmp/out" || rc=$?
[[ $rc == 3 && $(<"$tmp/out") == running ]] || fail "status: exit $rc, $(<"$tmp/out")"
[[ $(tr '\n' ' ' <"$REC/ssh.opts") == "-F $tmp/cfg labhost " ]] || fail "ssh options with a config: $(<"$REC/ssh.opts")"
[[ $("$dir/lab.sh" cancel J1) == canceled ]] || fail "cancel"
rc=0
LAB_HOST='' "$dir/lab.sh" run check 2>/dev/null || rc=$?
[[ $rc == 2 ]] || fail "no LAB_HOST: exit $rc"

if ((fails)); then
  exit 1
fi
echo "lab_test: passed"
