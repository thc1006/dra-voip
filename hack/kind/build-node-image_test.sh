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

# Usage: hack/kind/build-node-image_test.sh
#
# Runs hack/kind/build-node-image.sh with fake curl, kind, podman, docker and
# uname on PATH, so it needs no network and no container runtime. The fake
# kind runs docker as kind's node image builder does and leaves an extraction
# directory in its TMPDIR. The fake docker differs from the fake podman as
# docker does: repository digests without docker.io/, no .Digest, and save
# has no --format. The fake runtimes fail the first FAKE_PULL_FAILS pulls
# with FAKE_PULL_ERROR, have the node image's tag only once they tag it or
# with FAKE_TAGGED=1, the fake kind fails its first FAKE_BUILD_PULL_FAILS
# builds as kind does when ctr cannot pull an image, with
# FAKE_BUILD_PULL_ERROR, and sleep only logs its argument. ln fails with
# FAKE_LN_FAILS=1, mv of a record waits for FAKE_MV_HOLD.go with
# FAKE_MV_HOLD set, and save puts FAKE_RUN in the archive. Set VERBOSE=1 to
# print passing checks too.

set -o errexit -o nounset -o pipefail

script=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/build-node-image.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 rc=0 err=

# shellcheck source=/dev/null
pinned() { (source "$script" && echo "${!1}"); }
base=$(pinned base) image=$(pinned image) commit=$(pinned commit)
tarball=kubernetes-server-linux-amd64.tar.gz archive=kind-node-v1.38.0.tar
export FAKE_KIND=v0.33.0 FAKE_COMMIT=$commit FAKE_FAIL='' FAKE_SUMS='' FAKE_PULL_FAILS=0
export FAKE_IMAGE=$image FAKE_TAGGED='' XDG_CACHE_HOME=$tmp/cache RUNNER_TEMP=''
host=$tmp/cache/dra-voip/kind-node/v1.38.0
export FAKE_PULL_ERROR='Requesting bearer token: invalid status code from registry 504 (Gateway Timeout)'
export FAKE_REPO_DIGEST=docker.io/kindest/base@${base#*@}
export FAKE_BUILD_PULL_FAILS=0 FAKE_BUILD_PULL_ERROR='429 Too Many Requests'
FAKE_LN=$(command -v ln) FAKE_MV=$(command -v mv)
export FAKE_LN FAKE_MV

mkdir "$tmp/bin"
cat >"$tmp/bin/uname" <<'EOF'
#!/usr/bin/env bash
echo 'Linux x86_64'
EOF
cat >"$tmp/bin/curl" <<'EOF'
#!/usr/bin/env bash
echo "$*" >>"$FAKE_LOG/curl"
ps -o args= -p "$PPID" >"$FAKE_LOG/curl.parent"
echo tarball >"${*: -2:1}"
EOF
cat >"$tmp/bin/kind" <<'EOF'
#!/usr/bin/env bash
[[ $1 != version ]] || { echo "kind $FAKE_KIND go1.26.7 linux/amd64" && exit; }
echo "$*" >"$FAKE_LOG/kind"
command -v docker >"$FAKE_LOG/kind.docker"
echo "$TMPDIR" >"$FAKE_LOG/kind.tmpdir"
mkdir "$TMPDIR/k8s-tar-extract-1" || exit 1
docker run -d --name=kind-build-1 base infinity
echo build >>"$FAKE_LOG/kind.builds"
if (($(wc -l <"$FAKE_LOG/kind.builds") <= FAKE_BUILD_PULL_FAILS)); then
  echo "ctr: failed to resolve reference \"registry.k8s.io/pause:3.10\": $FAKE_BUILD_PULL_ERROR" >&2
  echo 'ERROR: error building node image: Failed to pull Images: [command "docker exec" failed]' >&2
  exit 1
fi
ps -o args= -p "$PPID" >"$FAKE_LOG/kind.parent"
[[ $FAKE_FAIL != build ]] || { echo 'kind build failed' >&2 && exit 1; }
if [[ $FAKE_FAIL == hang ]]; then
  echo 'Starting to build Kubernetes' >&2
  echo $$ >"$FAKE_LOG/kind.pid" && exec sleep 30
fi
EOF
cat >"$tmp/bin/podman" <<'EOF'
#!/usr/bin/env bash
rt=${0##*/}
echo "$*" >>"$FAKE_LOG/$rt"
case $1 in
  pull)
    ps -o args= -p "$PPID" >>"$FAKE_LOG/pull.parent"
    if (($(grep -c '^pull ' "$FAKE_LOG/$rt") <= FAKE_PULL_FAILS)); then
      echo "Error: $FAKE_PULL_ERROR" >&2
      exit 125
    fi
    ;;
  run) [[ $* != *'--entrypoint kubectl'* ]] ||
    printf '{"clientVersion":{"gitVersion":"v1.38.0","gitCommit":"%s"}}\n' "$FAKE_COMMIT" ;;
  image)
    case $4 in
      # docker prefixes IDs with sha256:.
      '{{.Id}}')
        if [[ $5 == "$FAKE_IMAGE" && $FAKE_TAGGED != 1 ]] && ! grep -q "^tag .* $5\$" "$FAKE_LOG/$rt"; then
          echo "Error: $5: image not known" >&2
          exit 125
        fi
        if [[ $rt == docker ]]; then echo "sha256:id-$5"; else echo "id-$5"; fi
        ;;
      '{{.Digest}}')
        [[ $rt == podman ]] || { echo "can't evaluate field Digest" >&2 && exit 1; }
        echo "sha256:digest-$5"
        ;;
      *RepoDigests*) if [[ $rt == docker ]]; then echo "${FAKE_REPO_DIGEST#docker.io/}"; else echo "$FAKE_REPO_DIGEST"; fi ;;
    esac
    ;;
  save)
    [[ $FAKE_FAIL != save ]] || exit 1
    command -v docker >"$FAKE_LOG/save.docker" || true
    echo "archive of ${*: -1}${FAKE_RUN:+ $FAKE_RUN}" >"${*: -2:1}"
    ;;
esac
EOF
cp "$tmp/bin/podman" "$tmp/bin/docker"
cat >"$tmp/bin/ln" <<'EOF'
#!/usr/bin/env bash
[[ -z ${FAKE_LN_FAILS:-} ]] || exit 1
exec "$FAKE_LN" "$@"
EOF
cat >"$tmp/bin/mv" <<'EOF'
#!/usr/bin/env bash
if [[ -n ${FAKE_MV_HOLD:-} && $1 == */node-image.json ]]; then
  touch "$FAKE_MV_HOLD.held"
  for ((i = 0; i < 100; i++)); do
    [[ ! -e $FAKE_MV_HOLD.go ]] || break
    sleep 0.1
  done
fi
exec "$FAKE_MV" "$@"
EOF
chmod +x "$tmp"/bin/*

# Sources the script and, with FAKE_SUMS set, pins the fake tarball's sums:
# both, or with FAKE_SUMS=sha256 or sha512 only that one.
cat >"$tmp/driver.sh" <<'EOF'
source "$SCRIPT"
sleep() { echo "$1" >>"$FAKE_LOG/sleep"; }
if [[ -n $FAKE_SUMS ]]; then
  s256=$(sha256sum <<<tarball) s512=$(sha512sum <<<tarball)
  if [[ $FAKE_SUMS != sha512 ]]; then sha256=${s256%% *}; fi
  if [[ $FAKE_SUMS != sha256 ]]; then sha512=${s512%% *}; fi
fi
main "$@"
EOF

run() {
  rm -rf "$tmp/log" "$tmp/out" "$tmp/tmpdir"
  mkdir "$tmp/log" "$tmp/tmpdir"
  rc=0
  SCRIPT=$script FAKE_LOG=$tmp/log TMPDIR=$tmp/tmpdir PATH=$tmp/bin:$PATH \
    bash "$tmp/driver.sh" "${1:-$tmp/out}" >/dev/null 2>"$tmp/err" || rc=$?
  err=$(<"$tmp/err")
}
check() { # NAME COMMAND...
  local name=$1
  shift
  if "$@"; then
    passes=$((passes + 1))
    if [[ ${VERBOSE:-} == 1 ]]; then echo "PASS $name"; fi
  else
    fails=$((fails + 1))
    echo "FAIL $name (rc=$rc)"
    printf '%s\n' "$err" | sed 's/^/    /'
  fi
}
has() { grep -qF -- "$1" <<<"$err"; }
called() { grep -qxF -- "$2" "$tmp/log/$1"; }
tmpdir_empty() { [[ -z $(ls -A "$tmp/tmpdir") ]]; }
no_output() { [[ ! -e $tmp/out/node-image.json && ! -e $tmp/out/$archive ]]; }
field() { [[ $(jq -r "$1" "$tmp/out/node-image.json") == "$2" ]]; }
kind_tmpdir() { cat "$tmp/log/kind.tmpdir"; }
built() { sed -n 's/.* --image \([^ ]*\) .*/\1/p' "$tmp/log/kind"; }
not_called() { ! grep -q -- "$2" "$tmp/log/$1"; }
not_alive() { ! kill -0 "$1" 2>/dev/null; }
# refused NAME MESSAGE: the run failed with MESSAGE and left nothing behind.
refused() {
  check "$1 fails" test "$rc" -ne 0
  check "$1 is reported" has "$2"
  check "$1 writes nothing" no_output
  check "$1 removes its temp dir" tmpdir_empty
}

for sums in '' sha256 sha512; do
  FAKE_SUMS=$sums run
  refused "checksum mismatch (${sums:-no sum} matching)" "checksum mismatch for"
  check "checksum mismatch (${sums:-no sum} matching) builds nothing" test ! -e "$tmp/log/kind"
done

FAKE_SUMS=1 run
check "build succeeds" test "$rc" -eq 0
check "tarball fetched over https from dl.k8s.io" grep -qE -- \
  "^--proto =https --proto-redir =https .* https://dl.k8s.io/release/v1.38.0/$tarball\$" "$tmp/log/curl"
check "the download retries HTTP errors 10 s apart" grep -qF -- " --retry 2 --retry-delay 10 --retry-all-errors " "$tmp/log/curl"
check "base pulled by digest" called podman "pull --platform linux/amd64 $base"
check "kind builds the tarball on the base" called kind \
  "build node-image --arch amd64 --type file --image $(built) --base-image $base $(kind_tmpdir)/$tarball"
check "kind builds under a temporary tag" grep -qxE "$image-build-[0-9]+" <<<"$(built)"
check "checked image gets the tag" called podman "tag $(built) $image"
check "temporary tag removed" called podman "rmi $(built)"
check "kind extracts into the script's temp dir" test "$(kind_tmpdir)" != "$tmp/tmpdir"
check "kind runs docker from the shim" test "$(<"$tmp/log/kind.docker")" == "$(kind_tmpdir)/bin/docker"
check "shim runs podman with memory limits" called podman \
  "run --memory=16g --memory-swap=16g -d --name=kind-build-1 base infinity"
check "only kind sees the shim" test "$(<"$tmp/log/save.docker")" != "$(kind_tmpdir)/bin/docker"
check "build container removed" called podman "rm --force --volumes kind-build-1"
check "extraction and temp dirs removed" tmpdir_empty
check "image saved" test "$(<"$tmp/out/$archive")" == "archive of $image"
sum=$(sha256sum "$tmp/out/$archive") s512=$(sha512sum <<<tarball)
check "record names the inputs and outputs" field \
  '[.archive, .archiveSHA256, .imageID, .digest, .base, .baseID, .sha512, .commit, (.seconds | type)] | join(" ")' \
  "$archive ${sum%% *} id-$image sha256:digest-$image $base id-$base ${s512%% *} $commit number"
check "record has the archive's path" field .archivePath "$host/$archive"
check "record and archive are the host's" test "$tmp/out/node-image.json" -ef "$host/node-image.json" -a "$tmp/out/$archive" -ef "$host/$archive"

check "kind build has a time limit" grep -q '^timeout 1800 kind build' "$tmp/log/kind.parent"
check "the download has a time limit" grep -q '^timeout 2700 curl ' "$tmp/log/curl.parent"
check "a pull has a time limit" grep -q '^timeout 900 [^ ]*/podman pull ' "$tmp/log/pull.parent"

# TERM while kind builds stops kind and cleans up.
rm -rf "$tmp/log" "$tmp/out" "$tmp/tmpdir"
mkdir "$tmp/log" "$tmp/tmpdir"
FAKE_SUMS=1 FAKE_FAIL=hang SCRIPT=$script FAKE_LOG=$tmp/log TMPDIR=$tmp/tmpdir PATH=$tmp/bin:$PATH \
  bash "$tmp/driver.sh" "$tmp/out" >/dev/null 2>"$tmp/err" &
pid=$!
for _ in {1..100}; do [[ -s $tmp/log/kind.pid ]] && break; sleep 0.1; done
kill -TERM "$pid"
rc=0
wait "$pid" || rc=$?
err=$(<"$tmp/err")
check "TERM during the build exits 143" test "$rc" -eq 143
check "TERM during the build shows kind output" has 'Starting to build Kubernetes'
check "TERM during the build stops kind" not_alive "$(<"$tmp/log/kind.pid")"
check "TERM during the build removes the build container" called podman "rm --force --volumes kind-build-1"
check "TERM during the build removes its temp dirs" tmpdir_empty

rm -rf "$tmp/cache"
FAKE_SUMS=1 FAKE_TAGGED=1 run
refused "existing tag" "$image is image id-$image; set KIND_NODE_IMAGE_RECORD"
check "existing tag downloads nothing" test ! -e "$tmp/log/curl"
FAKE_SUMS=1 FAKE_TAGGED=1 KIND_NODE_REBUILD=1 run
check "rebuild with KIND_NODE_REBUILD=1 succeeds" test "$rc" -eq 0
check "rebuild moves the tag" called podman "tag $(built) $image"
FAKE_SUMS=1 FAKE_TAGGED=1 run
check "existing tag with the host's record succeeds" test "$rc" -eq 0
check "existing tag with the host's record downloads nothing" test ! -e "$tmp/log/curl"
check "existing tag with the host's record links it" test "$tmp/out/node-image.json" -ef "$host/node-image.json" -a "$tmp/out/$archive" -ef "$host/$archive"
cp "$host/node-image.json" "$tmp/record"
for f in imageID kind base commit sha256 sha512; do
  jq --arg f "$f" '.[$f] = "other"' "$tmp/record" >"$host/node-image.json"
  FAKE_SUMS=1 FAKE_TAGGED=1 run
  refused "existing tag with a host record of another $f" "$image is image id-$image; set KIND_NODE_IMAGE_RECORD"
done
cp "$tmp/record" "$host/node-image.json"
FAKE_SUMS=1 FAKE_TAGGED=1 FAKE_LN_FAILS=1 run
check "existing tag with the host's record copies it when ln fails" test "$rc" -eq 0 -a \
  ! "$tmp/out/node-image.json" -ef "$host/node-image.json" -a ! "$tmp/out/$archive" -ef "$host/$archive"
check "the copies are the host's record" cmp -s "$tmp/out/node-image.json" "$host/node-image.json"
check "the copies are the host's archive" cmp -s "$tmp/out/$archive" "$host/$archive"

# Two builds at once: the second waits for the lock that the first holds
# while it moves its record, so the host keeps one build's pair.
rm -rf "$tmp/cache"
start() { # N [NAME=VALUE...]: starts build N in the background.
  mkdir -p "$tmp/b$1/log" "$tmp/b$1/tmpdir"
  env "${@:2}" SCRIPT="$script" FAKE_LOG="$tmp/b$1/log" TMPDIR="$tmp/b$1/tmpdir" PATH="$tmp/bin:$PATH" \
    FAKE_SUMS=1 FAKE_RUN="$1" bash "$tmp/driver.sh" "$tmp/b$1/out" >/dev/null 2>&1 &
}
start 1 FAKE_MV_HOLD="$tmp/hold"
first=$!
for ((i = 0; i < 100; i++)); do
  [[ ! -e $tmp/hold.held ]] || break
  sleep 0.1
done
start 2
second=$!
sleep 1
touch "$tmp/hold.go"
rc=0
wait "$first" || rc=$?
wait "$second" || rc=$?
check "two builds at once succeed" test "$rc" -eq 0
check "two builds at once leave the host one build's record and archive" \
  test "$(jq -r .archiveSHA256 "$host/node-image.json")" == "$(sha256sum <"$host/$archive" | cut -d' ' -f1)"
check "the second of two builds at once links the host's pair" \
  test "$tmp/b2/out/node-image.json" -ef "$host/node-image.json" -a "$tmp/b2/out/$archive" -ef "$host/$archive"
check "the first of two builds at once keeps one build's record and archive" \
  test "$(jq -r .archiveSHA256 "$tmp/b1/out/node-image.json")" == "$(sha256sum <"$tmp/b1/out/$archive" | cut -d' ' -f1)"
# A run for an existing tag links the host's record only under its lock,
# here held by another process: a run forked from this shell would hold it too.
(
  exec 8>"$host/.lock"
  flock 8
  touch "$tmp/held"
  for ((i = 0; i < 100; i++)); do
    [[ ! -e $tmp/release ]] || break
    sleep 0.1
  done
) &
holder=$!
for ((i = 0; i < 100; i++)); do
  [[ ! -e $tmp/held ]] || break
  sleep 0.1
done
FAKE_SUMS=1 FAKE_TAGGED=1 run &
linker=$!
sleep 1
check "existing tag waits for the host's lock" test ! -e "$tmp/out/node-image.json"
touch "$tmp/release"
wait "$holder" "$linker"
check "existing tag links the host's record once the lock is free" test "$tmp/out/node-image.json" -ef "$host/node-image.json"

rm -rf "$tmp/cache"
FAKE_SUMS=1 RUNNER_TEMP=$tmp/runner run
check "CI build succeeds" test "$rc" -eq 0
check "CI build keeps its record in RUNNER_TEMP" test "$tmp/out/node-image.json" -ef "$tmp/runner/dra-voip/kind-node/v1.38.0/node-image.json"
check "CI build keeps nothing in XDG_CACHE_HOME" test ! -e "$tmp/cache"
FAKE_SUMS=1 run "$host"
check "build into the host's directory succeeds" test "$rc" -eq 0

FAKE_SUMS=1 FAKE_FAIL=build run
refused "failed build" "kind build failed"
check "failed build removes the build container" called podman \
  "rm --force --volumes kind-build-1"
check "failed build is not tried again" test "$(wc -l <"$tmp/log/kind.builds")" -eq 1

builds() { wc -l <"$tmp/log/kind.builds"; }
FAKE_SUMS=1 FAKE_BUILD_PULL_FAILS=2 run
check "node's images pulled in the third build" test "$rc" -eq 0 -a "$(builds)" -eq 3
check "builds wait 15 s, then 30 s" test "$(paste -sd ' ' "$tmp/log/sleep")" == "15 30"
check "build tries remove their temp dirs" tmpdir_empty
FAKE_SUMS=1 FAKE_BUILD_PULL_FAILS=7 run
refused "node's images not pulled in seven builds" "kind build 6 could not pull the node's images; trying again in 300 s"
check "seven builds" test "$(builds)" -eq 7
FAKE_SUMS=1 FAKE_BUILD_PULL_FAILS=7 FAKE_BUILD_PULL_ERROR='registry.k8s.io/pause:3.10: not found' run
check "an image the registry lacks is built once, without a wait" \
  test "$rc" -ne 0 -a "$(builds)" -eq 1 -a ! -e "$tmp/log/sleep"

# limited NAME LOG COMMAND: COMMAND in LOG ran under timeout 1 to 100.
limited() { check "$1" grep -qE "^timeout ([1-9][0-9]?|100) $3" "$tmp/log/$2"; }
FAKE_SUMS=1 KIND_NODE_DEADLINE=$(($(date +%s) + 100)) run
check "a deadline 100 s away builds" test "$rc" -eq 0
limited "the deadline limits the download" curl.parent curl
limited "the deadline limits a pull" pull.parent "[^ ]*/podman pull"
limited "the deadline limits a kind build" kind.parent "kind build"
FAKE_SUMS=1 FAKE_PULL_FAILS=7 KIND_NODE_DEADLINE=$(($(date +%s) + 100)) run
refused "base not pulled by the deadline" "not trying again: KIND_NODE_DEADLINE comes before the end of the 120 s wait"
check "pulls stop before the wait that passes the deadline" test "$(paste -sd ' ' "$tmp/log/sleep")" == "15 30 60"
FAKE_SUMS=1 FAKE_BUILD_PULL_FAILS=7 KIND_NODE_DEADLINE=$(($(date +%s) + 100)) run
refused "node's images not pulled by the deadline" "not trying again: KIND_NODE_DEADLINE comes before the end of the 120 s wait"
check "builds stop before the wait that passes the deadline" test "$(builds)" -eq 4
FAKE_SUMS=1 KIND_NODE_DEADLINE=$(($(date +%s) - 1)) run
refused "a past deadline" "KIND_NODE_DEADLINE has passed"
check "a past deadline downloads nothing" test ! -e "$tmp/log/curl"

FAKE_SUMS=1 FAKE_COMMIT=0000000 run
refused "other kubectl" "kubectl in $(built) is not v1.38.0 ($commit)"
check "other kubectl leaves the tag alone" not_called podman "^tag "
check "other kubectl removes the image" called podman "rmi id-$(built)"
FAKE_SUMS=1 FAKE_FAIL=save run
check "failed save fails" test "$rc" -ne 0
check "failed save takes the tag back" called podman "rmi $image"
check "failed save removes the image" called podman "rmi id-$(built)"
FAKE_SUMS=1 FAKE_PULL_FAILS=2 run
check "base pulled on the third try" test "$rc" -eq 0 -a "$(grep -c '^pull ' "$tmp/log/podman")" -eq 3
check "pull waits 15 s, then 30 s" test "$(paste -sd ' ' "$tmp/log/sleep")" == "15 30"
FAKE_SUMS=1 FAKE_PULL_FAILS=7 run
refused "base not pulled in seven tries" "pull 6 of $base failed; trying again in 300 s"
check "seven pulls of the base" test "$(grep -c '^pull ' "$tmp/log/podman")" -eq 7
check "pulls wait 765 s in all" test $(($(paste -sd+ "$tmp/log/sleep"))) -eq 765
check "base not pulled builds nothing" test ! -e "$tmp/log/kind"
FAKE_SUMS=1 FAKE_PULL_FAILS=7 FAKE_PULL_ERROR='manifest unknown: manifest unknown' run
refused "base the registry lacks" "the registry does not serve $base; not trying again"
check "base the registry lacks is pulled once, without a wait" \
  test "$(grep -c '^pull ' "$tmp/log/podman")" -eq 1 -a ! -e "$tmp/log/sleep"
FAKE_SUMS=1 FAKE_PULL_FAILS=7 FAKE_PULL_ERROR='invalid status code from registry 403 (Forbidden)' run
check "a 403 is not tried again" test "$rc" -ne 0 -a "$(grep -c '^pull ' "$tmp/log/podman")" -eq 1
FAKE_SUMS=1 FAKE_PULL_FAILS=1 FAKE_PULL_ERROR='toomanyrequests: unexpected status code 429 Too Many Requests' run
check "a 429 is tried again" test "$rc" -eq 0 -a "$(grep -c '^pull ' "$tmp/log/podman")" -eq 2
FAKE_SUMS=1 FAKE_REPO_DIGEST=docker.io/kindest/base@sha256:0000 run
refused "other base digest" "does not have digest ${base#*@}"
check "other base digest builds nothing" test ! -e "$tmp/log/kind"
# docker builds without the shim and saves no archive: that is CI's image.
FAKE_SUMS=1 CONTAINER_RUNTIME=docker run
check "docker build succeeds" test "$rc" -eq 0
check "docker build runs kind with docker itself" test "$(<"$tmp/log/kind.docker")" == "$tmp/bin/docker"
check "docker build runs the build container on docker" called docker "run -d --name=kind-build-1 base infinity"
check "docker build saves no archive" not_called docker '^save '
check "docker build writes no archive" test ! -e "$tmp/out/$archive"
check "docker build uses no podman" test ! -e "$tmp/log/podman"
check "docker build records the runtime" field .runtime docker
check "docker build records plain IDs" field '.imageID + " " + .baseID' "id-$image id-$base"
check "docker build records only the image ID of the image" field \
  '[has("digest"), has("archive"), has("archivePath"), has("archiveSHA256")] | unique | tostring' '[false]'
check "docker build removes its temp dirs" tmpdir_empty
FAKE_SUMS=1 FAKE_TAGGED=1 CONTAINER_RUNTIME=docker run
check "docker: existing tag with the host's record succeeds" test "$rc" -eq 0 -a ! -e "$tmp/log/curl"
check "docker: existing tag with the host's record links it" test "$tmp/out/node-image.json" -ef "$host/node-image.json"
FAKE_SUMS=1 CONTAINER_RUNTIME=crio run
refused "other runtime" "CONTAINER_RUNTIME must be podman or docker"

FAKE_KIND=v0.32.0 run
refused "other kind" "needs kind v0.33.0"
check "other kind downloads nothing" test ! -e "$tmp/log/curl"

if ((fails)); then
  echo "build-node-image_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "build-node-image_test: $passes checks passed"
