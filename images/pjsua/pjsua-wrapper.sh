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
# cannot stop the media clock. OUTDIR must be absolute. pjsua's stdin is
# the FIFO /run/pjsua/stdin (send "q" by writing to it), its pid is in
# /run/pjsua/pjsua.pid, and its stdout and stderr go to stdout.log and
# stderr.log there.
#
# When pjsua exits, however it exits, the wrapper copies /run/pjsua/*.wav,
# /run/pjsua/*.log and exit-status to OUTDIR and exits with pjsua's status.
# exit-status is moved into OUTDIR last, so OUTDIR holds it only when every
# file was copied; a failed copy exits 1 and leaves its files in a .copy.*
# directory inside OUTDIR.
# SIGTERM is forwarded to pjsua. exit-status is pjsua's exit status, or 128
# plus the signal that killed it. pjsua also returns 0 when its
# initialization fails, so 0 means only that no signal killed it, not that
# it ran or quit on "q".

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
run=/run/pjsua

if [[ $(stat -f -c %T "$run" 2>/dev/null) != tmpfs ]]; then
  echo "pjsua-wrapper: $run must be a tmpfs" >&2
  exit 2
fi
cd "$run"
mkfifo stdin
# Held open read-write, so the FIFO always has a writer and pjsua never
# reads EOF, which it treats as "q".
exec 3<>stdin

pjsua "$@" <&3 3<&- >stdout.log 2>stderr.log &
pid=$!
echo "$pid" >pjsua.pid
if ((term)); then
  kill -TERM "$pid" 2>/dev/null || true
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

echo "$status" >exit-status
shopt -s nullglob
tmp=
if ! tmp=$(mktemp -d "$outdir/.copy.XXXXXX") ||
  ! cp -- ./*.wav ./*.log exit-status "$tmp"/; then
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
