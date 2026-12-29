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

# Usage: hack/build-images.sh [pjsua|pjsua-dtls|rtpengine|rtpengine-26.3|nft-helper|sipp|all|dra-voip-node|voip-controller|voip-relay|voip-kamailio-executor]...
#
# Builds the images from images/<name>/ one at a time and smoke-tests each
# in a dravoip-verify-<attempt> container; pjsua, pjsua-dtls, rtpengine,
# rtpengine-26.3 and nft-helper must also pass hack/build-inputs_test.sh. Only an image that
# passes gets the tag localhost/dra-voip/<name>:<tag>. Each attempt logs to
# its own file, _output/images/<name>.<UTC time>.<random>, renamed with .log
# when the attempt passes and .failed.log when it fails. Only a passing
# attempt replaces _output/images/<name>.json, which holds the build inputs
# and in buildLog the name of the attempt's log in _output/images.
# all is the G0 images. The Go images build from an export of HEAD with its
# modules vendored, without a network, and are tagged with HEAD's commit;
# their label dra-voip.upstream.version is HEAD's highest tag vX.Y.Z, or
# the commit when it has none. cmd/Containerfile compiles the commands of
# all the Go images asked for in one build, whose log starts each image's;
# if it fails, no image is built.
# podman dates the Go images and their files with HEAD's commit, so building
# a commit again with the same podman and tags gives the same image IDs.
# rtpengine-26.3 is RTPengine mr26.3.1.8, built from images/rtpengine, and
# pjsua-dtls is pjsua linked with OpenSSL, for DTLS-SRTP.
# CONTAINER_RUNTIME selects podman (default) or docker; CI runs both.
# RELEASE_TAG, a tag of HEAD, is the Go images' version instead of HEAD's
# highest tag; release.yml sets it to the tag it releases.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
runtime=${CONTAINER_RUNTIME:-podman}
out=$root/_output/images
all=(pjsua rtpengine nft-helper sipp)
declare -A tags=([pjsua]=2.18-35-g24abb067 [pjsua-dtls]=2.18-35-g24abb067 [rtpengine]=mr26.0.1.33 [rtpengine-26.3]=mr26.3.1.8 [nft-helper]=0.1 [sipp]=v3.8.1)
# A variant is built from another image's Containerfile: the image, the
# commit its tag must name, which the build checks, and its build arguments.
declare -A variants=(
  [rtpengine-26.3]="rtpengine b21a9d5f7d9b85fec3a7f258c01a69d1bd82c588
    RTPENGINE_VERSION=mr26.3.1.8 RTPENGINE_COMMIT=b21a9d5f7d9b85fec3a7f258c01a69d1bd82c588"
  [pjsua-dtls]="pjsua 24abb0677caced2713848078e24611a7ce6d1692
    DTLS=1 SBOM_SHA256=9d154939c06a20067d0feb0684ec42223658af33d77fd725fcd5a52d3ec5fc54"
)
go_images=(dra-voip-node voip-controller voip-relay voip-kamailio-executor)
limits=(--memory=16g --memory-swap=16g)
go_args=(--no-cache --network none)
# podman would keep an untagged image of every step, which --no-cache never
# reads; docker build has no --layers.
[[ $runtime == docker ]] || go_args=(--layers=false "${go_args[@]}")

# apt_sources FILE prints the RUN step that writes the apt sources and retry
# setting, with its line continuations removed.
apt_sources() {
  sed -n '\|^RUN rm /etc/apt/sources.list.d/debian.sources|,\|> /etc/apt/apt.conf.d/80retries|p' "$1" |
    sed 's/ *\\$//'
}

# The line of every Containerfile that fails the build when the upgrade from
# the snapshot leaves a package not upgraded.
upgrade_check=" && { grep -q ' 0 not upgraded\.\$' /tmp/upgrade || { echo 'apt-get upgrade left packages not upgraded' >&2; false; }; } \\"

# The images must share one base, both apt snapshots and the apt source text,
# and each must have the upgrade check.
check_shared_inputs() {
  local name file ref='' got sources
  for name in "${all[@]}"; do
    file=$root/images/$name/Containerfile
    sources=$(apt_sources "$file")
    if [[ $sources != *'> /etc/apt/apt.conf.d/80retries' ]]; then
      echo "$file: no apt sources step ending in apt.conf.d/80retries" >&2
      exit 1
    fi
    if ! grep -qxF "$upgrade_check" "$file"; then
      echo "$file: no upgrade from the snapshot that fails on a held-back package" >&2
      exit 1
    fi
    got=$(grep -E '^ARG (BASE|DEBIAN_SNAPSHOT|SECURITY_SNAPSHOT)=' "$file")
    got+=$'\n'$sources
    if [[ -z $ref ]]; then
      ref=$got
    elif [[ $got != "$ref" ]]; then
      echo "$file: base, apt snapshot or apt sources differ from images/${all[0]}" >&2
      diff <(echo "$ref") <(echo "$got") >&2 || true
      exit 1
    fi
  done
}

# verify NAME ID CTR smoke-tests image ID, built for NAME, without a network
# in container CTR, and then checks the build inputs of pjsua, pjsua-dtls,
# rtpengine, rtpengine-26.3 and nft-helper in containers of the same name,
# one at a time. CTR is unique to the attempt, so trees that test the same image at
# once do not collide.
verify() {
  local cmd out ssl='!'
  # shellcheck disable=SC2016 # expanded by the container's shell
  case $1 in
    pjsua | pjsua-dtls)
      # Only pjsua-dtls links OpenSSL.
      [[ $1 != pjsua-dtls ]] || ssl=
      cmd=(sh -c 'ldd /usr/local/bin/pjsua > /tmp/ldd && ! grep "not found" /tmp/ldd && '"$ssl"' grep libssl /tmp/ldd && test -x /usr/local/bin/pjsua-wrapper && test "$(id -u)" = 10001')
      ;;
    rtpengine | rtpengine-26.3) cmd=(sh -c 'rtpengine --version && ldd /usr/local/bin/rtpengine > /tmp/ldd && ! grep "not found" /tmp/ldd && grep libavcodec /tmp/ldd && test "$(id -u)" = 10001') ;;
    nft-helper) cmd=(sh -c 'nft --version && ip -V') ;;
    # sipp -v exits 99 (EXIT_OTHER), so only grep decides.
    sipp) cmd=(sh -c 'sipp -v | grep -F "SIPp v3.8.1"') ;;
    voip-relay) cmd=(install /tmp/voip-relay) ;;
    # Without a cluster they can only print their flags, and -h exits 2.
    dra-voip-node | voip-controller | voip-kamailio-executor)
      out=$("$runtime" run --rm --name "$3" "${limits[@]}" --network none "$2" -h 2>&1) || true
      flag=-witness-source
      [[ $1 != voip-kamailio-executor ]] || flag=-control-term
      grep -F -- "$flag" <<<"$out"
      return
      ;;
  esac
  "$runtime" run --rm --name "$3" "${limits[@]}" --network none "$2" "${cmd[@]}"
  case $1 in
    pjsua | pjsua-dtls | rtpengine | rtpengine-26.3 | nft-helper) "$root/hack/build-inputs_test.sh" "$1" "$2" "$3" ;;
  esac
}

image_id() {
  "$runtime" image inspect --format '{{.Id}}' "$1"
}

label() {
  "$runtime" image inspect --format "{{index .Config.Labels \"dra-voip.$2\"}}" "$1"
}

# Build input labels each image must have, fixed here so that removing a
# LABEL line from a Containerfile cannot drop a requirement.
inputs='base apt-snapshot.debian apt-snapshot.debian-security'
declare -A required=(
  [pjsua]="$inputs sbom.sha256 upstream.version upstream.commit upstream.patch upstream.patch.sha256 pjsua.main pjsua.main.sha256"
  [pjsua-dtls]="$inputs sbom.sha256 upstream.version upstream.commit upstream.patch upstream.patch.sha256 pjsua.main pjsua.main.sha256"
  [rtpengine]="$inputs sbom.sha256 upstream.version upstream.commit"
  [rtpengine-26.3]="$inputs sbom.sha256 upstream.version upstream.commit"
  [nft-helper]="$inputs sbom.sha256"
  [sipp]="$inputs upstream.version upstream.commit"
  [dra-voip-node]="base sbom.sha256 upstream.version upstream.commit"
  [voip-controller]="base sbom.sha256 upstream.version upstream.commit"
  [voip-relay]="base sbom.sha256 upstream.version upstream.commit"
  [voip-kamailio-executor]="base sbom.sha256 upstream.version upstream.commit"
)

# check_labels NAME ID fails unless image ID has a value for every label
# NAME requires.
check_labels() {
  local key v
  for key in ${required[$1]}; do
    v=$(label "$2" "$key")
    if [[ $v == '<no value>' ]] || ! visible "$v"; then
      echo "$2: label dra-voip.$key is empty or has nothing to read" >&2
      return 1
    fi
  done
}

# visible VALUE: VALUE has a byte that is neither a control nor a space.
visible() {
  local LC_ALL=C
  [[ -n ${1//[[:cntrl:][:space:]]/} ]]
}

# json_str VALUE prints VALUE as a JSON string, or null if it is empty.
json_str() {
  local LC_ALL=C s=$1 c e i
  if [[ -z $s || $s == '<no value>' ]]; then
    echo null
    return
  fi
  s=${s//\\/\\\\}
  s=${s//\"/\\\"}
  # One global replacement per control character.
  if [[ $s == *[[:cntrl:]]* ]]; then
    for i in {1..31} 127; do
      printf -v c %b "\\x$(printf %x "$i")"
      printf -v e '\\u%04x' "$i"
      s=${s//"$c"/"$e"}
    done
  fi
  printf '"%s"' "$s"
}

# record NAME ID LOG prints the build inputs of image ID. LOG is relative to
# _output/images. Each value is read first, so a failed lookup or a value that
# is not UTF-8 stops the script instead of printing it.
record() {
  local image=localhost/dra-voip/$1:${tags[$1]} base deb sec ver commit patch psum main msum sbom v
  base=$(label "$2" base)
  deb=$(label "$2" apt-snapshot.debian)
  sec=$(label "$2" apt-snapshot.debian-security)
  ver=$(label "$2" upstream.version)
  commit=$(label "$2" upstream.commit)
  patch=$(label "$2" upstream.patch)
  psum=$(label "$2" upstream.patch.sha256)
  main=$(label "$2" pjsua.main)
  msum=$(label "$2" pjsua.main.sha256)
  sbom=$(label "$2" sbom.sha256)
  for v in "$base" "$deb" "$sec" "$ver" "$commit" "$patch" "$psum" "$main" "$msum" "$sbom"; do
    # To UTF-16, which also refuses code points above U+10FFFF.
    if ! printf '%s' "$v" | iconv -f UTF-8 -t UTF-16LE >/dev/null 2>&1; then
      echo "$2: a label value is not valid UTF-8" >&2
      return 1
    fi
  done
  cat <<EOF
{
  "image": $(json_str "$image"),
  "imageID": $(json_str "$2"),
  "buildLog": $(json_str "$3"),
  "base": $(json_str "$base"),
  "aptSnapshot": {
    "debian": $(json_str "$deb"),
    "debianSecurity": $(json_str "$sec")
  },
  "sbomSHA256": $(json_str "$sbom"),
  "main": $(json_str "$main"),
  "mainSHA256": $(json_str "$msum"),
  "upstream": {
    "version": $(json_str "$ver"),
    "commit": $(json_str "$commit"),
    "patch": $(json_str "$patch"),
    "patchSHA256": $(json_str "$psum")
  }
}
EOF
}

# The attempt in progress: its log, and its record until it is published.
attempt=
# Set by a second signal while the first is being handled.
hurry=
# The smoke container of the attempt while it may run.
smoke_ctr=
# The process group of the build or smoke step while it runs.
step=
# The image ID the attempt built, once known.
attempt_id=
# Set from just before the record's rename until the attempt is done.
publishing=

# fail_attempt marks the log of an attempt that stopped before it was
# published, keeps the record of the last passing attempt and the exit status,
# and leaves a record that was published, and its log, as they are.
fail_attempt() {
  local rc=$? file=${attempt##*/} name log=$attempt state=0 image tag=
  # A signal now must not run on_signal, whose exit would end this trap
  # before the log is marked and the record removed; the failure's exit
  # status stands.
  trap 'hurry=1' TERM INT
  # bash 5.2 can run a trap while it parses a $( or <( and then fail to parse
  # the trap; errexit would end the script there.
  set +e
  if [[ -n $attempt ]]; then
    name=${file%%.*}
    image=localhost/dra-voip/$name:${tags[$name]}
    rm -f "$attempt.iid" || true
    # Not published before the record's rename starts, or while the attempt's
    # record is still beside its log. After that it is published once the
    # record names this attempt's log, read from disk so that no stop between
    # the rename and any bookkeeping can miss it.
    if [[ -z $publishing || -e $attempt.json ]]; then
      state=1
    elif [[ -e $out/$name.json ]]; then
      grep -qF "\"buildLog\": \"$file.log\"" "$out/$name.json" 2>/dev/null || state=$?
    else
      state=1
    fi
    if [[ -n $attempt_id ]] &&
      [[ $({ timeout -k 5 10 "$runtime" image inspect --format '{{.Id}}' "$image"; } 2>/dev/null) == "$attempt_id" ]]; then
      tag="; $image names this attempt's image $attempt_id"
    fi
    if ((state == 0)); then
      echo "$name.json was published with log $attempt.log; a later step failed$tag" >&2 || true
    elif ((state != 1)); then
      echo "cannot read $out/$name.json, so whether it was replaced is unknown; the attempt's files are left as they are$tag" >&2 || true
    else
      rm -f "$attempt.json" || true
      # The first rename may be done and the second not.
      if [[ ! -e $attempt && -e $attempt.log ]]; then
        log=$attempt.log
      fi
      if [[ -e $log ]] && mv -f "$log" "$attempt.failed.log"; then
        log=$attempt.failed.log
      fi
      echo "failed, log in $log; $name.json not replaced$tag" >&2 || true
    fi
    ((rc)) || rc=1
  fi
  exit "$rc"
}

# descendants PID prints the processes below PID, children last.
descendants() {
  local c
  for c in $(pgrep -P "$1"); do
    # The subshell running this, when called as $(descendants $$).
    [[ $c != "$BASHPID" ]] || continue
    descendants "$c"
    echo "$c"
  done
}

# on_signal sends TERM to the processes below the script and removes the
# smoke container, if there is one. Then, after 10 s or at once on a second
# TERM or INT, it sends KILL to those still alive, before the attempt is
# marked failed. The signals also reach the step's process group, so a
# process the step starts after the listing gets KILL and is waited for too;
# one that calls setsid leaves the group and is reached only below the script.
# The build and the smoke test run in the background so that this runs at
# once and not when they end.
on_signal() {
  local -a pids
  local settled=0 stuck='' left
  trap 'hurry=1' TERM INT
  # As in fail_attempt: a trap that fails to parse must not end this.
  set +e
  # stderr's reader may be gone, as with Ctrl-C on a pipe to tee; the
  # messages are then lost, but the cleanup still runs.
  trap '' PIPE
  echo "signaled; stopping the attempt" >&2 || true
  # Taken before TERM: a step whose parent dies is no longer below the script.
  mapfile -t pids < <(descendants $$)
  [[ -z $step ]] || pids+=("-$step")
  signal_pids TERM "${pids[@]}"
  # The container runs under podman's conmon, not below the script.
  if [[ -n $smoke_ctr ]]; then remove_smoke || stuck=1; fi
  # podman stop also gives a container 10 s between TERM and KILL.
  settle 10 "${pids[@]}" || settled=$?
  if ((settled)); then
    if ((settled == 2)); then echo "signaled again; sending KILL now" >&2 || true; fi
    mapfile -t -O "${#pids[@]}" pids < <(descendants $$)
    signal_pids KILL "${pids[@]}"
    hurry=
    settle 2 "${pids[@]}" || true
  fi
  # A run stopped by TERM can still create its container after the removal
  # above, so it is removed again now that the run is gone.
  if [[ -n $smoke_ctr && -z $stuck ]]; then
    remove_smoke || true
    if ! left=$({ timeout -k 5 10 "$runtime" ps -aq --filter "name=^$smoke_ctr\$"; } 2>/dev/null) || [[ -n $left ]]; then
      stuck=1
    fi
  fi
  if [[ -n $stuck ]]; then
    echo "could not remove $smoke_ctr; remove it with: $runtime rm -f $smoke_ctr" >&2 || true
  fi
  exit "$1"
}

# remove_smoke stops and removes the smoke container. kill first: rm -f
# alone waits out the container's stop timeout. Each call gets TERM after 10 s
# and KILL 5 s later, and a second signal does not cut it short. The braces
# keep bash's "Killed" notice for a timeout it killed off stderr.
remove_smoke() {
  { timeout -k 5 10 "$runtime" kill "$smoke_ctr"; } >/dev/null 2>&1 || true
  { timeout -k 5 10 "$runtime" rm -f "$smoke_ctr"; } >/dev/null 2>&1
}

# signal_pids SIG PID... sends SIG to each PID.
signal_pids() {
  local sig=$1
  shift
  if (($#)); then
    kill -"$sig" -- "$@" 2>/dev/null || true
  fi
}

# settle SECONDS PID... waits up to SECONDS until no PID (a process group as
# -PGID) and no process below the script is left. It returns 1 when time is
# up, and 2 at once when hurry is set.
settle() {
  local end=$((SECONDS + $1)) p alive
  shift
  while ((SECONDS < end)); do
    [[ -z $hurry ]] || return 2
    alive=$(descendants $$) || true
    for p; do
      if kill -0 -- "$p" 2>/dev/null; then alive+=" $p"; fi
    done
    [[ -n $alive ]] || return 0
    sleep 0.1
  done
  return 1
}

# go_image NAME: NAME is one of the Go images.
go_image() {
  [[ " ${go_images[*]} " == *" $1 "* ]]
}

# export_head exports HEAD into src, a new directory in _output/images, and
# vendors its modules there, tags the Go images with HEAD's commit and sets
# their version. A failed run leaves src.
export_head() {
  local name here
  if ! git -C "$root" diff --quiet HEAD; then
    echo "the Go images build from HEAD; commit or stash the changes first" >&2
    exit 1
  fi
  commit=$(git -C "$root" rev-parse HEAD)
  here=$(git -C "$root" tag --points-at HEAD --list 'v*' --sort=-v:refname)
  version=$(grep -m 1 -E '^v[0-9]+\.[0-9]+\.[0-9]+$' <<<"$here") || version=${commit:0:12}
  if [[ -n ${RELEASE_TAG:-} ]]; then
    if ! grep -qxF -e "$RELEASE_TAG" <<<"$here"; then
      echo "RELEASE_TAG $RELEASE_TAG is not a tag of HEAD" >&2
      exit 1
    fi
    version=$RELEASE_TAG
  fi
  for name in "${go_images[@]}"; do
    tags[$name]=${commit:0:12}
  done
  src=$(mktemp -d "$out/src.XXXXXX")
  git -C "$root" archive HEAD | tar -x -C "$src"
  (cd "$src" && go mod vendor)
}

# compile NAME... compiles the commands of the Go images NAME into src/out,
# from which each image copies its own.
compile() {
  local start=$SECONDS
  echo "compiling $*" >&2
  set -m
  (
    # --output needs BuildKit, docker's default only since 23.0.
    DOCKER_BUILDKIT=1 "$runtime" build "${limits[@]}" --build-arg JOBS=8 "${go_args[@]}" --build-arg "NAMES=$*" \
      --output "type=local,dest=$src/out" -f "$src/cmd/Containerfile" "$src" 2>&1 |
      tee "$src/compile.log" >&2
  ) </dev/null &
  step=$!
  set +m
  wait "$step" || { echo "failed, log in $src/compile.log" >&2; exit 1; }
  step=
  echo "compiled $* in $((SECONDS - start))s" >&2
}

build() {
  local name=$1 start=$SECONDS image=localhost/dra-voip/$1:${tags[$1]} id
  local ctx=$root/images/$1 file=$root/images/$1/Containerfile args=(--build-arg JOBS=8) of='' pin='' arg
  if go_image "$name"; then
    ctx=$src/out file=$src/images/$name/Containerfile
    args=("${go_args[@]}" --build-arg "COMMIT=$commit" --build-arg "VERSION=$version")
    # docker build has no --timestamp.
    [[ $runtime == docker ]] || args+=(--timestamp "$(git -C "$root" log -1 --format=%ct "$commit")")
  fi
  if [[ -n ${variants[$name]:-} ]]; then
    # shellcheck disable=SC2086 # split into words
    set -- ${variants[$name]}
    of=$1 pin=$2
    ctx=$root/images/$of file=$root/images/$of/Containerfile
    for arg in "${@:3}"; do args+=(--build-arg "$arg"); done
  fi
  echo "building $image" >&2
  attempt=$(mktemp "$out/$name.$(date -u +%Y%m%dT%H%M%SZ).XXXXXX")
  chmod "$(printf %o $((0666 & ~0$(umask))))" "$attempt"
  if go_image "$name"; then cat "$src/compile.log" >"$attempt"; fi
  # Built untagged and tagged only after the smoke test, so a failed attempt
  # or one built at the same time elsewhere cannot change what is tested and
  # recorded.
  # Each step in a process group of its own, which on_signal signals. Job
  # control keeps the terminal as stdin, where a background group would stop.
  set -m
  (
    "$runtime" build "${limits[@]}" "${args[@]}" --iidfile "$attempt.iid" \
      -f "$file" "$ctx" 2>&1 |
      tee -a "$attempt" >&2
  ) </dev/null &
  step=$!
  set +m
  wait "$step"
  step=
  id=$(image_id "$(<"$attempt.iid")")
  attempt_id=$id
  smoke_ctr=dravoip-verify-${attempt##*/}
  set -m
  (verify "$name" "$id" "$smoke_ctr" 2>&1 | tee -a "$attempt" >&2) </dev/null &
  step=$!
  set +m
  wait "$step"
  step=
  smoke_ctr=
  check_labels "$name" "$id"
  if go_image "$name" && [[ $(label "$id" upstream.commit) != "$commit" ]]; then
    echo "$id: label dra-voip.upstream.commit is not $commit" >&2
    return 1
  fi
  if [[ -n $pin && $(label "$id" upstream.commit) != "$pin" ]]; then
    echo "$id: label dra-voip.upstream.commit is not $pin" >&2
    return 1
  fi
  record "$name" "$id" "${attempt##*/}.log" >"$attempt.json"
  "$runtime" tag "$id" "$image"
  if [[ $(image_id "$image") != "$id" ]]; then
    echo "$image was moved off $id by another build" >&2
    exit 1
  fi
  # The record names its log, so a stop between the renames leaves the
  # published record and its log a pair.
  rm -f "$attempt.iid"
  mv "$attempt" "$attempt.log"
  publishing=1
  mv -fT "$attempt.json" "$out/$name.json"
  attempt_id=
  echo "built $name in $((SECONDS - start))s, inputs in $out/$name.json, log in $attempt.log" >&2
  attempt=
  publishing=
}

names=()
for arg in "${@:-all}"; do
  case $arg in
    all) names+=("${all[@]}") ;;
    pjsua | pjsua-dtls | rtpengine | rtpengine-26.3 | nft-helper | sipp | dra-voip-node | voip-controller | voip-relay | voip-kamailio-executor) names+=("$arg") ;;
    *)
      echo "usage: $0 [pjsua|pjsua-dtls|rtpengine|rtpengine-26.3|nft-helper|sipp|all|dra-voip-node|voip-controller|voip-relay|voip-kamailio-executor]..." >&2
      exit 2
      ;;
  esac
done

check_shared_inputs
mkdir -p "$out"
src='' go=()
for name in "${names[@]}"; do
  if go_image "$name"; then go+=("$name"); fi
done
if ((${#go[@]})); then export_head; fi
trap fail_attempt EXIT
trap 'on_signal 143' TERM
trap 'on_signal 130' INT
if ((${#go[@]})); then compile "${go[@]}"; fi
for name in "${names[@]}"; do
  build "$name"
done
if [[ -n $src ]]; then rm -rf "$src"; fi
