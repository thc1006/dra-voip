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

# m04lab_test.sh checks m04lab.sh's refusals, which come before it
# touches the lab, that a locked lab exits 75, and that a run stopped
# during call A stops call A's g0run.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../.." && pwd)
T=$(mktemp -d)
holder=
trap '[[ -z $holder ]] || kill "$holder"; rm -rf "$T"' EXIT
# shellcheck source=hack/lib/selftest.sh
source "$root/hack/lib/selftest.sh"
export HOME=$T/home LAB_STATE=$T/state
mkdir -p "$HOME" "$T/stage/bin" "$T/state/builds/b1" "$T/state/bin/current"
echo b1 >"$T/state/current"
cp "$root/hack/lab/lib.sh" "$root/hack/lab/previous-logs.sh" "$root/hack/lab/relayident.sh" "$T/stage/"

# m04lab [ARG...] runs m04lab.sh with its stdin closed and puts its exit
# status in rc. Its logged steps are read from OUT/steps.txt: the tee that
# copies its stderr to T/out may still be writing after it exits.
m04lab() {
  rc=0
  timeout -k 5 60 "$root/test/e2e/g2/m04/m04lab.sh" "$@" >"$T/out" 2>&1 </dev/null || rc=$?
}

for args in "" "$T/stage" "$T/stage $T/run extra"; do
  # shellcheck disable=SC2086 # the words are the arguments
  m04lab $args
  if ((rc != 2)) || ! grep -q '^usage: m04lab.sh ' "$T/out" || [[ -e $T/run ]]; then
    fail "m04lab.sh $args: exit $rc, $(cat "$T/out")"
  fi
done
DEMO_SEED=0 m04lab "$T/stage" "$T/run"
if ((rc != 2)) || ! grep -q 'DEMO_SEED 0 is not a positive integer' "$T/out" || [[ -e $T/run ]]; then
  fail "seed 0: exit $rc, $(cat "$T/out")"
fi
M04_STOP_SECONDS=0 m04lab "$T/stage" "$T/run"
if ((rc != 2)) || ! grep -q 'M04_STOP_SECONDS 0 is not a positive integer' "$T/out" || [[ -e $T/run ]]; then
  fail "stop 0: exit $rc, $(cat "$T/out")"
fi

# A stage without the M04 tools: m04lab.sh names the first missing one.
for b in m04 dra-voip-plan g0run; do
  m04lab "$T/stage" "$T/run"
  if ((rc != 2)) || ! grep -q "bin/$b is missing" "$T/out" || [[ -e $T/run ]]; then
    fail "no bin/$b: exit $rc, $(cat "$T/out")"
  fi
  printf '#!/bin/sh\n' >"$T/stage/bin/$b"
  chmod +x "$T/stage/bin/$b"
done
printf '#!/bin/sh\n' >"$T/stage/bin/nftrules"
chmod +x "$T/stage/bin/nftrules"

# labctl revert succeeds, but another process holds the lab lock.
printf '#!/bin/sh\nexit 0\n' >"$T/state/bin/current/labctl"
chmod +x "$T/state/bin/current/labctl"
timeout -k 5 60 flock "$HOME/.dra-voip-lab.lock" sleep 60 &
holder=$!
for _ in $(seq 50); do
  flock -n "$HOME/.dra-voip-lab.lock" true || break
  sleep 0.1
done
! flock -n "$HOME/.dra-voip-lab.lock" true || fail "the holder did not take the lab lock in 5 s"
m04lab "$T/stage" "$T/run"
if ((rc != 75)) || ! grep -q 'the lab is locked' "$T/run/steps.txt" || [[ -e $HOME/dra-voip-remote/QUIET ]]; then
  fail "a held lab lock: exit $rc, $(cat "$T/out")"
fi
kill "$holder"
wait "$holder" || true
holder=

# A run that stops while call A is placed: relay-1 never carries it, and
# finish stops call A's g0run, which takes a second to stop, before the
# evidence.
mkdir -p "$T/bin"
printf '#!/bin/sh\n' >"$T/bin/kubectl"
# shellcheck disable=SC2016 # the fake's own expansion
printf '#!/bin/sh\necho $$ >"%s/g0run.pid"\ntrap "sleep 1; touch %s/g0run.stopped; exit 0" TERM\nfor _ in $(seq 600); do sleep 0.1; done\n' "$T" "$T" >"$T/stage/bin/g0run"
chmod +x "$T/bin/kubectl" "$T/stage/bin/g0run"
echo c0ffee >"$T/stage/commit"
echo '{"items": [{"metadata": {"name": "r1"}, "spec": {"claimUID": "uid-relay-1", "block": "b1", "blocks": [{"name": "b1", "kamailioSetID": 1}]}}]}' >"$T/k.json"
cat >>"$T/stage/lib.sh" <<SH
# The fakes of m04lab_test.sh: a lab that installs nothing.
k() { case \$* in *jsonpath*) [[ -e $T/g0run.stopped ]] && echo stopped >"$T/at-evidence" || echo running >"$T/at-evidence" ;; *"endpointownership r1 "*) jq '.items[0]' "$T/k.json" ;; *) cat "$T/k.json" ;; esac; }
on() { :; }
remote_jobs() { echo 0; }
g2_images() { NODE=n; }
g2_manifests() { :; }
g2_chart() { :; }
g2_kamailio() { :; }
g2_blocks() { :; }
g2_relay() { declare -gA uids; uids[\$2]=uid-\$2; }
wait_for() { until [[ -s $T/g0run.pid ]]; do sleep 0.1; done; log "not within \$1 s: \$2"; return 1; }
SH
PATH=$T/bin:$PATH m04lab "$T/stage" "$T/stopped"
g=$(cat "$T/g0run.pid" 2>/dev/null || true)
if ((rc != 1)) || ! grep -q 'relay-1 carried no media of call A' "$T/stopped/steps.txt" || [[ -z $g ]] || kill -0 "$g" 2>/dev/null ||
  [[ $(cat "$T/at-evidence" 2>/dev/null) != stopped ]]; then
  fail "call A placed at the stop: exit $rc, g0run ${g:-not started}, at the evidence $(cat "$T/at-evidence" 2>/dev/null), $(cat "$T/out")"
  [[ -z $g ]] || kill "$g" 2>/dev/null || true
fi

# A g0run that ignores SIGTERM: after M04_STOP_SECONDS, finish kills it.
rm "$T/g0run.pid"
# shellcheck disable=SC2016 # the fake's own expansion
printf '#!/bin/sh\necho $$ >"%s/g0run.pid"\ntrap "" TERM\nfor _ in $(seq 600); do sleep 0.1; done\n' "$T" >"$T/stage/bin/g0run"
PATH=$T/bin:$PATH M04_STOP_SECONDS=1 m04lab "$T/stage" "$T/killed"
g=$(cat "$T/g0run.pid" 2>/dev/null || true)
# The killed g0run stays a zombie until a subreaper or init reaps it,
# which can come after m04lab.sh has exited.
for _ in $(seq 50); do
  kill -0 "$g" 2>/dev/null || break
  sleep 0.1
done
if ((rc != 1)) || ! grep -q 'call A did not stop in 1 s; killed' "$T/killed/steps.txt" || [[ -z $g ]] || kill -0 "$g" 2>/dev/null; then
  fail "a g0run that ignores SIGTERM: exit $rc, g0run ${g:-not started}, $(cat "$T/out")"
  [[ -z $g ]] || kill -KILL "$g" 2>/dev/null || true
fi

((fails == 0)) || exit 1
echo "m04lab_test: ok"
