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
# shellcheck source=hack/lib/selftest.sh
source "$dir/../lib/selftest.sh"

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

# push: a fake make in a SHA-256 repository of its own, a fake scp that
# copies into the remote directory and fails at SCP_FAIL.
repo=$tmp/repo
git init -q --object-format=sha256 "$repo"
cat >"$tmp/bin/fakemake" <<'FAKE'
#!/bin/sh
mkdir -p _output/lab/bin
for f in labctl g0run probe resp nftclock pidwatch ngquery injector resetprobe archive-suite.sh; do printf '%s\n' "$f $(date +%N)" >"_output/lab/bin/$f"; chmod +x "_output/lab/bin/$f"; done
FAKE
cat >"$tmp/bin/scp" <<'FAKE'
#!/bin/sh
for a; do src=$dst; dst=$a; done
case $src in *"${SCP_FAIL:-none}") exit 1 ;; esac
cp "$src" "$REMOTE/${dst#*:}"
FAKE
chmod +x "$tmp/bin/fakemake" "$tmp/bin/scp"
echo _output/ >"$repo/.gitignore"
git -C "$repo" add .gitignore
git -C "$repo" -c user.name=t -c user.email=t@example.org commit -q -m one
head=$(git -C "$repo" rev-parse HEAD)
export LAB_ROOT=$repo MAKE=fakemake
rc=0
"$dir/lab.sh" push 2>"$tmp/err" || rc=$?
clean=$(readlink "$REMOTE/dra-voip-lab/bin/current")
[[ $rc == 0 && $clean == "$head".* ]] || fail "push: exit $rc, current is $clean, $(<"$tmp/err")"
got=$(cd "$REMOTE/dra-voip-lab/bin/current" && ls)
[[ $got == $'archive-suite.sh\ng0run\ninjector\nlabctl\nnftclock\nngquery\npidwatch\nprobe\nresetprobe\nresp' ]] || fail "pushed $got"
cmp -s "$repo/_output/lab/bin/g0run" "$REMOTE/dra-voip-lab/bin/current/g0run" || fail "g0run differs"
# A second push of the same clean commit that fails leaves current's files.
cp -R "$repo/_output/lab/bin" "$tmp/clean"
rc=0
SCP_FAIL=probe "$dir/lab.sh" push 2>/dev/null || rc=$?
[[ $rc != 0 && $(readlink "$REMOTE/dra-voip-lab/bin/current") == "$clean" ]] || fail "a failed second clean push: exit $rc"
for f in labctl g0run probe resp; do
  cmp -s "$tmp/clean/$f" "$REMOTE/dra-voip-lab/bin/current/$f" || fail "a failed second clean push changed $f"
done
# When git status fails, whether the tree is dirty is unknown: push stops
# before the build, LAB_ALLOW_DIRTY=1 or not.
echo bad >"$tmp/index"
rm -rf "$repo/_output"
rc=0
LAB_ALLOW_DIRTY=1 GIT_INDEX_FILE=$tmp/index "$dir/lab.sh" push 2>"$tmp/err" || rc=$?
[[ $rc != 0 && ! -e $repo/_output && $(readlink "$REMOTE/dra-voip-lab/bin/current") == "$clean" ]] || fail "git status fails: exit $rc, $(<"$tmp/err")"
touch "$repo/new"
rc=0
"$dir/lab.sh" push 2>/dev/null || rc=$?
[[ $rc == 1 && $(readlink "$REMOTE/dra-voip-lab/bin/current") == "$clean" ]] || fail "a dirty tree: exit $rc"
rc=0
LAB_ALLOW_DIRTY=1 SCP_FAIL=probe "$dir/lab.sh" push 2>/dev/null || rc=$?
[[ $rc != 0 && $(readlink "$REMOTE/dra-voip-lab/bin/current") == "$clean" ]] || fail "a failed copy moved current: exit $rc"
LAB_ALLOW_DIRTY=1 "$dir/lab.sh" push 2>/dev/null || fail "LAB_ALLOW_DIRTY=1"
first=$(readlink "$REMOTE/dra-voip-lab/bin/current")
[[ $first == "$head"-dirty.* ]] || fail "dirty push is $first, not $head-dirty.*"
cp -R "$repo/_output/lab/bin" "$tmp/first"
# A second dirty push that fails leaves current's files as the first made them.
rc=0
LAB_ALLOW_DIRTY=1 SCP_FAIL=probe "$dir/lab.sh" push 2>/dev/null || rc=$?
[[ $rc != 0 && $(readlink "$REMOTE/dra-voip-lab/bin/current") == "$first" ]] || fail "a failed second dirty push: exit $rc"
for f in labctl g0run probe resp; do
  cmp -s "$tmp/first/$f" "$REMOTE/dra-voip-lab/bin/current/$f" || fail "a failed second dirty push changed $f"
done

# A lab host whose home has no dra-voip-lab yet gets it, private.
mkdir "$tmp/fresh"
rc=0
REMOTE=$tmp/fresh LAB_ALLOW_DIRTY=1 "$dir/lab.sh" push 2>"$tmp/err" || rc=$?
mode=$(stat -c %a "$tmp"/fresh/dra-voip-lab{,/bin,/images} 2>/dev/null | tr '\n' ' ' || true)
[[ $rc == 0 && $mode == "700 700 700 " && -e $tmp/fresh/dra-voip-lab/bin/current/labctl ]] ||
  fail "push to an empty home: exit $rc, modes $mode, $(<"$tmp/err")"

if ((fails)); then
  exit 1
fi
echo "lab_test: passed"
