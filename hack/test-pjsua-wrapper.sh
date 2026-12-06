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
# logs and exit status out when pjsua quits on "q", is killed with SIGKILL,
# or the container is stopped, that it refuses a relative OUTDIR, and that a
# copy that fails part way leaves no exit-status in OUTDIR.
# CONTAINER_RUNTIME selects podman (default) or docker; PJSUA_IMAGE
# overrides the image.

set -o errexit -o nounset -o pipefail

runtime=${CONTAINER_RUNTIME:-podman}
image=${PJSUA_IMAGE:-localhost/dra-voip/pjsua:2.18-9-g1ddb4e0f}
work=$(mktemp -d)
ctr=
keep=

cleanup() {
  if [[ -n $ctr ]]; then
    "$runtime" rm -f "$ctr" >/dev/null 2>&1 || true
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
    "$runtime" logs "$ctr" >&2 || true
  fi
  keep=1
  exit 1
}

# refuse_leftover NAME stops the run when a container of that name exists; one
# left by an earlier run is not this run's to remove.
refuse_leftover() {
  if "$runtime" inspect --type container "$1" >/dev/null 2>&1; then
    fail "$1 already exists; remove it with: $runtime rm -f $1"
  fi
}

# start CASE runs the wrapper detached, with its outdir at $work/CASE.
start() {
  local name=dravoip-test-pjsua-wrapper-$1 out=$work/$1 user=() state
  mkdir "$out"
  case $runtime in
    # Maps the host user to the image's UID so the wrapper can write $out.
    podman) user=("--userns=keep-id:uid=10001,gid=10001") ;;
    *) chmod 0777 "$out" ;;
  esac
  refuse_leftover "$name"
  if ! "$runtime" run -d --name "$name" "${user[@]}" \
    --tmpfs /run/pjsua:rw,size=256m,mode=1777 \
    --memory=16g --memory-swap=16g --network none \
    -v "$out:/out" "$image" \
    pjsua-wrapper /out --null-audio --no-tcp --local-port=5070 \
    --log-level=5 --log-file=/run/pjsua/pjsua.log >/dev/null; then
    # run can create the container and then fail to start it.
    state=$("$runtime" inspect --type container --format '{{.State.Status}}' "$name" 2>/dev/null) || state=
    case $state in
      '') ;;
      created) "$runtime" rm "$name" >/dev/null || echo "remove it with: $runtime rm $name" >&2 ;;
      *) echo "$name is $state; remove it with: $runtime rm -f $name" >&2 ;;
    esac
    fail "$name: $runtime run failed"
  fi
  ctr=$name
}

# wait_ready waits for the menu prompt, which pjsua prints only after it
# initialized, then requires pjsua to still be alive: pjsua returns 0 when
# its initialization fails, so a clean exit status alone proves nothing.
wait_ready() {
  local i
  for ((i = 0; i < 100; i++)); do
    if "$runtime" exec "$ctr" grep -qF '>>> ' /run/pjsua/stdout.log 2>/dev/null; then
      break
    fi
    sleep 0.2
  done
  ((i < 100)) || fail "$ctr: no menu prompt in stdout.log"
  # shellcheck disable=SC2016 # expanded by the container's shell
  "$runtime" exec "$ctr" sh -c 'kill -0 "$(cat /run/pjsua/pjsua.pid)"' ||
    fail "$ctr: pjsua is not running"
}

# finish CASE WANT waits for the container and checks the copied output.
finish() {
  local out=$work/$1 want=$2 got
  got=$(timeout 60 "$runtime" wait "$ctr") || fail "$ctr: did not exit"
  [[ $got == "$want" ]] || fail "$ctr: wrapper exited $got, want $want"
  # pjsua writes its log through stdio without flushing, so a killed pjsua
  # can leave it empty; only the "q" case checks its content.
  [[ -f $out/pjsua.log ]] || fail "$ctr: no pjsua.log in outdir"
  [[ -f $out/stdout.log ]] || fail "$ctr: no stdout.log in outdir"
  [[ -f $out/stderr.log ]] || fail "$ctr: no stderr.log in outdir"
  [[ -f $out/exit-status ]] || fail "$ctr: no exit-status in outdir"
  got=$(<"$out/exit-status")
  [[ $got == "$want" ]] || fail "$ctr: exit-status $got, want $want"
}

done_case() {
  "$runtime" rm "$ctr" >/dev/null
  ctr=
  echo "PASS: $1"
}

# The wrapper changes directory before it copies, so a relative OUTDIR is a
# usage error.
name=dravoip-test-pjsua-wrapper-relative
refuse_leftover "$name"
got=0
"$runtime" run --rm --name "$name" --tmpfs /run/pjsua:rw,size=256m,mode=1777 \
  --memory=16g --memory-swap=16g --network none "$image" \
  pjsua-wrapper out --null-audio >/dev/null 2>"$work/relative.err" || got=$?
[[ $got == 2 ]] || fail "$name: wrapper exited $got, want 2"
grep -qF 'absolute' "$work/relative.err" || fail "$name: no usage error: $(<"$work/relative.err")"
echo "PASS: relative"

start quit
wait_ready
"$runtime" exec "$ctr" sh -c 'printf "q\n" > /run/pjsua/stdin' ||
  fail "$ctr: could not send q"
finish quit 0
grep -qF '>>> ' "$work/quit/stdout.log" || fail "$ctr: no menu prompt in copied stdout.log"
grep -qF 'PJSUA destroyed' "$work/quit/pjsua.log" || fail "$ctr: pjsua.log does not show a clean shutdown"
done_case quit

start kill
wait_ready
# shellcheck disable=SC2016 # expanded by the container's shell
"$runtime" exec "$ctr" sh -c 'kill -9 "$(cat /run/pjsua/pjsua.pid)"' ||
  fail "$ctr: could not kill pjsua"
finish kill 137
done_case kill

start stop
wait_ready
"$runtime" stop -t 30 "$ctr" >/dev/null || fail "$ctr: could not stop"
finish stop 143
done_case stop

# A log the wrapper cannot read makes the copy fail part way: the wrapper
# exits 1 and OUTDIR gets no exit-status, so the copy cannot pass as whole.
start partial
wait_ready
"$runtime" exec "$ctr" chmod 000 /run/pjsua/stderr.log ||
  fail "$ctr: could not make stderr.log unreadable"
"$runtime" exec "$ctr" sh -c 'printf "q\n" > /run/pjsua/stdin' ||
  fail "$ctr: could not send q"
got=$(timeout 60 "$runtime" wait "$ctr") || fail "$ctr: did not exit"
[[ $got == 1 ]] || fail "$ctr: wrapper exited $got, want 1"
[[ ! -e $work/partial/exit-status ]] || fail "$ctr: exit-status in outdir after a failed copy"
"$runtime" logs "$ctr" 2>&1 | grep -qF 'copying to /out failed' ||
  fail "$ctr: no copy failure in the wrapper's output"
done_case partial
