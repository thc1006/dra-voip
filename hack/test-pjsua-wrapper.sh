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

# Usage: hack/test-pjsua-wrapper.sh
#
# Runs pjsua-wrapper in the pjsua image and checks that it copies pjsua's
# logs, recording and exit status and wavpoll's record out when pjsua quits
# on "q", is killed with SIGKILL, or the container is stopped, that a failed
# or stuck wavpoll loses none of pjsua's files, that it refuses a relative
# OUTDIR and one that holds an exit-status, and that a copy that fails part
# way leaves no exit-status in OUTDIR.
# CONTAINER_RUNTIME selects podman (default) or docker; CI runs only podman.
# PJSUA_IMAGE overrides the image.

set -o errexit -o nounset -o pipefail

runtime=${CONTAINER_RUNTIME:-podman}
image=${PJSUA_IMAGE:-localhost/dra-voip/pjsua:2.18-9-g1ddb4e0f}
work=$(mktemp -d)
ctr=
keep=

# rt_for SECONDS ARG... runs the container runtime with ARGs, stopped after
# SECONDS. --foreground keeps it in the test's process group, so Ctrl-C
# reaches it.
rt_for() {
  timeout --foreground -k 5 "$1" "$runtime" "${@:2}"
}

# rt ARG... is rt_for with 60 s, so no step can hang the test; stop -t 30
# fits.
rt() {
  rt_for 60 "$@"
}

cleanup() {
  local rc=0 err
  if [[ -n $ctr ]] && ! rt rm -f "$ctr" >/dev/null 2>&1; then
    err=$(rt inspect --type container "$ctr" 2>&1 >/dev/null) || rc=$?
    # Only "no such container" rules a leftover out: podman's exit status
    # 125 also covers other errors, and a timeout answers nothing.
    if ((rc == 0)) || [[ ${err,,} != *"no such container"* ]]; then
      echo "could not remove $ctr; remove it with: $runtime rm -f $ctr" >&2
    fi
  fi
  if [[ -n $keep ]]; then
    echo "output kept in $work" >&2
  else
    rm -rf "$work"
  fi
}
trap cleanup EXIT

fail() {
  echo "FAIL: $*" >&2
  if [[ -n $ctr ]]; then
    rt logs "$ctr" >&2 || true
  fi
  keep=1
  exit 1
}

# refuse_leftover NAME stops the run when a container of that name exists; one
# left by an earlier run is not this run's to remove.
refuse_leftover() {
  if rt inspect --type container "$1" >/dev/null 2>&1; then
    fail "$1 already exists; remove it with: $runtime rm -f $1"
  fi
}

# start CASE [RUN_ARG]... runs the wrapper detached, with its outdir at
# $work/CASE.
start() {
  local name=dravoip-test-pjsua-wrapper-$1 out=$work/$1 user=() state rc=0
  shift
  mkdir "$out"
  case $runtime in
    # Maps the host user to the image's UID so the wrapper can write $out.
    podman) user=("--userns=keep-id:uid=10001,gid=10001") ;;
    *) chmod 0777 "$out" ;;
  esac
  refuse_leftover "$name"
  rt run -d --name "$name" "${user[@]}" \
    --tmpfs /run/pjsua:rw,size=256m,mode=1777 \
    --memory=16g --memory-swap=16g --network none "$@" \
    -v "$out:/out" "$image" \
    pjsua-wrapper /out --null-audio --no-tcp --local-port=5070 \
    --rec-file=/run/pjsua/rec.wav \
    --log-level=5 --log-file=/run/pjsua/pjsua.log >/dev/null || rc=$?
  if ((rc == 124 || rc == 137)); then
    # The limit can stop run after the container started; cleanup removes
    # it.
    ctr=$name
    fail "$name: $runtime run did not finish in 60 s"
  fi
  if ((rc)); then
    # run can create the container and then fail to start it.
    state=$(rt inspect --type container --format '{{.State.Status}}' "$name" 2>/dev/null) || state=
    case $state in
      '') ;;
      created) rt rm "$name" >/dev/null || echo "remove it with: $runtime rm $name" >&2 ;;
      *) echo "$name is $state; remove it with: $runtime rm -f $name" >&2 ;;
    esac
    fail "$name: $runtime run failed"
  fi
  ctr=$name
}

# wait_ready waits up to 60 s for the menu prompt, which pjsua prints only
# after it initialized; each exec gets only the time left, plus 5 s for its
# KILL. It then requires pjsua to still be alive: pjsua returns 0 when its
# initialization fails, so a clean exit status alone proves nothing.
wait_ready() {
  local end=$((SECONDS + 60)) left
  while true; do
    left=$((end - SECONDS))
    ((left >= 1)) || fail "$ctr: no menu prompt in stdout.log"
    if rt_for "$left" exec "$ctr" grep -qF '>>> ' /run/pjsua/stdout.log 2>/dev/null; then
      break
    fi
    sleep 0.2
  done
  # shellcheck disable=SC2016 # expanded by the container's shell
  rt exec "$ctr" sh -c 'kill -0 "$(cat /run/pjsua/pjsua.pid)"' ||
    fail "$ctr: pjsua is not running"
}

# finish CASE WANT waits for the container and checks the copied output.
finish() {
  local out=$work/$1 want=$2 got
  got=$(rt wait "$ctr") || fail "$ctr: did not exit"
  [[ $got == "$want" ]] || fail "$ctr: wrapper exited $got, want $want"
  # pjsua writes its log through stdio without flushing, so a killed pjsua
  # can leave it empty; only the "q" case checks its content.
  [[ -f $out/pjsua.log ]] || fail "$ctr: no pjsua.log in outdir"
  [[ -f $out/stdout.log ]] || fail "$ctr: no stdout.log in outdir"
  [[ -f $out/stderr.log ]] || fail "$ctr: no stderr.log in outdir"
  [[ -f $out/exit-status ]] || fail "$ctr: no exit-status in outdir"
  got=$(<"$out/exit-status")
  [[ $got == "$want" ]] || fail "$ctr: exit-status $got, want $want"
  [[ -f $out/rec.wav ]] || fail "$ctr: no rec.wav in outdir"
}

# polled CASE MIN SIZE...: wavpoll.txt in the outdir has at least MIN lines,
# each START END SIZE with a SIZE listed, the first -1 and none smaller than
# the one before.
polled() {
  local f=$work/$1/wavpoll.txt min=$2 err
  shift 2
  [[ -f $f ]] || fail "$ctr: no wavpoll.txt in outdir"
  # $(...) drops a trailing newline, so a whole last line leaves nothing.
  [[ -z $(tail -c 1 "$f") ]] || fail "$ctr: wavpoll.txt ends in a partial line"
  err=$(awk -v min="$min" -v sizes=" $* " '
    !/^[0-9]+ [0-9]+ -?[0-9]+$/ { print "line " NR " is not START END SIZE"; exit }
    index(sizes, " " $3 " ") == 0 { print "line " NR " has size " $3; exit }
    NR == 1 && $3 != -1 { print "first size " $3 ", want -1"; exit }
    NR > 1 && $3 < last { print "line " NR " shrinks the size"; exit }
    { last = $3 }
    END { if (NR < min) print NR " lines, want at least " min }' "$f")
  [[ -z $err ]] || fail "$ctr: wavpoll.txt: $err"
}

done_case() {
  rt rm "$ctr" >/dev/null || fail "$ctr: could not remove"
  ctr=
  echo "PASS: $1"
}

# The wrapper changes directory before it copies, so a relative OUTDIR is a
# usage error.
name=dravoip-test-pjsua-wrapper-relative
refuse_leftover "$name"
# Removed by cleanup if the limit kills run before --rm does.
ctr=$name
got=0
rt run --rm --name "$name" --tmpfs /run/pjsua:rw,size=256m,mode=1777 \
  --memory=16g --memory-swap=16g --network none "$image" \
  pjsua-wrapper out --null-audio >/dev/null 2>"$work/relative.err" || got=$?
[[ $got == 2 ]] || fail "$name: wrapper exited $got, want 2"
grep -qF 'absolute' "$work/relative.err" || fail "$name: no usage error: $(<"$work/relative.err")"
ctr=
echo "PASS: relative"

# An exit-status already in OUTDIR would vouch for a failed copy, so it is a
# usage error too.
name=dravoip-test-pjsua-wrapper-stale
refuse_leftover "$name"
mkdir "$work/stale"
echo 0 >"$work/stale/exit-status"
ctr=$name
got=0
rt run --rm --name "$name" --tmpfs /run/pjsua:rw,size=256m,mode=1777 \
  --memory=16g --memory-swap=16g --network none -v "$work/stale:/out:ro" "$image" \
  pjsua-wrapper /out --null-audio >/dev/null 2>"$work/stale.err" || got=$?
[[ $got == 2 ]] || fail "$name: wrapper exited $got, want 2"
grep -qF 'already has an exit-status' "$work/stale.err" || fail "$name: no usage error: $(<"$work/stale.err")"
ctr=
echo "PASS: stale"

start quit
wait_ready
rt exec "$ctr" sh -c 'printf "q\n" > /run/pjsua/stdin' ||
  fail "$ctr: could not send q"
finish quit 0
grep -qF '>>> ' "$work/quit/stdout.log" || fail "$ctr: no menu prompt in copied stdout.log"
grep -qF 'PJSUA destroyed' "$work/quit/pjsua.log" || fail "$ctr: pjsua.log does not show a clean shutdown"
# No call: 0 until the close writes the header.
polled quit 100 -1 0 44
# wavpoll reads once more after SIGTERM, so the record ends at the closed
# header even when no tick came after the close.
got=$(tail -n 1 "$work/quit/wavpoll.txt" | cut -d ' ' -f 3)
[[ $got == 44 ]] || fail "$ctr: last wavpoll.txt size $got, want 44"
[[ ! -e $work/quit/wavpoll-status ]] || fail "$ctr: wavpoll-status $(<"$work/quit/wavpoll-status") after a clean stop"
done_case quit

start kill
wait_ready
# shellcheck disable=SC2016 # expanded by the container's shell
rt exec "$ctr" sh -c 'kill -9 "$(cat /run/pjsua/pjsua.pid)"' ||
  fail "$ctr: could not kill pjsua"
finish kill 137
# The killed pjsua never closes the recording, but wavpoll still ends its last line.
polled kill 1 -1 0
done_case kill

start stop
wait_ready
rt stop -t 30 "$ctr" >/dev/null || fail "$ctr: could not stop"
finish stop 143
polled stop 1 -1 0 44
done_case stop

# A log the wrapper cannot read makes the copy fail part way: the wrapper
# exits 1 and OUTDIR gets no exit-status, so the copy cannot pass as whole.
start partial
wait_ready
rt exec "$ctr" chmod 000 /run/pjsua/stderr.log ||
  fail "$ctr: could not make stderr.log unreadable"
rt exec "$ctr" sh -c 'printf "q\n" > /run/pjsua/stdin' ||
  fail "$ctr: could not send q"
got=$(rt wait "$ctr") || fail "$ctr: did not exit"
[[ $got == 1 ]] || fail "$ctr: wrapper exited $got, want 1"
[[ ! -e $work/partial/exit-status ]] || fail "$ctr: exit-status in outdir after a failed copy"
rt logs "$ctr" 2>&1 | grep -qF 'copying to /out failed' ||
  fail "$ctr: no copy failure in the wrapper's output"
done_case partial

# A wavpoll that cannot write its record loses nothing else, and the
# wrapper still exits with pjsua's status.
start wavpoll-fails -e WAVPOLL_OUT_DIR_RO=1
wait_ready
rt exec "$ctr" sh -c 'printf "q\n" > /run/pjsua/stdin' ||
  fail "$ctr: could not send q"
finish wavpoll-fails 0
[[ ! -e $work/wavpoll-fails/wavpoll.txt ]] || fail "$ctr: wavpoll.txt in outdir"
got=$(cat "$work/wavpoll-fails/wavpoll-status" 2>&1) || true
[[ $got == 1 ]] || fail "$ctr: wavpoll-status $got, want 1"
done_case wavpoll-fails

# A wavpoll that ignores SIGTERM is killed after 5 s instead of holding up
# the copy.
printf '#!/bin/sh\ntrap "" TERM\nexec sleep 1000\n' >"$work/stuck"
chmod 0755 "$work/stuck"
start wavpoll-stuck -v "$work/stuck:/usr/local/bin/wavpoll:ro"
wait_ready
rt exec "$ctr" sh -c 'printf "q\n" > /run/pjsua/stdin' ||
  fail "$ctr: could not send q"
finish wavpoll-stuck 0
got=$(cat "$work/wavpoll-stuck/wavpoll-status" 2>&1) || true
[[ $got == 137 ]] || fail "$ctr: wavpoll-status $got, want 137"
done_case wavpoll-stuck
