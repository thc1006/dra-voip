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

# sipcase_test.sh runs sipcase.sh against a fake lib.sh, go, podman,
# sleep and sipcase, and checks what it gives sipcase kind, its scripts
# and when it creates the trigger files.

set -o errexit -o nounset -o pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/../../.." && pwd)
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
fails=0
fail() {
  echo "FAIL: $*" >&2
  fails=$((fails + 1))
}

mkdir -p "$T/root/test/e2e/g2" "$T/bin"
cp "$here/sipcase.sh" "$T/root/test/e2e/g2/"
cp -r "$root/test/media/sipua/testdata" "$T/scripts"
mkdir -p "$T/root/test/media/sipua"
ln -s "$T/scripts" "$T/root/test/media/sipua/testdata"
cat >"$T/root/test/e2e/g2/lib.sh" <<'SH'
root=$T/root runtime=podman name=dravoip-g1-g2-sipcase subnet=10.89.0.0/24 cp_ip=10.89.0.4
pjsua=localhost/dra-voip/pjsua:x
mkdir -p "$1"
out=$(cd "$1" && pwd)
g2_up() {
  echo "g2_up $* relays ${g2_relays:-2}" >>"$T/calls"
  printf '1 10.89.0.221 32 5060\n1 10.89.0.222 32 5060\n' >"$out/ua.list"
  placing=()
}
step() { echo "step $*" >>"$out/steps.txt"; }
fail() {
  echo "fail $*" >>"$out/steps.txt"
  exit 1
}
# The polls do not wait on the fake sleep.
wait_for() {
  local i
  for i in {1..200}; do
    "${@:3}" >/dev/null 2>&1 && return
    /bin/sleep 0.05
  done
  fail "no $2"
}
SH
# The fake go builds each binary as a script that logs its arguments, or
# as the fake of that name. The fake sipcase kind writes ua-a's call step,
# ended T0_AGO seconds ago, and waits for the BYE's trigger.
cat >"$T/bin/go" <<'SH'
#!/bin/bash
echo "go CGO_ENABLED=${CGO_ENABLED:-} $*" >>"$T/calls"
printf '#!/bin/bash\necho "%s $*" >>"$T/calls"\n' "${4##*/}" >"$3"
if [[ -e $T/fake/${4##*/} ]]; then cat "$T/fake/${4##*/}" >>"$3"; fi
chmod +x "$3"
SH
mkdir "$T/fake"
cat >"$T/fake/sipcase" <<'SH'
out=$(sed -n 's/.* -out \([^ ]*\).*/\1/p' <<<"$*")
case $1 in
kind)
  mkdir -p "$out/ua-a/out"
  ns=$(($(date +%s%N) - T0_AGO * 1000000000))
  jq -cn --arg end "$(date -u -d "@${ns:0:-9}.${ns: -9}" +%FT%T.%NZ)" '{id: "call", end: $end}' >"$out/ua-a/out/steps.jsonl"
  for i in {1..200}; do
    if ls "$out/triggers/"*-bye >/dev/null 2>&1; then exit "${KIND_EXIT:-0}"; fi
    /bin/sleep 0.05
  done
  exit 3
  ;;
esac
SH
cat >"$T/bin/podman" <<'SH'
#!/bin/bash
echo "podman $*" >>"$T/calls"
cat "$T/ps" 2>/dev/null || true
SH
# The fake sleep keeps how long it was asked to sleep, the triggers there
# were, and when the sleep would end, in seconds after the call step.
cat >"$T/bin/sleep" <<'SH'
#!/bin/bash
now=$(date +%s.%N)
end=$(date -d "$(jq -r .end "$T/out/ua-a/out/steps.jsonl")" +%s.%N)
due=$(awk -v now="$now" -v s="$1" -v end="$end" 'BEGIN { printf "%.3f", now + s - end }')
echo "$1 $(ls "$T/out/triggers" | paste -sd,) $due" >>"$T/sleeps"
SH
chmod +x "$T/bin/"*

# drive VARIANT ENV... runs sipcase.sh for VARIANT with ENV in a new
# OUT_DIR, $T/out, and sets rc to its exit status.
drive() {
  rm -rf "$T/out" "$T/calls" "$T/sleeps"
  mkdir "$T/out" "$T/out/triggers"
  run_in "$T/out" "$@"
}

# run_in OUT_DIR VARIANT ENV... is drive in OUT_DIR as it is.
run_in() {
  rc=0
  (cd "$T" && env T="$T" PATH="$T/bin:$PATH" T0_AGO=4 SIPCASE_VARIANT="$2" "${@:3}" "$T/root/test/e2e/g2/sipcase.sh" "$1" 2>"$T/stderr") || rc=$?
}

# sleeps WANT...: the driver's sleeps would end WANT seconds after the call
# step, or up to 0.9 s later on a busy host, in order.
sleeps() {
  (($(wc -l <"$T/sleeps") == $#)) &&
    paste -d' ' "$T/sleeps" <(printf '%s\n' "$@") | awk '$1 !~ /^[0-9]+\.[0-9][0-9][0-9]$/ || $(NF - 1) - $NF < -0.01 || $(NF - 1) - $NF > 0.9 { exit 1 }'
}

# triggers WANT...: before each sleep, the triggers were WANT.
triggers() {
  [[ $(cut -d' ' -f2 "$T/sleeps" | paste -sd' ') == "$*" ]]
}

kind="kind -network dravoip-g1-g2-sipcase -subnet 10.89.0.0/24 -kamailio 10.89.0.4 -sipua $T/out/bin/sipua -out $T/out"
for v in m13-refuse m13-slow-refusal; do
  drive "$v"
  ((rc == 0)) || fail "$v: exit $rc: $(cat "$T/out/steps.txt")"
  grep -qx "g2_up 2 relays 1" "$T/calls" || fail "$v: not on relay-1 alone: $(cat "$T/calls")"
  grep -qx "sipcase $kind -a $T/out/scripts/ua-a.json -b $T/out/scripts/ua-b.json" "$T/calls" || fail "$v: kind: $(cat "$T/calls")"
  cmp -s "$T/scripts/$v-ua-b.json" "$T/out/scripts/ua-b.json" || fail "$v: ua-b's script: $(cat "$T/out/scripts/ua-b.json")"
  cmp -s "$T/scripts/m13-ua-a.json" "$T/out/scripts/ua-a.json" || fail "$v: ua-a's script: $(cat "$T/out/scripts/ua-a.json")"
  sleeps 10 20 30 || fail "$v: slept $(paste -s "$T/sleeps"), want ends at 10 20 30"
  triggers "" m13-reinvite-1 m13-reinvite-1,m13-reinvite-2 || fail "$v: triggers before each sleep: $(paste -s "$T/sleeps")"
  for f in m13-reinvite-1 m13-reinvite-2 m13-bye; do
    [[ -e $T/out/triggers/$f ]] || fail "$v: no trigger $f"
  done
done
grep -qx "go CGO_ENABLED=0 build -o $T/out/bin/sipua ./test/media/cmd/sipua" "$T/calls" || fail "sipua is not static: $(cat "$T/calls")"
grep -qx "podman ps --filter network=dravoip-g1-g2-sipcase --filter ancestor=localhost/dra-voip/pjsua:x --format {{.Names}}" \
  "$T/calls" || fail "no check for pjsua containers: $(cat "$T/calls")"

drive ng13-refused T0_AGO=40
((rc == 0)) || fail "ng13: exit $rc: $(cat "$T/out/steps.txt")"
grep -qx "sipcase $kind -a $T/out/scripts/ua-a.json" "$T/calls" || fail "ng13: kind: $(cat "$T/calls")"
cmp -s "$T/scripts/ng13-refused-ua-a.json" "$T/out/scripts/ua-a.json" || fail "ng13: ua-a's script: $(cat "$T/out/scripts/ua-a.json")"
# A call step that ended 40 s ago leaves no time to wait.
[[ $(cut -d" " -f1 "$T/sleeps" | paste -sd" ") == "0.000 0.000 0.000" ]] || fail "ng13: slept $(paste -s "$T/sleeps"), want 0 0 0"
triggers "" ng13-reinvite-1 ng13-reinvite-1,ng13-reinvite-2 || fail "ng13: triggers before each sleep: $(paste -s "$T/sleeps")"
t=("$T/out/triggers"/*)
[[ ${t[*]##*/} == "ng13-bye ng13-reinvite-1 ng13-reinvite-2" ]] || fail "ng13: triggers ${t[*]##*/}"

# A UA that did not meet a step fails the run, but not that of the slow
# refusal, which is only recorded.
drive m13-refuse KIND_EXIT=1
if ((rc != 1)) || ! grep -qE "^(fail )?sipcase kind exited with 1$" "$T/out/steps.txt"; then
  fail "kind exited with 1: exit $rc, $(cat "$T/out/steps.txt")"
fi
drive m13-slow-refusal KIND_EXIT=1
if ((rc != 0)) || ! grep -qx "sipcase kind exited with 1; see $T/out/kind.log" "$T/out/steps.txt"; then
  fail "kind exited with 1 in the slow refusal: exit $rc, $(cat "$T/out/steps.txt")"
fi

# A used OUT_DIR is refused before anything runs.
rm "$T/calls"
run_in "$T/out" m13-refuse
if ((rc != 1)) || [[ -e $T/calls ]] || ! grep -qx "fail $T/out holds an earlier run" "$T/out/steps.txt"; then
  fail "a used OUT_DIR: exit $rc, $(cat "$T/out/steps.txt")"
fi

echo dravoip-g1-g2-sipcase-ua-a >"$T/ps"
drive m13-refuse
rm "$T/ps"
((rc == 1)) || fail "a pjsua container left: exit $rc"
if grep -q '^sipcase kind' "$T/calls"; then fail "a pjsua container left: kind ran"; fi

drive m13
((rc == 2)) || fail "variant m13: exit $rc, want 2"
if [[ -e $T/calls ]]; then fail "variant m13: $(cat "$T/calls")"; fi

if ((fails)); then exit 1; fi
echo "sipcase_test.sh: ok"
