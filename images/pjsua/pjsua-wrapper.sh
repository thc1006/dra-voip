#!/bin/bash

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

# Usage: pjsua-wrapper OUTDIR [PJSUA_ARG]...
#
# Runs pjsua in /run/pjsua, which must be a tmpfs, so that host disk stalls
# cannot stop the media clock. OUTDIR must be absolute and must not hold an
# exit-status. pjsua's stdin is the FIFO /run/pjsua/stdin (send "q" by
# writing to it), its pid is in /run/pjsua/pjsua.pid, and its stdout and
# stderr go to stdout.log and stderr.log there.
#
# Before pjsua starts, the wrapper starts wavpoll on $WAVPOLL_FILE, which
# records the recording's size in /run/pjsua/wavpoll.txt.
#
# When pjsua exits, however it exits, the wrapper stops wavpoll, copies
# /run/pjsua/*.wav, /run/pjsua/*.log, exit-status and, when they exist,
# wavpoll.txt and wavpoll-status to OUTDIR and exits with pjsua's status.
# exit-status is moved into OUTDIR last, so OUTDIR holds it only when every
# file was copied; a failed copy exits 1 and leaves its files in a .copy.*
# directory inside OUTDIR.
# SIGTERM is forwarded to pjsua. exit-status is pjsua's exit status, or 128
# plus the signal that killed it. pjsua also returns 0 when its
# initialization fails, so 0 means only that no signal killed it, not that
# it ran or quit on "q". wavpoll-status is wavpoll's exit status when it is
# not 0.
#
# Timing self-tests, in whole milliseconds after the call's connect:
# PJSUA_PAUSE_AT_MS with PJSUA_PAUSE_FOR_MS stops pjsua with SIGSTOP and
# continues it with SIGCONT that much later; PJSUA_KILL_AT_MS kills it with
# SIGKILL. Either needs PJSUA_CONNECT_FILE, a file the runner writes the
# connect's time to, as bash's EPOCHREALTIME prints it; nothing is sent
# before it holds one. /run/pjsua/wrapper.log then gets "BEFORE AFTER START
# PID", the times read right before and after pjsua was started, "CONNECT
# READ CONNECT PID", the connect's time and the time the wrapper read it,
# and for each signal "BEFORE AFTER SIGNAL PID", the times read right
# before and after the kill, all as bash's EPOCHREALTIME. The signals come
# from here, not through podman exec.
#
# Test switches: WAVPOLL_OUT_DIR_RO=1 points wavpoll's record at a read-only
# path, so that wavpoll fails. PJSUA_SEND_HOOK names a program that a
# schedule runs between its kill and the kill's line in wrapper.log, so a
# test can stop the schedule right there.

set -o errexit -o nounset -o pipefail

# Installed first: as a container's init the wrapper ignores a signal it has
# no handler for. A SIGTERM that arrives after this line but before pjsua
# starts is forwarded as soon as its pid is known.
pid=
term=0
trap 'if [[ -n $pid ]]; then kill -TERM "$pid" 2>/dev/null || true; else term=1; fi' TERM

# Relative to /run/pjsua, where the copy runs, OUTDIR would be lost.
if (($# < 1)) || [[ $1 != /* ]]; then
  echo "usage: pjsua-wrapper OUTDIR [PJSUA_ARG]..." >&2
  echo "OUTDIR must be an absolute path" >&2
  exit 2
fi
outdir=$1
shift
# An old exit-status would vouch for a copy of this run that failed.
if [[ -e $outdir/exit-status || -L $outdir/exit-status ]]; then
  echo "pjsua-wrapper: $outdir already has an exit-status" >&2
  exit 2
fi
run=/run/pjsua

if [[ $(stat -f -c %T "$run" 2>/dev/null) != tmpfs ]]; then
  echo "pjsua-wrapper: $run must be a tmpfs" >&2
  exit 2
fi
# Checked before anything starts.
for v in PJSUA_PAUSE_AT_MS PJSUA_PAUSE_FOR_MS PJSUA_KILL_AT_MS; do
  if [[ -n ${!v:-} && ! ${!v} =~ ^[0-9]+$ ]]; then
    echo "pjsua-wrapper: $v=${!v} is not a whole number of ms" >&2
    exit 2
  fi
done
if [[ -n ${PJSUA_PAUSE_AT_MS:-} && -z ${PJSUA_PAUSE_FOR_MS:-} ||
  -z ${PJSUA_PAUSE_AT_MS:-} && -n ${PJSUA_PAUSE_FOR_MS:-} ]]; then
  echo "pjsua-wrapper: PJSUA_PAUSE_AT_MS and PJSUA_PAUSE_FOR_MS go together" >&2
  exit 2
fi
if [[ -n ${PJSUA_PAUSE_AT_MS:-}${PJSUA_KILL_AT_MS:-} && -z ${PJSUA_CONNECT_FILE:-} ]]; then
  echo "pjsua-wrapper: a pause or a kill needs PJSUA_CONNECT_FILE" >&2
  exit 2
fi
cd "$run"
mkfifo stdin
# Held open read-write, so the FIFO always has a writer and pjsua never
# reads EOF, which it treats as "q".
exec 3<>stdin

# Started first, so the reads before pjsua creates the recording show -1.
poll_out=$run/wavpoll.txt
if [[ ${WAVPOLL_OUT_DIR_RO:-} == 1 ]]; then
  poll_out=/sys/wavpoll.txt
fi
wavpoll "$WAVPOLL_FILE" "$poll_out" 3<&- &
wpid=$!

launched=$EPOCHREALTIME
pjsua "$@" <&3 3<&- >stdout.log 2>stderr.log &
pid=$!
started=$EPOCHREALTIME
echo "$pid" >pjsua.pid
if ((term)); then
  kill -TERM "$pid" 2>/dev/null || true
fi

# A schedule runs in a subshell that SIGTERM only marks as stopped: it
# then ends at its next step, never between a kill and its log line.
# after MS sleeps until MS after the connect, the first time of the
# CONNECT line; ms MS sleeps MS.
after() {
  local line t
  until line=$(grep -m 1 ' CONNECT ' wrapper.log); do
    ms 10
  done
  read -r t _ <<<"$line"
  ms $(($1 - (${EPOCHREALTIME/./} - ${t/./}) / 1000))
}
ms() {
  local f
  ((!stop)) || exit 0
  if (($1 > 0)); then
    printf -v f '%03d' $(($1 % 1000))
    # In the background, so that SIGTERM ends the wait at once.
    sleep "$(($1 / 1000)).$f" &
    sleeping=$!
    ((!stop)) || { kill "$sleeping" 2>/dev/null || true; exit 0; }
    wait "$sleeping" || true
    kill "$sleeping" 2>/dev/null || true
    sleeping=
  fi
  ((!stop)) || exit 0
}
# stoppable starts a schedule: SIGTERM marks it stopped and ends its sleep.
# No command substitution in the trap: a second SIGTERM during one made
# bash fail to parse the trap and end the schedule.
stoppable() {
  stop=0 sleeping=
  trap 'stop=1; if [[ -n $sleeping ]]; then kill "$sleeping" 2>/dev/null || true; fi' TERM
}
# send SIGNAL sends it to pjsua and logs the times around the kill.
send() {
  ((!stop)) || exit 0
  local before=$EPOCHREALTIME
  kill "-$1" "$pid" 2>/dev/null || true
  if [[ -n ${PJSUA_SEND_HOOK:-} ]]; then
    "$PJSUA_SEND_HOOK" || true
  fi
  echo "$before $EPOCHREALTIME $1 $pid" >>wrapper.log
}
# The pause is measured from the STOP, so a late STOP does not shorten it.
scheds=()
if [[ -n ${PJSUA_PAUSE_AT_MS:-}${PJSUA_KILL_AT_MS:-} ]]; then
  echo "$launched $started START $pid" >>wrapper.log
  (
    stoppable
    until [[ $(cat "$PJSUA_CONNECT_FILE" 2>/dev/null) =~ ^[0-9]+\.[0-9]{6}$ ]]; do
      ms 10
    done
    echo "${BASH_REMATCH[0]} $EPOCHREALTIME CONNECT $pid" >>wrapper.log
  ) 3<&- &
  scheds+=($!)
fi
if [[ -n ${PJSUA_PAUSE_AT_MS:-} ]]; then
  (
    stoppable
    after "$PJSUA_PAUSE_AT_MS" && send STOP && ms "$PJSUA_PAUSE_FOR_MS" && send CONT
  ) 3<&- &
  scheds+=($!)
fi
if [[ -n ${PJSUA_KILL_AT_MS:-} ]]; then
  (
    stoppable
    after "$PJSUA_KILL_AT_MS" && send KILL
  ) 3<&- &
  scheds+=($!)
fi

# A trapped signal interrupts wait with a status above 128 while pjsua may
# still run; wait again until pjsua is gone. A zombie still passes kill -0,
# so the last wait reaps it and returns its real status.
while true; do
  status=0
  wait "$pid" || status=$?
  kill -0 "$pid" 2>/dev/null || break
done
trap - TERM
# Stopped before anything else, so that no late signal reaches a reused
# pid, and waited for, so that a kill that went out has its line in
# wrapper.log.
for s in "${scheds[@]}"; do
  kill -TERM "$s" 2>/dev/null || true
done
for s in "${scheds[@]}"; do
  wait "$s" || true
done

# Stopped after pjsua, so wavpoll's read after SIGTERM sees the close's
# flush, and killed after 5 s, so a stuck wavpoll cannot hold up the copy. A
# bare wait would end the wrapper under errexit before the copy.
kill -TERM "$wpid" 2>/dev/null || true
(
  sleep 5
  kill -KILL "$wpid" 2>/dev/null || true
) &
killer=$!
ws=0
wait "$wpid" || ws=$?
kill "$killer" 2>/dev/null || true

echo "$status" >exit-status
if ((ws)); then
  echo "$ws" >wavpoll-status
fi
shopt -s nullglob
files=(./*.wav ./*.log exit-status)
for f in wavpoll.txt wavpoll-status; do
  if [[ -e $f ]]; then
    files+=("$f")
  fi
done
tmp=
if ! tmp=$(mktemp -d "$outdir/.copy.XXXXXX") ||
  ! cp -- "${files[@]}" "$tmp"/; then
  echo "pjsua-wrapper: copying to $outdir failed${tmp:+, partial copy in $tmp}" >&2
  exit 1
fi
for f in "$tmp"/*; do
  if [[ ${f##*/} != exit-status ]] && ! mv -- "$f" "$outdir"/; then
    echo "pjsua-wrapper: moving $f to $outdir failed" >&2
    exit 1
  fi
done
if ! mv -- "$tmp/exit-status" "$outdir"/ || ! rmdir "$tmp"; then
  echo "pjsua-wrapper: moving exit-status to $outdir failed" >&2
  exit 1
fi
exit "$status"
