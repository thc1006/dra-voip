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

# Usage: hack/build-images_test.sh
#
# Runs copies of hack/build-images.sh nft-helper with a fake container
# runtime whose tag store is a file. Attempts pass, or fail in the build, the
# smoke test, an image inspect, the tag, either rename or on SIGTERM during
# the build, the smoke test or the build inputs check, on SIGINT during the
# smoke test, with a build that ignores TERM or leaves a process of its group
# outside the script's tree, and with an SBOM that does not match its label;
# one attempt runs while another moves the tag. The Go
# images voip-relay and voip-controller build from a git repository: tagged
# with the commit, without a network or a layer cache, and refused with
# uncommitted changes, a label of another commit, or a controller whose -h
# does not list -witness-source; voip-kamailio-executor's must list
# -control-term. pjsua's record must carry its main labels, and pjsua is
# refused without either.
# Checks that only a passing attempt replaces nft-helper.json and that one
# failing before the tag leaves the tag where it was. The record must name
# the image and the log of the attempt that wrote it, and a failed attempt
# keeps its log marked failed. A signal leaves no smoke container, also one
# that the stopped run or a child it starts makes after its removal, or the
# script names the one it could not remove. No container runtime is called.
# Set VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# tmp_in ROOT prints a new directory under ROOT in which a script runs, as
# the copies of the script and the fakes must; it fails where ROOT is noexec.
tmp_in() {
  local d
  d=$(mktemp -d -p "$1" 2>/dev/null) || return 1
  if printf '#!/bin/sh\n' >"$d/run" && chmod +x "$d/run" && "$d/run" 2>/dev/null; then
    rm "$d/run" && echo "$d" && return
  fi
  rm -rf "$d"
  return 1
}
# On tmpfs if scripts run there, so that neither the script nor a fake it
# waits for waits for the disk; /dev/shm is noexec in most containers.
# BUILD_IMAGES_TEST_SHM names another root, and BUILD_IMAGES_TEST_TMP=print
# prints the directory chosen and stops, for the check at the end.
tmp=$(tmp_in "${BUILD_IMAGES_TEST_SHM:-/dev/shm}") || tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
if [[ ${BUILD_IMAGES_TEST_TMP:-} == print ]]; then
  echo "$tmp"
  exit
fi
# shellcheck source=hack/lib/selftest.sh
source "$hack/lib/selftest.sh"
rc=0 err=

# copy DIR: a copy of the script and the Containerfiles under DIR, so the
# records land there and not in this worktree.
copy() {
  local f d
  mkdir -p "$1/hack" "$1/cmd"
  cp "$hack/build-images.sh" "$hack/build-inputs_test.sh" "$1/hack/"
  cp "$hack/../cmd/Containerfile" "$1/cmd/"
  for f in "$hack"/../images/*/Containerfile; do
    d=$1/images/$(basename "$(dirname "$f")")
    mkdir -p "$d"
    cp "$f" "$d/"
  done
}
root=$tmp/repo
copy "$root"
out=$root/_output/images
export FAKE_STORE=$tmp/tag FAKE_PIDFILE=$tmp/pid FAKE_MARKER=$tmp/marker REAL_MV
export FAKE_NAMES=$tmp/names FAKE_EVENTS=$tmp/events FAKE_LIB=$tmp/events.bash
export FAKE_NEVER=$tmp/never REAL_PGREP REAL_SLEEP
REAL_MV=$(command -v mv)
REAL_PGREP=$(command -v pgrep)
REAL_SLEEP=$(command -v sleep)
# The fakes wait with read -t on this FIFO, which no one writes to.
mkfifo "$FAKE_NEVER"

# In the signal cases the fakes add events to FAKE_EVENTS, one per line: the
# time since boot in centiseconds, who, the phase and what. The phase is pre
# until the script has sent TERM to the step's sink, kill once it has sent
# the step KILL or the step is gone, and term in between. The sink is a child
# of the step with TERM blocked, so a TERM sent to it stays pending until it
# ends, after the step; so does a KILL to any process. Read from /proc, the
# phase does not depend on when either process ran.
cat >"$FAKE_LIB" <<'FAKE'
# now sets t to the time since boot in centiseconds.
now() {
  local up
  read -r up _ </proc/uptime
  t=${up/./}
}
note() {
  local t
  now
  echo "$t $*" >>"$FAKE_EVENTS"
}
# sent PID MASK: PID has ended or has a signal of MASK pending. Its status
# is read at once, as lines read apart can disagree; a process reaped
# meanwhile shows no threads.
sent() {
  local -a l
  local k s='' p=0 n=0
  mapfile -t l 2>/dev/null <"/proc/$1/status" || return 0
  for k in "${l[@]}"; do
    case $k in
      State:*) s=${k:7:1} ;;
      SigPnd:* | ShdPnd:*) p=$((p | 16#${k:8})) ;;
      Threads:*) n=${k:9} ;;
    esac
  done
  [[ -n $s && $s != [ZX] ]] && ((n)) || return 0
  ((p & $2))
}
# left sets n to how many processes that pgrep found, and children that
# spawn started, are still there, zombies too, as for kill -0.
left() {
  local who found p
  local -a kids
  n=0
  while read -r _ who _ found; do
    [[ $who == pgrep ]] || continue
    for p in ${found#*:}; do
      if [[ -e /proc/$p ]]; then n=$((n + 1)); fi
    done
  done <"$FAKE_EVENTS"
  mapfile -t kids 2>/dev/null <"$FAKE_PIDFILE.child"
  for p in "${kids[@]}"; do
    if [[ -e /proc/$p ]]; then n=$((n + 1)); fi
  done
}
# phase sets ph to the phase and then t to the time.
phase() {
  local sink step
  read -r sink <"$FAKE_PIDFILE.sink"
  read -r step <"$FAKE_PIDFILE"
  if ! sent "$sink" $((1 << 14 | 1 << 8)); then
    ph=pre
  elif sent "$step" $((1 << 8)); then
    ph=kill
  else
    ph=term
  fi
  now
}
FAKE
# shellcheck source=/dev/null
. "$FAKE_LIB"

# The fake builds image FAKE_ATTEMPT, smoke-tests and inspects the image it
# is given, keeps the tag in FAKE_STORE and exits non-zero in the step
# FAKE_FAIL names. A label reads back as its own key, except the upstream.patch
# and pjsua.main ones, which are unset unless FAKE_FAIL is pjsua (then only
# FAKE_UNSET is), and sbom.sha256, the hash of the sbom.txt that cat
# prints: "sbom IMAGE", or something else when FAKE_FAIL is sbom; nosbom
# unsets it. cat also says on stderr in which container it ran.
mkdir "$tmp/bin"
cat >"$tmp/runtime" <<'FAKE'
#!/usr/bin/env bash
. "$FAKE_LIB"
# The fake's own waits are not the script's.
sleep() { "$REAL_SLEEP" "$@"; }
# sink starts the step's sink, a cat that reads until the step is gone, and
# waits until env has blocked TERM and started cat.
sink() {
  local c=
  exec 3> >(exec env --block-signal=TERM cat >/dev/null) 9<>"$FAKE_NEVER"
  echo "$!" >"$FAKE_PIDFILE.sink"
  for ((i = 0; i < 1000; i++)); do
    read -r -d '' c <"/proc/$!/cmdline"
    [[ $c != cat ]] || break
    read -r -t 0.01 -u 9
  done
}
# hold is the step of a signal case: it runs for 300 s, longer than the test
# waits for a script, unless TERM ends it first, which it records.
hold() {
  sink
  trap 'note step - TERM; [[ -z ${late:-} ]] || remake "$late"; [[ -z ${fork:-} ]] || spawn "$fork"; exit 143' TERM
  echo $$ >"$FAKE_PIDFILE"
  note step - ready
  read -r -t 300 -u 9
}
# remake NAME makes container NAME again once the script has removed it, as
# a run stopped while it creates its container does.
remake() {
  for ((i = 0; i < 100; i++)); do
    ! grep -q " rm $1\$" "$FAKE_EVENTS" || break
    sleep 0.05
  done
  mkdir -p "$FAKE_NAMES/$1"
}
# orphan starts a process of the step's process group whose parent ends at
# once, so it is not below the script, and waits until it is ready. It notes
# a TERM and ends on it.
orphan() {
  (
    (
      exec 9<>"$FAKE_NEVER" >/dev/null 2>&1
      trap 'note orphan - TERM; exit 143' TERM
      echo "$BASHPID" >"$FAKE_PIDFILE.orphan"
      note orphan - ready
      read -r -t 300 -u 9
    ) &
  )
  for ((i = 0; i < 100; i++)); do
    ! grep -q ' orphan - ready$' "$FAKE_EVENTS" || break
    sleep 0.05
  done
}
# hang waits FAKE_RM_HANG seconds of its own time, in short sleeps: a host
# that stops every process for a while stops the count too, so the script's
# bound on the call still comes first.
hang() {
  local i
  for ((i = 0; i < FAKE_RM_HANG * 10; i++)); do sleep 0.1; done
}
# spawn NAME starts a child that makes container NAME a second later, after
# its parent has ended and so is no longer below the script.
spawn() {
  note child - started
  (
    exec 3>&- 9>&-
    echo "$BASHPID" >>"$FAKE_PIDFILE.child"
    sleep 1
    mkdir -p "$FAKE_NAMES/$1"
    note child - ended
  ) &
}
case $1 in
  build)
    # The Go commands' build, whose output a Go image copies from.
    if [[ $* == *" --output "* ]]; then
      echo "compile $FAKE_ATTEMPT"
      echo "${*:2}" >>"$FAKE_STORE.compile"
      echo "buildkit ${DOCKER_BUILDKIT:-unset}" >>"$FAKE_STORE.compile"
      if [[ -e ${*: -1}/vendor/modules.txt ]]; then echo "vendored context" >>"$FAKE_STORE.compile"; fi
      [[ $FAKE_FAIL != compile ]] || exit 42
      mkdir "${*: -1}/out" && echo "$FAKE_ATTEMPT" >"${*: -1}/out/commands"
      exit 0
    fi
    echo "build $FAKE_ATTEMPT"
    readlink "/proc/$$/fd/0" >"$FAKE_STORE.stdin.build"
    # Not on stdout: the cases whose stderr reader goes away count its lines.
    echo "${*:2}" >"$FAKE_STORE.build"
    if [[ -e ${*: -1}/commands ]]; then echo "compiled context" >>"$FAKE_STORE.build"; fi
    [[ $FAKE_FAIL != build ]] || exit 41
    if [[ $FAKE_FAIL == signal || $FAKE_FAIL == signalorphan ]]; then
      [[ $FAKE_FAIL != signalorphan ]] || orphan
      hold
      echo "built after the signal" >"$FAKE_STORE"
    fi
    # Ignores TERM, for at most 300 s.
    if [[ $FAKE_FAIL == stubborn ]]; then
      sink
      trap '' TERM
      echo $$ >"$FAKE_PIDFILE"
      note step - ready
      read -r -t 300 -u 9
    fi
    while (($#)); do
      if [[ $1 == --iidfile ]]; then echo "sha256:$FAKE_ATTEMPT" >"$2"; fi
      if [[ $1 == -t ]]; then echo "$FAKE_ATTEMPT" >"$FAKE_STORE"; fi
      shift
    done
    ;;
  run)
    readlink "/proc/$$/fd/0" >>"$FAKE_STORE.stdin.run"
    # Like podman, refuses a name a live container already has.
    while [[ $1 != --name ]]; do shift; done
    [[ $2 == dravoip-* ]] || exit 98
    mkdir -p "$FAKE_NAMES"
    if ! mkdir "$FAKE_NAMES/$2" 2>/dev/null; then
      echo "the container name \"$2\" is already in use" >&2
      exit 125
    fi
    trap 'rmdir "$FAKE_NAMES/$2"' EXIT
    if [[ ${*: -2:1} == cat ]]; then
      echo "inputs $FAKE_ATTEMPT in $2" >&2
      if [[ $FAKE_FAIL == signalinputs ]]; then
        trap - EXIT
        hold
      fi
      if [[ $FAKE_FAIL == sbom ]]; then echo "other sbom"; else echo "sbom ${*: -3:1}"; fi
      exit 0
    fi
    # The Go daemons' usage, which exits 2; nowitness and noterm have a flag
    # of the same prefix instead.
    if [[ ${*: -1} == -h ]]; then
      if [[ $FAKE_FAIL == nowitness ]]; then echo "  -witness-addr string"; else echo "  -witness-source string"; fi
      if [[ $FAKE_FAIL == noterm ]]; then echo "  -control-plane string"; else echo "  -control-term string"; fi
      exit 2
    fi
    echo "smoke $FAKE_ATTEMPT on ${*: -4:1}"
    echo "${*: -1}" >"$FAKE_STORE.smoke"
    [[ $FAKE_FAIL != run && $FAKE_FAIL != runmv ]] || exit 44
    if [[ $FAKE_FAIL == signalrun || $FAKE_FAIL == signallate || $FAKE_FAIL == signalfork ]]; then
      # The container outlives this client, as under podman's conmon.
      trap - EXIT
      [[ $FAKE_FAIL != signallate ]] || late=$2
      [[ $FAKE_FAIL != signalfork ]] || fork=$2
      hold
      echo "smoked after the signal" >"$FAKE_STORE"
    fi
    # Holds the smoke test until FAKE_SMOKE_GATE exists, after saying so.
    if [[ -n ${FAKE_SMOKE_GATE:-} ]]; then
      : >"$FAKE_SMOKE_GATE.waiting"
      for ((n = 0; n < 600; n++)); do
        [[ -e $FAKE_SMOKE_GATE ]] && break
        sleep 0.1
      done
    fi
    ;;
  tag)
    [[ $FAKE_FAIL != tag && $FAKE_FAIL != taghang ]] || exit 46
    echo "$2" >"$FAKE_STORE"
    if [[ $FAKE_FAIL == retag ]]; then echo other >"$FAKE_STORE"; fi
    ;;
  image)
    [[ $FAKE_FAIL != inspect ]] || exit 45
    ref=$5
    # A tag lookup that hangs, after saying so in FAKE_MARKER.
    if [[ $FAKE_FAIL == taghang && $ref == localhost/* ]]; then
      : >"$FAKE_MARKER"
      sleep 20
    fi
    if [[ $ref == localhost/* ]]; then ref=$(<"$FAKE_STORE"); fi
    case $4 in
      '{{.Id}}') echo "${ref#sha256:}" ;;
      *upstream.patch* | *pjsua.main*)
        key=${4#*\"}
        key=${key%%\"*}
        if [[ $FAKE_FAIL == pjsua && $key != "${FAKE_UNSET:-}" ]]; then echo "$key"; else echo '<no value>'; fi
        ;;
      *apt-snapshot.debian\"*)
        case $FAKE_FAIL in
          nolabel) echo '<no value>' ;;
          ctrllabel) printf '\001\t\n' ;;
          *) echo dra-voip.apt-snapshot.debian ;;
        esac
        ;;
      *upstream.version*)
        case $FAKE_FAIL in
          odd) printf '2.18 "a" \\b\tc\n' ;;
          badutf8) printf '2.18 \xff\n' ;;
          # Above U+10FFFF, which UTF-8 to UTF-8 conversion lets through.
          badutf8high) printf '2.18 \xf4\x90\x80\x80\n' ;;
          noversion) echo '<no value>' ;;
          *) echo dra-voip.upstream.version ;;
        esac
        ;;
      *upstream.commit*) echo "${FAKE_COMMIT:-dra-voip.upstream.commit}" ;;
      *sbom.sha256*)
        sum=$(echo "sbom $ref" | sha256sum)
        if [[ $FAKE_FAIL == nosbom ]]; then echo '<no value>'; else echo "${sum%% *}"; fi
        ;;
      *)
        key=${4#*\"}
        echo "${key%%\"*}"
        ;;
    esac
    ;;
  ps)
    [[ -z ${FAKE_PS_FAIL:-} ]] || exit 125
    name=${4#name=^}
    [[ ! -d $FAKE_NAMES/${name%\$} ]] || echo "${name%\$}"
    ;;
  kill)
    phase
    note runtime "$ph" kill "$2"
    # A kill that hangs and ignores TERM, with FAKE_RM_DEAF set.
    if [[ -n ${FAKE_RM_DEAF:-} ]]; then
      trap '' TERM
      hang
      note runtime - kill ended
    fi
    ;;
  rm)
    [[ $2 == -f ]] || exit 99
    phase
    note runtime "$ph" rm "$3"
    # A removal that hangs, as one stuck in the runtime does, and with
    # FAKE_RM_DEAF set ignores TERM too.
    if [[ -n ${FAKE_RM_DEAF:-} ]]; then trap '' TERM; fi
    if [[ -n ${FAKE_RM_HANG:-} ]]; then
      hang
      note runtime - rm ended
      exit 0
    fi
    rmdir "$FAKE_NAMES/$3" 2>/dev/null || true
    ;;
  *)
    echo "fake runtime: unexpected call: $*" >&2
    exit 99
    ;;
esac
FAKE
# The fake mv fails the rename of the passing log (logmv), of the record
# (jsonmv) or of a failed attempt's log (runmv). After it publishes the
# record it can also fail (afterpub), fail leaving it unreadable (pubunread)
# or signal the script (sigpub).
cat >"$tmp/bin/mv" <<'FAKE'
#!/usr/bin/env bash
dst=${*: -1}
case $FAKE_FAIL:$dst in
  runmv:*.failed.log) exit 1 ;;
  logmv:*.failed.log | jsonmv:*.failed.log) ;;
  logmv:*.log | jsonmv:*/nft-helper.json) exit 1 ;;
  afterpub:*/nft-helper.json)
    "$REAL_MV" "$@"
    exit 1
    ;;
  pubunread:*/nft-helper.json)
    "$REAL_MV" "$@"
    chmod 000 "$dst"
    exit 1
    ;;
  sigpub:*/nft-helper.json)
    "$REAL_MV" "$@"
    kill -TERM "$PPID"
    exit 0
    ;;
esac
exec "$REAL_MV" "$@"
FAKE
chmod +x "$tmp/runtime" "$tmp/bin/mv"
# The signal cases give the script a pgrep and a sleep that record each call
# with its phase. pgrep adds how many processes found before are left and
# what it found; it reads -P from /proc/PID/task/*/children, not from every
# process, so that a loaded host barely slows a listing.
mkdir "$tmp/listbin"
cat >"$tmp/listbin/pgrep" <<'FAKE'
#!/usr/bin/env bash
. "$FAKE_LIB"
phase
if [[ $# == 2 && $1 == -P ]]; then
  out=$(cat /proc/"$2"/task/*/children 2>/dev/null | tr -s ' ' '\n')
  [[ -n $out ]]
else
  out=$("$REAL_PGREP" "$@")
fi
rc=$?
# The script leaves out the subshell that runs the listing: the parent of
# this call or, if bash forked once more, its grandparent.
read -r s <"/proc/$PPID/stat"
s=${s##*) } s=${s#* }
up=" $PPID ${s%% *} "
found=()
for p in $out; do
  [[ $up == *" $p "* ]] || found+=("$p")
done
left
echo "$t pgrep $ph left=$n $* : ${found[*]}" >>"$FAKE_EVENTS"
[[ -z $out ]] || echo "$out"
exit "$rc"
FAKE
cat >"$tmp/listbin/sleep" <<'FAKE'
#!/usr/bin/env bash
. "$FAKE_LIB"
phase
"$REAL_SLEEP" "$@"
note sleep "$ph" "$@"
FAKE
chmod +x "$tmp/listbin/pgrep" "$tmp/listbin/sleep"

run() { # ATTEMPT FAIL [ROOT]
  rc=0
  rm -f "$FAKE_EVENTS"
  FAKE_ATTEMPT=$1 FAKE_FAIL=$2 CONTAINER_RUNTIME=$tmp/runtime PATH=$tmp/bin:$PATH \
    "${3:-$root}/hack/build-images.sh" nft-helper >"$tmp/out" 2>&1 || rc=$?
  err=$(<"$tmp/out")
}
# detail: what check prints under a fail.
detail() {
  echo "rc=$rc"
  printf 'output:\n%s\nfiles:\n%s\n' "$err" "$(ls -lA "$out" 2>&1)"
  if [[ -s $FAKE_EVENTS ]]; then printf 'events:\n%s\n' "$(<"$FAKE_EVENTS")"; fi
}
rc_is() { [[ $rc == "$1" ]]; }
no_failed() { ! grep -q failed <<<"$err"; }
says() { grep -qF -- "$1" <<<"$err"; }
not_says() { ! grep -qF -- "$1" <<<"$err"; }
not() { ! "$@"; }
tagged() { [[ $(<"$FAKE_STORE") == "$1" ]]; }

# logged [DIR]: the log the record names.
logged() { sed -n 's/^  "buildLog": "\(.*\)",$/\1/p' "${1:-$out}/nft-helper.json" 2>/dev/null; }

# published ATTEMPT [DIR]: the record is the one ATTEMPT wrote, and the log it
# names is that attempt's passing log, with the smoke test run on its image.
published() {
  local dir=${2:-$out} log sbom
  log=$(logged "$dir")
  sbom=$(echo "sbom $1" | sha256sum)
  [[ $log == nft-helper.*.log && $log != *.failed.log ]] || return 1
  grep -qxF "build $1" "$dir/$log" && grep -qxF "smoke $1 on $1" "$dir/$log" || return 1
  diff -u - "$dir/nft-helper.json" <<EOF
{
  "image": "localhost/dra-voip/nft-helper:0.1",
  "imageID": "$1",
  "buildLog": "$log",
  "base": "dra-voip.base",
  "aptSnapshot": {
    "debian": "dra-voip.apt-snapshot.debian",
    "debianSecurity": "dra-voip.apt-snapshot.debian-security"
  },
  "sbomSHA256": "${sbom%% *}",
  "main": null,
  "mainSHA256": null,
  "upstream": {
    "version": "dra-voip.upstream.version",
    "commit": "dra-voip.upstream.commit",
    "patch": null,
    "patchSHA256": null
  }
}
EOF
}
unchanged() { cmp -s "$tmp/one.json" "$out/nft-helper.json"; }

# count GLOB N: N files in the output directory match GLOB.
count() {
  local n=0 f
  for f in "$out"/$1; do
    [[ -e $f ]] && n=$((n + 1))
  done
  [[ $n == "$2" ]]
}

# failed_log ATTEMPT LINE: the failed log of ATTEMPT holds LINE.
failed_log() {
  local f
  for f in "$out"/nft-helper.*.failed.log; do
    if grep -qxF "build $1" "$f" 2>/dev/null; then
      grep -qxF "$2" "$f"
      return
    fi
  done
  return 1
}

# Only the record and logs stay: no unfinished attempt, image ID file or
# record that was never published.
tidy() {
  local f
  for f in "$out"/*; do
    case ${f##*/} in
      nft-helper.json | nft-helper.*.log) ;;
      *) return 1 ;;
    esac
  done
}

# The log is as readable as the record.
same_mode() {
  local log
  log=$(logged)
  # shellcheck disable=SC2012 # both names are known
  [[ $(ls -l "$out/$log" | cut -c1-10) == $(ls -l "$out/nft-helper.json" | cut -c1-10) ]]
}

# Run with a file as stdin, which the steps must not read.
rm -f "$FAKE_STORE".stdin.*
run one '' <"$tmp/runtime"
check "pass: exit 0" rc_is 0
check "pass: steps read /dev/null" test "$(sort -u "$FAKE_STORE".stdin.*)" = /dev/null
check "pass: published" published one
check "pass: tagged" tagged one
check "pass: one log" count 'nft-helper.*.log' 1
check "pass: no failure reported" no_failed
check "pass: log mode as the record's" same_mode
check "pass: tidy" tidy
check "pass: inputs read in the attempt's container" \
  grep -qE '^inputs one in dravoip-verify-nft-helper\.[0-9]{8}T[0-9]{6}Z\.[[:alnum:]]{6}$' <<<"$err"
cp "$out/nft-helper.json" "$tmp/one.json"

# failing FAIL RC ATTEMPT LINE NAME: an attempt failing in FAIL exits RC,
# leaves the record, and keeps a failed log holding LINE.
failing() {
  local fail=$1 want=$2 attempt=$3 line=$4 name=$5 n=0 f
  for f in "$out"/nft-helper.*.failed.log; do
    [[ -e $f ]] && n=$((n + 1))
  done
  run "$attempt" "$fail"
  check "$name: exit $want" rc_is "$want"
  check "$name: record unchanged" unchanged
  check "$name: record still published" published one
  case $fail in
    # The image passed and was tagged before the renames.
    logmv | jsonmv)
      check "$name: tagged" tagged "$attempt"
      check "$name: says the tag moved" says "nft-helper:0.1 names this attempt's image $attempt"
      ;;
    retag) ;;
    *)
      check "$name: tag unchanged" tagged one
      check "$name: does not say the tag moved" not_says "names this attempt's image"
      ;;
  esac
  echo one >"$FAKE_STORE"
  check "$name: log marked failed" count 'nft-helper.*.failed.log' $((n + 1))
  check "$name: failed log has $line" failed_log "$attempt" "$line"
  check "$name: names the failed log" says '.failed.log; nft-helper.json not replaced'
  check "$name: tidy" tidy
}
failing run 44 two "smoke two on two" "smoke fails"
failing build 41 three "build three" "build fails"
failing inspect 45 four "build four" "inspect fails"
failing tag 46 five "smoke five on five" "tag fails"
failing retag 1 six "smoke six on six" "tag moved"
check "tag moved: says so" says 'was moved off six by another build'
failing logmv 1 seven "smoke seven on seven" "log rename fails"
failing jsonmv 1 eight "smoke eight on eight" "record rename fails"
failing nolabel 1 fourteen "smoke fourteen on fourteen" "label missing"
check "label missing: names it" says 'label dra-voip.apt-snapshot.debian is empty'
failing sbom 1 thirty "smoke thirty on thirty" "sbom differs"
check "sbom differs: says so" says 'FAIL: nft-helper: sbom.txt has sha256'

# The smoke test fails and so does the rename that marks its log: the exit
# status is still the smoke test's, and the message names the log left.
run eleven runmv
check "mark fails: exit 44" rc_is 44
check "mark fails: record unchanged" unchanged
check "mark fails: names the unmarked log" grep -qE 'failed, log in .*/nft-helper\.[0-9TZ]+\.[[:alnum:]]+; nft-helper\.json not replaced$' <<<"$err"
for f in "$out"/nft-helper.*; do
  case $f in
    *.log | *.json) ;;
    *) rm "$f" ;;
  esac
done

# Twice the longest wait measured: 30.25 s, a kill and rm that both time out.
guard=60

# start FAIL ATTEMPT: starts the script on its own, in its own process group,
# with the step FAIL names and the recording pgrep and sleep; sets pid.
# A shell cannot trap INT if this test started with it ignored, as a
# background job of a script does, so env resets it here and below.
start() {
  rm -f "$FAKE_PIDFILE" "$FAKE_PIDFILE".* "$FAKE_EVENTS"
  set -m
  FAKE_ATTEMPT=$2 FAKE_FAIL=$1 CONTAINER_RUNTIME=$tmp/runtime PATH=$tmp/listbin:$PATH \
    env --default-signal=INT "$root/hack/build-images.sh" nft-helper >"$tmp/out" 2>&1 &
  pid=$!
  set +m
}

# wait_ready DIR LINE PID: waits until the step is ready and LINE has reached
# an attempt's log in the tree DIR, or PID is gone.
wait_ready() {
  local end=$((SECONDS + guard))
  until grep -qs ' step - ready$' "$FAKE_EVENTS" && grep -qsxF "$2" "$1"/_output/images/nft-helper.*; do
    kill -0 "$3" 2>/dev/null && ((SECONDS < end)) || return 0
    sleep 0.1
  done
}

# wait_script PID NAME: waits for PID and sets rc. A PID still running after
# guard seconds is killed and fails the case NAME. The guard counts polls, so
# a host that stops or starves this loop stretches it as it does the script.
wait_script() {
  local i hung=
  for ((i = 0; i < guard * 10; i++)); do
    kill -0 "$1" 2>/dev/null || break
    sleep 0.1
  done
  if kill -0 "$1" 2>/dev/null; then
    hung=1
    kill -KILL "$1" 2>/dev/null || true
  fi
  note test - exit
  rc=0
  wait "$1" || rc=$?
  check "$2: ends before the ${guard} s hang guard" test -z "$hung"
  [[ -z $hung ]] || { guard=40 && echo "hang guard now 40 s, still above the longest wait"; }
}

since_signal() { sed -n '/ test - signal$/,$p' "$FAKE_EVENTS"; }

# one_listing: between the signal and its TERM the script only listed the
# processes below it, once: pgrep -P calls, one for the script and one for
# each process they found.
one_listing() {
  local who ph args p calls=0 found=0
  while read -r _ who ph _ args; do
    [[ $ph == pre ]] || continue
    [[ $who == pgrep && $args == '-P '* ]] || return 1
    calls=$((calls + 1))
    for p in ${args#*:}; do found=$((found + 1)); done
  done < <(since_signal)
  ((calls == found + 1))
}

# polls_stop: once a listing found nothing below the script, and neither the
# processes found before nor a child that spawn started was left, the
# script slept no more. Its own check came after the listing and found the
# same. A child notes its end before it exits, so only a listing shows it gone.
polls_stop() {
  local who n args sp='' gone='' kid=''
  while read -r _ who _ n args; do
    case $who in
      pgrep)
        if [[ -z $sp ]]; then sp=${args#-P } sp=${sp%% *}; fi
        if [[ $args == "-P $sp :" && $n == left=0 && -z $kid ]]; then gone=1; fi
        ;;
      child) if [[ $n == started ]]; then kid=1 gone=''; else kid=''; fi ;;
      sleep) [[ -z $gone ]] || return 1 ;;
    esac
  done < <(since_signal)
}

# polls_stop itself: a sleep while the ended child is left passes, one after
# it is gone fails.
printf '%s\n' '1 test - signal' '2 pgrep pre left=0 -P 100 : 200' '3 child - started' '4 child - ended' \
  '5 pgrep term left=1 -P 100 :' '6 sleep term 0.1' '7 pgrep term left=0 -P 100 :' >"$tmp/polls1"
cp "$tmp/polls1" "$tmp/polls2" && echo '8 sleep term 0.1' >>"$tmp/polls2"
FAKE_EVENTS=$tmp/polls1 check "polls_stop: a sleep while the ended child is left" polls_stop
FAKE_EVENTS=$tmp/polls2 check "polls_stop: a sleep after it is gone fails" not polls_stop

# prompt LIMIT [HANG]: from the test's signal to the script's exit, no two
# events in a row are LIMIT seconds apart, but for one that follows a kill or
# rm that hangs (HANG). Between them the script only forks short commands, so
# LIMIT is far above what it needs on a loaded host, while a wait on a timer
# that no fake records adds its whole length.
prompt() {
  local t who prev='' from='' n=0
  while read -r t who _; do
    case $who in
      test) n=$((n + 1)) ;;
      pgrep | sleep | runtime) ;;
      *) continue ;;
    esac
    if [[ -n $prev && ($from != runtime || -z ${2:-}) ]] && ((t - prev >= $1 * 100)); then
      return 1
    fi
    prev=$t from=$who
  done < <(since_signal)
  ((n == 2)) && [[ $from == test ]]
}

# cut_short: no kill or removal that hangs ran to its end.
cut_short() { ! grep -q ' runtime - [a-z]* ended$' "$FAKE_EVENTS"; }

# signal FAIL ATTEMPT LINE NAME [SIG RC]: SIG (TERM by default) while the step
# FAIL names runs stops that step: the script exits RC (143), the step ends
# on TERM and never writes the tag, and nothing is published. From SIG to its
# TERM the script lists its processes once, it stops polling once they are
# gone, and it cuts a removal that hangs short.
signal() {
  local fail=$1 attempt=$2 line=$3 name=$4 sig=${5:-TERM} want=${6:-143} pid
  start "$fail" "$attempt"
  wait_ready "$root" "$line" "$pid"
  note test - signal
  kill -"$sig" "$pid" 2>/dev/null || true
  wait_script "$pid" "$name"
  wait_child
  err=$(<"$tmp/out")
  check "$name: exit $want" rc_is "$want"
  check "$name: step ended on TERM" grep -q ' step - TERM$' "$FAKE_EVENTS"
  check "$name: one listing before the TERM" one_listing
  check "$name: no poll after nothing was left" polls_stop
  check "$name: no 10 s gap from the signal to the exit" prompt 10 "${FAKE_RM_HANG:-}"
  check "$name: step stopped" sleeper_gone
  reap_step
  check "$name: record unchanged" unchanged
  check "$name: tag unchanged" tagged one
  check "$name: failed log has $line" failed_log "$attempt" "$line"
  check "$name: tidy" tidy
  if [[ -z ${FAKE_RM_HANG:-} ]]; then
    check "$name: no container left" no_container
  else
    check "$name: hanging calls cut short" cut_short
    check "$name: names the container left" says 'could not remove dravoip-verify-nft-helper.'
    check "$name: no Killed notice" not_says 'Killed'
  fi
}
no_container() { [[ -z $(ls -A "$FAKE_NAMES" 2>/dev/null) ]]; }
# wait_child waits up to 5 s for a child that spawn started to end, as it can
# make the container after the script has ended.
wait_child() {
  local i
  grep -q ' child - started$' "$FAKE_EVENTS" || return 0
  for ((i = 0; i < 50; i++)); do
    ! grep -q ' child - ended$' "$FAKE_EVENTS" || return 0
    sleep 0.1
  done
}
# sleeper_gone [orphan]: the step, or the orphan, has ended.
sleeper_gone() { not_alive "$(cat "$FAKE_PIDFILE${1:+.$1}")"; }
# reap_step kills the step if it still runs, as a failed case can leave it;
# its sink then ends too.
reap_step() {
  local p a
  { read -r p <"$FAKE_PIDFILE"; } 2>/dev/null || return 0
  a=$(tr '\0' ' ' 2>/dev/null <"/proc/$p/cmdline") || return 0
  [[ $a == *"$tmp/runtime "* ]] || return 0
  kill -KILL "$p" 2>/dev/null || true
}
signal signal nine "build nine" "signal in build"
# A process of the build step's group that left the script's tree before
# the signal gets the first TERM too, not only the late KILL.
start signalorphan orphan
wait_ready "$root" "build orphan" "$pid"
note test - signal
kill -TERM "$pid" 2>/dev/null || true
wait_script "$pid" "orphan of the step"
err=$(<"$tmp/out")
check "orphan of the step: exit 143" rc_is 143
check "orphan of the step: ended on TERM" grep -q ' orphan - TERM$' "$FAKE_EVENTS"
check "orphan of the step: gone" sleeper_gone orphan
kill -KILL "$(cat "$FAKE_PIDFILE.orphan")" 2>/dev/null || true
reap_step
signal signalrun twelve "smoke twelve on twelve" "signal in smoke"
signal signalrun fifteen "smoke fifteen on fifteen" "interrupt in smoke" INT 130
signal signallate late "smoke late on late" "container made after its removal" INT 130
signal signalfork fork "smoke fork on fork" "container made by a child of the stopped run" INT 130
# A listing that fails cannot show the container is gone.
FAKE_PS_FAIL=1 signal signalrun psfail "smoke psfail on psfail" "listing fails after the removal" INT 130
check "listing fails after the removal: names the container" says 'could not remove dravoip-verify-nft-helper.'
# The build inputs check reads in a container of the smoke test's name, so
# the signal removes it too.
signal signalinputs thirtyone "smoke thirtyone on thirtyone" "signal in inputs check"
# A container removal that hangs is given up after its bound.
FAKE_RM_HANG=25 signal signalrun twentyone "smoke twentyone on twentyone" "removal hangs"
rm -rf "${FAKE_NAMES:?}"/*
# So are a kill and a removal that also ignore TERM.
FAKE_RM_HANG=25 FAKE_RM_DEAF=1 signal signalrun twentythree "smoke twentythree on twentythree" "kill and removal ignore TERM"
rm -rf "${FAKE_NAMES:?}"/*

# stubborn ATTEMPT NAME [SIG]: a build step that ignores TERM is killed after
# the script's grace period, or, on a second signal SIG sent once the script
# says it is stopping, killed without waiting it out. As in the signal cases
# the script lists its processes once before the TERM and stops polling once
# they are gone.
stubborn() {
  local attempt=$1 name=$2 second=${3:-} pid i step=
  start stubborn "$attempt"
  wait_ready "$root" "build $attempt" "$pid"
  { read -r step <"$FAKE_PIDFILE"; } 2>/dev/null || true
  note test - signal
  kill -TERM "$pid" 2>/dev/null || true
  if [[ -n $second ]]; then
    for ((i = 0; i < guard * 10; i++)); do
      grep -qF 'stopping the attempt' "$tmp/out" && break
      sleep 0.1
    done
    kill -"$second" "$pid" 2>/dev/null || true
  fi
  wait_script "$pid" "$name"
  err=$(<"$tmp/out")
  check "$name: exit 143" rc_is 143
  check "$name: one listing before the TERM" one_listing
  check "$name: step killed" killed "$step"
  if [[ -n $second ]]; then
    check "$name: KILL sent at the second signal" says 'signaled again; sending KILL now'
  else
    check "$name: KILL 5 s or more after the TERM" waited 500
    check "$name: no poll past the 10 s grace" grace_kept
  fi
  check "$name: no poll after nothing was left" polls_stop
  check "$name: no 10 s gap from the signal to the exit" prompt 10
  reap_step
  check "$name: record unchanged" unchanged
  check "$name: tag unchanged" tagged one
  check "$name: failed log has the build" failed_log "$attempt" "build $attempt"
  check "$name: tidy" tidy
}
# killed PID: PID has been sent KILL or is gone.
killed() { [[ -n $1 ]] && sent "$1" $((1 << 8)); }
# waited CS: the script sent KILL CS centiseconds or more after its TERM:
# its last event before the TERM and its last before the KILL, which it waits
# for, are that far apart. Its grace keeps them 9 s apart or more.
waited() {
  local t who ph first='' last=''
  while read -r t who ph _; do
    case $who:$ph in
      pgrep:pre | sleep:pre | runtime:pre) first=$t ;;
      *:term) last=$t ;;
    esac
  done < <(since_signal)
  [[ -n $first && -n $last ]] && ((last - first >= $1))
}
# grace_kept: the script counts its 10 s grace by its own clock, which it
# reads after each poll, from before its first listing after the TERM. So no
# poll of the grace starts after one that ended 11 s or more after that
# listing: at most one of them ends that late.
grace_kept() {
  local t who ph x='' late=0
  while read -r t who ph _; do
    case $who:$ph in
      pgrep:term) x=${x:-$t} ;;
      sleep:term) if [[ -n $x ]] && ((t - x >= 1100)); then late=$((late + 1)); fi ;;
    esac
  done < <(since_signal)
  [[ -n $x ]] && ((late < 2))
}
stubborn thirteen "TERM ignored"
stubborn twenty "second TERM" TERM

# stderr_gone FAIL ATTEMPT NAME: the script's stderr is a fifo whose reader
# stops after two lines; TERM during the step FAIL names still stops the
# step, exits 143 and marks the log failed.
stderr_gone() {
  local fail=$1 attempt=$2 name=$3 dir=$tmp/$2 reader pid
  copy "$dir"
  rm -f "$FAKE_PIDFILE" "$FAKE_PIDFILE".* "$FAKE_EVENTS" "$tmp/fifo"
  mkfifo "$tmp/fifo"
  head -n 2 <"$tmp/fifo" >/dev/null &
  reader=$!
  set -m
  FAKE_ATTEMPT=$attempt FAKE_FAIL=$fail CONTAINER_RUNTIME=$tmp/runtime \
    "$dir/hack/build-images.sh" nft-helper >/dev/null 2>"$tmp/fifo" &
  pid=$!
  set +m
  wait_ready "$dir" "build $attempt" "$pid"
  wait "$reader"
  kill -TERM "$pid" 2>/dev/null || true
  wait_script "$pid" "$name"
  err=
  check "$name: exit 143" rc_is 143
  check "$name: step stopped" sleeper_gone
  reap_step
  check "$name: log marked failed" test -n "$(find "$dir/_output/images" -name 'nft-helper.*.failed.log')"
  check "$name: no container left" no_container
}

# tee_group FAIL ATTEMPT NAME: "build-images.sh 2>&1 | tee" runs in its own
# process group, which gets INT, as on Ctrl-C, during the step FAIL names.
# tee goes first; the script still exits 130 and marks the log failed.
tee_group() {
  local fail=$1 attempt=$2 name=$3 dir=$tmp/$2 pid
  copy "$dir"
  rm -f "$FAKE_PIDFILE" "$FAKE_PIDFILE".* "$FAKE_EVENTS" "$tmp/teerc"
  cat >"$tmp/tee.sh" <<EOF
#!/usr/bin/env bash
set -o pipefail
trap true INT
"$dir/hack/build-images.sh" nft-helper 2>&1 | tee "$tmp/tee.log" >/dev/null
echo "\${PIPESTATUS[0]}" >"$tmp/teerc"
EOF
  chmod +x "$tmp/tee.sh"
  set -m
  FAKE_ATTEMPT=$attempt FAKE_FAIL=$fail CONTAINER_RUNTIME=$tmp/runtime \
    env --default-signal=INT "$tmp/tee.sh" &
  pid=$!
  set +m
  wait_ready "$dir" "build $attempt" "$pid"
  kill -INT -- "-$pid" 2>/dev/null || true
  wait_script "$pid" "$name"
  rc=$(cat "$tmp/teerc" 2>/dev/null) || rc=none
  err=$(cat "$tmp/tee.log" 2>/dev/null) || err=
  check "$name: exit 130" rc_is 130
  check "$name: step stopped" sleeper_gone
  reap_step
  check "$name: log marked failed" test -n "$(find "$dir/_output/images" -name 'nft-helper.*.failed.log')"
  check "$name: no container left" no_container
}
stderr_gone signal stderrgone "stderr reader gone"
tee_group signal teegroup "Ctrl-C on a pipe to tee"
stderr_gone signalrun stderrgonesmoke "stderr reader gone in smoke"
tee_group signalrun teegroupsmoke "Ctrl-C on a pipe to tee in smoke"

run ten ''
check "pass again: exit 0" rc_is 0
check "pass again: published" published ten
check "pass again: tagged" tagged ten
check "pass again: no failure reported" no_failed
check "pass again: earlier logs kept" count 'nft-helper.*.log' 23
check "pass again: failed logs kept" count 'nft-helper.*.failed.log' 21
check "pass again: tidy" tidy

# TERM sent again and again until the script ends, for at most the hang
# guard, still kills a build step that ignores TERM. bash 5.2 can run the trap
# while it parses a $( and then fail to parse it, but only in some attempts,
# so they repeat until bash says so or a check fails, at most 40 times. After
# the counts above, as each attempt adds a failed log.
for ((i = 0; i < 40; i++)); do
  was=$fails
  start stubborn "repeat$i"
  wait_ready "$root" "build repeat$i" "$pid"
  step=
  { read -r step <"$FAKE_PIDFILE"; } 2>/dev/null || true
  end=$((SECONDS + guard))
  while ((SECONDS < end)) && read -r st 2>/dev/null <"/proc/$pid/stat"; do
    st=${st##*) }
    [[ $st != Z* ]] || break
    kill -TERM "$pid" 2>/dev/null || break
  done
  wait_script "$pid" "TERM repeated"
  err=$(<"$tmp/out")
  check "TERM repeated: exit 143" rc_is 143
  check "TERM repeated: step killed" killed "$step"
  reap_step
  check "TERM repeated: failed log has the build" failed_log "repeat$i" "build repeat$i"
  check "TERM repeated: tidy" tidy
  if says 'unexpected EOF' || ((fails > was)); then break; fi
done

# Another worktree builds the same image while this attempt's smoke test
# runs; each record keeps the image its own attempt built and tested. The
# slow attempt's smoke test waits for the other attempt to finish.
copy "$tmp/other"
FAKE_SMOKE_GATE=$tmp/gate FAKE_ATTEMPT=slow FAKE_FAIL='' CONTAINER_RUNTIME=$tmp/runtime \
  "$root/hack/build-images.sh" nft-helper >"$tmp/out" 2>&1 &
slow=$!
for ((i = 0; i < 600; i++)); do
  [[ -e $tmp/gate.waiting ]] && break
  sleep 0.1
done
rc=0
FAKE_ATTEMPT=quick FAKE_FAIL='' CONTAINER_RUNTIME=$tmp/runtime \
  "$tmp/other/hack/build-images.sh" nft-helper >"$tmp/other.out" 2>&1 || rc=$?
check "race: other attempt passes" rc_is 0
check "race: other record" published quick "$tmp/other/_output/images"
: >"$tmp/gate"
rc=0
wait "$slow" || rc=$?
err=$(<"$tmp/out")
check "race: slow attempt passes" rc_is 0
check "race: slow record keeps its image" published slow
check "race: tag names the last image tagged" tagged slow

# Every image must upgrade from the snapshot and fail on a held-back package.
copy "$tmp/noupgrade"
sed -i "/ 0 not upgraded/d" "$tmp/noupgrade/images/sipp/Containerfile"
run noupgrade '' "$tmp/noupgrade"
check "no upgrade check: exit 1" rc_is 1
check "no upgrade check: names it" says 'images/sipp/Containerfile: no upgrade from the snapshot'
# A commented-out check does not count.
copy "$tmp/commentedupgrade"
sed -i "s/^ && { grep -q ' 0 not upgraded/# &/" "$tmp/commentedupgrade/images/sipp/Containerfile"
run commentedupgrade '' "$tmp/commentedupgrade"
check "commented-out upgrade check: exit 1" rc_is 1
check "commented-out upgrade check: names it" says 'images/sipp/Containerfile: no upgrade from the snapshot'

# The labels an image must have do not depend on its Containerfile: one
# without its apt-snapshot.debian LABEL line still fails without the label.
copy "$tmp/nolabelfile"
sed -i '/dra-voip.apt-snapshot.debian=/d' "$tmp/nolabelfile/images/nft-helper/Containerfile"
run sixteen nolabel "$tmp/nolabelfile"
check "label line removed: exit 1" rc_is 1
check "label line removed: names it" says 'label dra-voip.apt-snapshot.debian is empty'

# sbom.sha256 is required apart from the build inputs check, which compares
# it with sbom.txt: without that check the label must still be there.
copy "$tmp/nosbom"
printf '#!/bin/sh\n' >"$tmp/nosbom/hack/build-inputs_test.sh"
run nineteen nosbom "$tmp/nosbom"
check "sbom label missing: exit 1" rc_is 1
check "sbom label missing: names it" says 'label dra-voip.sbom.sha256 is empty'
check "sbom label missing: no record" test ! -e "$tmp/nosbom/_output/images/nft-helper.json"

# A label of control characters and spaces only counts as empty.
copy "$tmp/ctrllabel"
run ctrllabel ctrllabel "$tmp/ctrllabel"
check "label only control characters: exit 1" rc_is 1
check "label only control characters: names it" says 'label dra-voip.apt-snapshot.debian is empty'
check "label only control characters: no record" test ! -e "$tmp/ctrllabel/_output/images/nft-helper.json"

# A failure or a signal right after the record is published leaves the
# record and its log as they are, and says the record was published.
afterpub() { # FAIL ATTEMPT RC NAME
  copy "$tmp/$1"
  run "$2" "$1" "$tmp/$1"
  check "$4: exit $3" rc_is "$3"
  check "$4: record published" published "$2" "$tmp/$1/_output/images"
  check "$4: says published" says 'nft-helper.json was published with log'
  check "$4: does not say not replaced" not_says 'not replaced'
  check "$4: no failed log" test -z "$(find "$tmp/$1/_output/images" -name '*.failed.log')"
}
afterpub afterpub seventeen 1 "fails after publishing"
afterpub sigpub eighteen 143 "signal after publishing"

# A stop after the record's rename and before the attempt is cleared, here a
# failing write of the "built" line, still counts as published. BASH_ENV
# gives the script an echo that fails on that line.
cat >"$tmp/builtecho.bash" <<'EOF'
echo() {
  if [[ ${1-} == built\ * ]]; then return 1; fi
  builtin echo "$@"
}
EOF
copy "$tmp/builtecho"
BASH_ENV=$tmp/builtecho.bash run twentyseven '' "$tmp/builtecho"
check "fails after the rename: exit 1" rc_is 1
check "fails after the rename: record published" published twentyseven "$tmp/builtecho/_output/images"
check "fails after the rename: says published" says 'nft-helper.json was published with log'
check "fails after the rename: no failed log" test -z "$(find "$tmp/builtecho/_output/images" -name '*.failed.log')"

# A record that cannot be read after the rename leaves the state unknown:
# nothing is renamed or removed.
copy "$tmp/pubunread"
run twentytwo pubunread "$tmp/pubunread"
unread_out=$tmp/pubunread/_output/images
check "record unreadable: exit 1" rc_is 1
check "record unreadable: says unknown" says 'so whether it was replaced is unknown'
check "record unreadable: log kept" test -n "$(find "$unread_out" -name 'nft-helper.*.log' ! -name '*.failed.log')"
check "record unreadable: no failed log" test -z "$(find "$unread_out" -name '*.failed.log')"
chmod 644 "$unread_out/nft-helper.json"

# oldrecord FAIL ATTEMPT RC NAME BREAK: with an earlier record that BREAK
# (unreadable or dir) makes unusable, an attempt failing in FAIL before
# publishing still marks its log failed, says the record was not replaced,
# and leaves no unpublished record behind.
# empty_or_file PATH: PATH is not a directory, or an empty one.
empty_or_file() { [[ ! -d $1 || -z $(ls -A "$1") ]]; }
oldrecord() {
  local fail=$1 attempt=$2 want=$3 name=$4 brk=$5 dir=$tmp/old-$2 o
  copy "$dir"
  o=$dir/_output/images
  mkdir -p "$o"
  case $brk in
    unreadable) echo '{}' >"$o/nft-helper.json" && chmod 000 "$o/nft-helper.json" ;;
    dir) mkdir "$o/nft-helper.json" ;;
  esac
  run "$attempt" "$fail" "$dir"
  check "$name: exit $want" rc_is "$want"
  check "$name: says not replaced" says '.failed.log; nft-helper.json not replaced'
  check "$name: log marked failed" test -n "$(find "$o" -name 'nft-helper.*.failed.log')"
  check "$name: no unpublished record" test -z "$(find "$o" -name 'nft-helper.*.json')"
  check "$name: record left as it was" empty_or_file "$o/nft-helper.json"
  chmod 755 "$o/nft-helper.json" 2>/dev/null || true
}
oldrecord run twentyfour 44 "old record unreadable, smoke fails" unreadable
oldrecord tag twentyfive 46 "old record unreadable, tag fails" unreadable

# INT, as from Ctrl-C to the process group, while the exit trap of a failed
# attempt waits for the image inspect: the trap still marks the log failed,
# removes the unpublished record and keeps the failure's exit status.
copy "$tmp/trapint"
rm -f "$FAKE_MARKER"
set -m
FAKE_ATTEMPT=twentyeight FAKE_FAIL=taghang CONTAINER_RUNTIME=$tmp/runtime \
  env --default-signal=INT "$tmp/trapint/hack/build-images.sh" nft-helper >"$tmp/out" 2>&1 &
pid=$!
set +m
for ((i = 0; i < guard * 10; i++)); do
  [[ -e $FAKE_MARKER ]] && break
  sleep 0.1
done
kill -INT -- "-$pid" 2>/dev/null || true
wait_script "$pid" "INT in the exit trap"
err=$(<"$tmp/out")
trapint_out=$tmp/trapint/_output/images
check "INT in the exit trap: exit 46" rc_is 46
check "INT in the exit trap: log marked failed" test -n "$(find "$trapint_out" -name 'nft-helper.*.failed.log')"
check "INT in the exit trap: no unpublished record" test -z "$(find "$trapint_out" -name 'nft-helper.*.json')"
check "INT in the exit trap: says not replaced" says '.failed.log; nft-helper.json not replaced'
oldrecord '' twentysix 1 "old record is a directory" dir

# A label holding a quote, a backslash and a tab still gives valid JSON with
# the same value.
copy "$tmp/odd"
run odd odd "$tmp/odd"
odd_version() {
  [[ $(python3 -I -c 'import json, sys; print(json.load(sys.stdin)["upstream"]["version"], end="")' \
    <"$tmp/odd/_output/images/nft-helper.json" 2>/dev/null) == $'2.18 "a" \\b\tc' ]]
}
check "odd label: exit 0" rc_is 0
check "odd label: record parses with the value" odd_version

# A label that is not valid UTF-8 fails the attempt instead of giving a
# record that Python's json module refuses.
copy "$tmp/badutf8"
run badutf8 badutf8 "$tmp/badutf8"
check "label not UTF-8: exit 1" rc_is 1
check "label not UTF-8: says so" says 'is not valid UTF-8'
check "label not UTF-8: no record" test ! -e "$tmp/badutf8/_output/images/nft-helper.json"
copy "$tmp/badutf8high"
run badutf8high badutf8high "$tmp/badutf8high"
check "label above U+10FFFF: exit 1" rc_is 1
check "label above U+10FFFF: no record" test ! -e "$tmp/badutf8high/_output/images/nft-helper.json"

# The temp root is not one where scripts cannot run, as on a noexec
# /dev/shm. unshare mounts one for this check alone; without user namespaces
# the check is skipped.
noexec_root() {
  local d=$tmp/noexec got
  mkdir "$d"
  # shellcheck disable=SC2016 # expanded by the inner bash
  got=$(BUILD_IMAGES_TEST_SHM=$d BUILD_IMAGES_TEST_TMP=print unshare -rm bash -c \
    'mount -t tmpfs -o noexec tmpfs "$1" && "$2"' _ "$d" "$hack/build-images_test.sh")
  [[ -n $got && $got != "$d"/* ]]
}
if unshare -rm true 2>/dev/null; then
  check "temp root: noexec tmpfs not used" noexec_root
else
  echo "SKIP temp root: no user namespace for a noexec mount"
fi

# The Go images' commands compile with go.mod's toolchain, and the images have
# bases pinned by digest and name the repository, which GHCR links a pushed
# package to.
toolchain=$(sed -n 's/^toolchain go//p' "$hack/../go.mod")
check "go commands: golang is go.mod's toolchain $toolchain" \
  grep -qE "^ARG GO_IMAGE=docker.io/library/golang:$toolchain@sha256:[0-9a-f]{64}\$" "$hack/../cmd/Containerfile"
for f in "$hack"/../images/{dra-voip-node,voip-controller,voip-relay,voip-kamailio-executor}/Containerfile; do
  name=$(basename "$(dirname "$f")")
  check "$name: base pinned by digest" grep -qE '^ARG BASE=[^@]+@sha256:[0-9a-f]{64}$' "$f"
  check "$name: its own sbom.txt" grep -qxF "COPY $name.sbom.txt /usr/share/dra-voip/build-inputs/sbom.txt" "$f"
  check "$name: its own command" grep -qxF "COPY $name /usr/local/bin/$name" "$f"
  check "$name: source label" grep -qF 'org.opencontainers.image.source="https://github.com/thc1006/dra-voip"' "$f"
done

# The RUN step of cmd/Containerfile, with its /src and /out under DIR and a go
# whose version -m prints the command's name.
compile_step() { # DIR NAME...
  local step
  step=$(sed -n '/^RUN /,/[^\\]$/p' "$hack/../cmd/Containerfile" | sed "1s/^RUN //; s|/src/|$1/|g; s|/out|$1/out|g")
  mkdir -p "$1/bin" "$1/out"
  cat >"$1/bin/go" <<'FAKE'
#!/bin/sh
[ "$1" = build ] || echo "$3"
FAKE
  chmod +x "$1/bin/go"
  rc=0
  JOBS=1 NAMES=${*:2} PATH=$1/bin:$PATH sh -c "$step" >"$tmp/out" 2>&1 || rc=$?
  err=$(<"$tmp/out")
}
for name in one two; do
  mkdir -p "$tmp/step/images/$name"
  echo "ARG SBOM_SHA256=$(echo "$name" | sha256sum | cut -d' ' -f1)" >"$tmp/step/images/$name/Containerfile"
done
compile_step "$tmp/step" one two
check "compile step: exit 0" rc_is 0
check "compile step: an sbom.txt each" test "$(cat "$tmp/step/out"/{one,two}.sbom.txt)" == $'one\ntwo'
echo "ARG SBOM_SHA256=bad" >"$tmp/step/images/one/Containerfile"
compile_step "$tmp/step" one two
check "compile step, wrong pin of the first: exit 1" rc_is 1
check "compile step, wrong pin of the first: names it" says "one.sbom.txt has sha256"

# A Go image builds from an export of HEAD with vendored modules, without a
# network, and is tagged with the commit; uncommitted changes stop it.
copy "$tmp/go"
cat >"$tmp/bin/go" <<'FAKE'
#!/usr/bin/env bash
[[ $* == 'mod vendor' ]] || exit 97
mkdir vendor && echo "# vendored" >vendor/modules.txt
FAKE
chmod +x "$tmp/bin/go"
git -C "$tmp/go" init -q
git -C "$tmp/go" add .
git -C "$tmp/go" -c user.name=t -c user.email=t@example.com commit -q -m t
commit=$(git -C "$tmp/go" rev-parse HEAD)
go_run() { # "NAME..." ATTEMPT [FAIL [LABELED COMMIT]]
  rc=0
  rm -f "$FAKE_STORE.compile"
  # shellcheck disable=SC2086 # several names
  FAKE_ATTEMPT=$2 FAKE_FAIL=${3:-} FAKE_COMMIT=${4:-$commit} CONTAINER_RUNTIME=${runtime:-$tmp/runtime} PATH=$tmp/bin:$PATH \
    env -u DOCKER_BUILDKIT "$tmp/go/hack/build-images.sh" $1 >"$tmp/out" 2>&1 || rc=$?
  err=$(<"$tmp/out")
}
go_run voip-relay goone
check "go image: exit 0" rc_is 0
check "go image: tagged with the commit" \
  grep -qF "\"image\": \"localhost/dra-voip/voip-relay:${commit:0:12}\"" "$tmp/go/_output/images/voip-relay.json"
check "go image: no network" grep -qF -- '--network none' "$FAKE_STORE.build"
check "go image: no layer cache" grep -qF -- '--no-cache' "$FAKE_STORE.build"
check "go image: built from the commit" grep -qF -- "--build-arg COMMIT=$commit" "$FAKE_STORE.build"
check "go image: compiled from the vendored export" grep -qxF 'vendored context' "$FAKE_STORE.compile"
check "go image: compiled without a network or a layer cache" \
  grep -qF -- '--no-cache --network none --build-arg NAMES=voip-relay --output' "$FAKE_STORE.compile"
check "go image: compiled with BuildKit" grep -qxF 'buildkit 1' "$FAKE_STORE.compile"
check "go image: no image of a step kept" test "$(cat "$FAKE_STORE.compile" "$FAKE_STORE.build" | grep -c -- '--layers=false')" -eq 2
check "go image: built from the compiled command" grep -qxF 'compiled context' "$FAKE_STORE.build"
check "go image: log starts with the compile's" test "$(head -n 1 "$tmp/go/_output/images"/voip-relay.*.log)" == "compile goone"
check "go image: version is the commit" grep -qF -- "--build-arg VERSION=${commit:0:12} " "$FAKE_STORE.build"
check "go image: dated with the commit" \
  grep -qF -- "--timestamp $(git -C "$tmp/go" log -1 --format=%ct) " "$FAKE_STORE.build"
check "go image: export removed" test -z "$(find "$tmp/go/_output/images" -name 'src.*')"
git -C "$tmp/go" tag v1.2.3-rc.0
go_run dra-voip-node gorc
check "go image of a candidate: exit 0" rc_is 0
check "go image of a candidate: version is the commit" grep -qF -- "--build-arg VERSION=${commit:0:12} " "$FAKE_STORE.build"
git -C "$tmp/go" tag v1.2.3
go_run dra-voip-node gotag
check "go image of a release: exit 0" rc_is 0
check "go image of a release: version is the tag" grep -qF -- '--build-arg VERSION=v1.2.3 ' "$FAKE_STORE.build"
check "go image of a release: tagged with the commit" \
  grep -qF "\"image\": \"localhost/dra-voip/dra-voip-node:${commit:0:12}\"" "$tmp/go/_output/images/dra-voip-node.json"
# In name order v1.10.0 is neither the first nor the last of the three.
git -C "$tmp/go" tag v1.1.0
git -C "$tmp/go" tag v1.10.0
go_run dra-voip-node gothree
check "go image of three releases: exit 0" rc_is 0
check "go image of three releases: version is the highest tag" grep -qF -- '--build-arg VERSION=v1.10.0 ' "$FAKE_STORE.build"
RELEASE_TAG=v1.2.3 go_run dra-voip-node golower
check "go image of a lower release tag: exit 0" rc_is 0
check "go image of a lower release tag: version is that tag" grep -qF -- '--build-arg VERSION=v1.2.3 ' "$FAKE_STORE.build"
RELEASE_TAG=v1.2.4 go_run dra-voip-node gonotag
check "go image of a tag not of HEAD: exit 1" rc_is 1
check "go image of a tag not of HEAD: says so" grep -qxF 'RELEASE_TAG v1.2.4 is not a tag of HEAD' "$tmp/out"
git -C "$tmp/go" -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m later
later=$(git -C "$tmp/go" rev-parse HEAD)
go_run dra-voip-node golater '' "$later"
check "go image after a release: exit 0" rc_is 0
check "go image after a release: version is the commit" grep -qF -- "--build-arg VERSION=${later:0:12} " "$FAKE_STORE.build"
git -C "$tmp/go" reset -q --hard "$commit"
git -C "$tmp/go" tag -d v1.10.0 v1.1.0 v1.2.3 v1.2.3-rc.0 >/dev/null
cp "$tmp/runtime" "$tmp/bin/docker"
runtime=docker go_run voip-relay godocker
check "go image on docker: exit 0" rc_is 0
check "go image on docker: no --timestamp" not grep -qF -- --timestamp "$FAKE_STORE.build"
check "go image on docker: no --layers" not grep -qF -- --layers "$FAKE_STORE.compile" "$FAKE_STORE.build"
go_run "voip-relay voip-controller" goboth
check "two go images: exit 0" rc_is 0
check "two go images: one compile of both" test "$(grep -c -- '--output' "$FAKE_STORE.compile")" -eq 1 -a \
  "$(grep -cF -- '--build-arg NAMES=voip-relay voip-controller --output' "$FAKE_STORE.compile")" -eq 1
check "two go images: a record each" test \
  "$(cat "$tmp/go/_output/images"/voip-{relay,controller}.json | grep -cF '"imageID": "goboth"')" -eq 2
go_run voip-relay goone
go_run voip-relay gobad compile
check "go image, failed compile: exit 1" rc_is 1
check "go image, failed compile: names the log" says "failed, log in $tmp/go/_output/images/src."
check "go image, failed compile: record kept" \
  grep -qF '"imageID": "goone"' "$tmp/go/_output/images/voip-relay.json"
rm -r "$tmp/go/_output/images"/src.*
go_run voip-controller ctlone
check "go controller: exit 0" rc_is 0
check "go controller: smoke read -witness-source" grep -qF -- -witness-source "$tmp/go/_output/images"/voip-controller.*.log
go_run voip-controller ctltwo nowitness
check "go controller, no -witness-source: exit 1" rc_is 1
check "go controller, no -witness-source: record kept" \
  grep -qF '"imageID": "ctlone"' "$tmp/go/_output/images/voip-controller.json"
go_run voip-kamailio-executor exone
check "go executor: exit 0" rc_is 0
check "go executor: smoke read -control-term" grep -qF -- -control-term "$tmp/go/_output/images"/voip-kamailio-executor.*.log
go_run voip-kamailio-executor extwo noterm
check "go executor, no -control-term: exit 1" rc_is 1
# A layer cache can keep the label of the commit that first built the image.
go_run voip-relay gostale '' 0123456789abcdef0123456789abcdef01234567
check "go image, label of another commit: exit 1" rc_is 1
check "go image, label of another commit: says so" says "upstream.commit is not $commit"
check "go image, label of another commit: record kept" \
  grep -qF '"imageID": "goone"' "$tmp/go/_output/images/voip-relay.json"
echo changed >>"$tmp/go/images/voip-relay/Containerfile"
go_run voip-relay gotwo
check "go image, uncommitted change: exit 1" rc_is 1
check "go image, uncommitted change: says so" says 'commit or stash the changes first'
check "go image, uncommitted change: record kept" \
  grep -qF '"imageID": "goone"' "$tmp/go/_output/images/voip-relay.json"

# pjsua requires the labels of its main, and its record carries them.
copy "$tmp/pjsua"
printf '#!/bin/sh\n' >"$tmp/pjsua/hack/build-inputs_test.sh"
pjsua_run() { # ATTEMPT [UNSET LABEL [NAME]]
  rc=0
  FAKE_ATTEMPT=$1 FAKE_FAIL=pjsua FAKE_UNSET=${2:-} CONTAINER_RUNTIME=$tmp/runtime PATH=$tmp/bin:$PATH \
    "$tmp/pjsua/hack/build-images.sh" "${3:-pjsua}" >"$tmp/out" 2>&1 || rc=$?
  err=$(<"$tmp/out")
}
pjsua_run pjone
check "pjsua: exit 0" rc_is 0
check "pjsua: links no OpenSSL" grep -qF '&& ! grep libssl /tmp/ldd &&' "$FAKE_STORE.smoke"
check "pjsua: record names main" grep -qxF '  "main": "dra-voip.pjsua.main",' "$tmp/pjsua/_output/images/pjsua.json"
check "pjsua: record names its hash" \
  grep -qxF '  "mainSHA256": "dra-voip.pjsua.main.sha256",' "$tmp/pjsua/_output/images/pjsua.json"
for key in pjsua.main pjsua.main.sha256; do
  pjsua_run pjtwo "dra-voip.$key"
  check "pjsua without $key: exit 1" rc_is 1
  check "pjsua without $key: names it" says "label dra-voip.$key is empty"
done
# pjsua-dtls builds pjsua's Containerfile with DTLS=1.
FAKE_COMMIT=24abb0677caced2713848078e24611a7ce6d1692 pjsua_run pjdtls "" pjsua-dtls
check "pjsua-dtls: exit 0" rc_is 0
check "pjsua-dtls: links OpenSSL" grep -qE '&& +grep libssl /tmp/ldd &&' "$FAKE_STORE.smoke"
check "pjsua-dtls: pjsua's Containerfile" \
  grep -qF -- "-f $tmp/pjsua/images/pjsua/Containerfile $tmp/pjsua/images/pjsua" "$FAKE_STORE.build"
check "pjsua-dtls: its arguments" grep -qE -- '--build-arg DTLS=1 --build-arg SBOM_SHA256=[0-9a-f]{64}' "$FAKE_STORE.build"

# The variant rtpengine-26.3 builds RTPengine's Containerfile with its tag and
# the commit that tag names, which the image's label must carry.
pin=b21a9d5f7d9b85fec3a7f258c01a69d1bd82c588
variant_run() { # ATTEMPT [LABELED COMMIT [FAKE_FAIL]]
  rc=0
  FAKE_ATTEMPT=$1 FAKE_FAIL=${3:-} FAKE_COMMIT=${2:-$pin} CONTAINER_RUNTIME=$tmp/runtime PATH=$tmp/bin:$PATH \
    "$root/hack/build-images.sh" rtpengine-26.3 >"$tmp/out" 2>&1 || rc=$?
  err=$(<"$tmp/out")
}
variant_run vone
check "variant: exit 0" rc_is 0
check "variant: tagged with its upstream tag" \
  grep -qF '"image": "localhost/dra-voip/rtpengine-26.3:mr26.3.1.8"' "$out/rtpengine-26.3.json"
check "variant: RTPengine's Containerfile" \
  grep -qF -- "-f $root/images/rtpengine/Containerfile $root/images/rtpengine" "$FAKE_STORE.build"
check "variant: its tag" grep -qF -- '--build-arg RTPENGINE_VERSION=mr26.3.1.8' "$FAKE_STORE.build"
check "variant: its commit" grep -qF -- "--build-arg RTPENGINE_COMMIT=$pin" "$FAKE_STORE.build"
check "variant: build inputs checked" grep -qF "inputs vone in dravoip-verify-" "$out"/rtpengine-26.3.*.log
check "variant: RTPengine's smoke test" grep -qF 'rtpengine --version' "$FAKE_STORE.smoke"
variant_run vstale 0123456789abcdef0123456789abcdef01234567
check "variant, label of another commit: exit 1" rc_is 1
check "variant, label of another commit: says so" says "upstream.commit is not $pin"
check "variant, label of another commit: record kept" grep -qF '"imageID": "vone"' "$out/rtpengine-26.3.json"
variant_run vnover "$pin" noversion
check "variant without upstream.version: exit 1" rc_is 1
check "variant without upstream.version: names it" says 'label dra-voip.upstream.version is empty'

if ((fails)); then
  echo "build-images_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "build-images_test: $passes checks passed"
