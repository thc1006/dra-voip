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

# Usage: hack/kind/build-node-image.sh OUTPUT_DIR
#
# Builds the kind node image localhost/dra-voip/kind-node:v1.38.0, which kind
# v0.33.0 does not publish, from the official server tarball after checking
# its sha512 and sha256, on the kindest/base image pinned by digest. kind
# builds a different image every time, so OUTPUT_DIR gets node-image.json
# (inputs, image ID and build time) and, with podman, the image as podman
# saves it, with its digest and the archive's path and sha256 in the
# record. CONTAINER_RUNTIME selects podman (default) or docker; docker is
# for CI, whose image is not kept. kind's builder runs docker, so with
# podman kind alone gets a docker shim for podman on its PATH. kind's
# TMPDIR, where it extracts the tarball and leaves it, is removed on exit.
# kind builds under a temporary tag, and the image gets the tag above only
# after its checks; a failed build removes it.
# The record and the archive stay in a directory of the host's user,
# $XDG_CACHE_HOME/dra-voip/kind-node/<version>, and OUTPUT_DIR gets hard
# links to them, or copies on another filesystem. In a CI job they stay
# in $RUNNER_TEMP instead, which the runner empties after the job. Builds
# of one host take turns on that directory's lock to replace or link them.
# When the tag names an image already, OUTPUT_DIR gets the host's record
# if it names that image and this script's inputs; else the script stops
# before the build unless KIND_NODE_REBUILD=1, and a rebuild leaves that
# image untagged.
# A pull of the base gets 900 s. One that fails is tried again after 15 s,
# then after twice the wait before, at most 5 minutes: seven tries over 13
# minutes of waits. A registry
# that does not have the base, or refuses it with a 4xx other than 429,
# fails the build at once. A kind build that fails to pull the node's
# images from registry.k8s.io is tried again in the same way.
# KIND_NODE_DEADLINE, a Unix time, ends the download, each pull and each
# build by then, and no try waits past it.

set -o errexit -o nounset -o pipefail

kind_version=v0.33.0
version=v1.38.0
commit=bc998a1c03da86cbfa27d4904077a94ac827033f
base=docker.io/kindest/base:v20260820-69b56db7@sha256:8098fa3cae05bc15d9c4b93a566d19e1f8e65a25e26ebeb993b6cb41142cf791
image=localhost/dra-voip/kind-node:$version
url=https://dl.k8s.io/release/$version/kubernetes-server-linux-amd64.tar.gz
# The .sha256 and .sha512 files next to the tarball on dl.k8s.io.
sha256=7aa823cc34700b6e67a2cf1d027097e6d8321db85874527e2e08b28d42ca850f
sha512=9a3a154328f7d92308af15c05bd31dcdbecc6de4880d04668fc2ef06d5f9ab0f8720a1af75fd24c5d3a291287a102b2486be0fe7dcb46ed87f86d3219b497f73
archive=kind-node-$version.tar
runtime=${CONTAINER_RUNTIME:-podman}
# A pull error that another try does not fix.
permanent='manifest unknown|not found| 4([01][0-9]|2[0-8]|[3-9][0-9]) \(?[A-Z]'

# cleanup removes the containers named in $work/containers, then $work, and
# after a failure the image built under $temp.
cleanup() {
  local name id
  if [[ -n $temp ]] && id=$("$rt" image inspect --format '{{.Id}}' "$temp" 2>/dev/null); then
    if [[ $tagged == 1 ]]; then "$rt" rmi "$image" >/dev/null || true; fi
    "$rt" rmi "$id" >/dev/null || echo "build-node-image.sh: cannot remove image $id" >&2
  fi
  while read -r name; do
    if "$rt" container inspect "$name" >/dev/null 2>&1; then
      "$rt" rm --force --volumes "$name" >/dev/null ||
        echo "build-node-image.sh: cannot remove container $name" >&2
    fi
  done <"$work/containers"
  rm -rf -- "$work"
}

# keep FROM TO puts the record in FROM, and its archive if it names one,
# into TO: hard links, or copies when TO is on another filesystem.
keep() {
  local f a
  [[ ! $1 -ef $2 ]] || return 0
  a=$(jq -r '.archive // empty' "$1/node-image.json")
  for f in node-image.json ${a:+"$a"}; do
    ln -f "$1/$f" "$2/$f" 2>/dev/null || cp -f "$1/$f" "$2/$f"
  done
}

# lock_host waits for the lock of the host's directory and holds it until
# the script exits.
lock_host() {
  mkdir -p "$host"
  exec 9>"$host/.lock"
  flock 9
}

# limit CAP prints CAP, or the seconds left until KIND_NODE_DEADLINE if
# fewer, and fails when none are left.
limit() {
  local left=$1
  if [[ -n ${KIND_NODE_DEADLINE:-} ]]; then left=$((KIND_NODE_DEADLINE - $(date +%s))); fi
  if ((left <= 0)); then
    echo "build-node-image.sh: KIND_NODE_DEADLINE has passed" >&2
    return 1
  fi
  echo $((left < $1 ? left : $1))
}

# waits WAIT fails when KIND_NODE_DEADLINE comes before WAIT seconds end.
waits() {
  if [[ -z ${KIND_NODE_DEADLINE:-} ]] || (($(date +%s) + $1 < KIND_NODE_DEADLINE)); then return 0; fi
  echo "build-node-image.sh: not trying again: KIND_NODE_DEADLINE comes before the end of the $1 s wait" >&2
  return 1
}

# pull_base pulls the base, trying seven times.
pull_base() {
  local try wait=15 err t
  for ((try = 1; ; try++)); do
    t=$(limit 900) || return 1
    # The pull's progress stays on stdout; its errors are also kept to decide.
    if err=$(timeout "$t" "$rt" pull --platform linux/amd64 "$base" 2>&1 >&3); then return 0; fi
    echo "$err" >&2
    if grep -qE "$permanent" <<<"$err"; then
      echo "build-node-image.sh: the registry does not serve $base; not trying again" >&2
      return 1
    fi
    if ((try == 7)) || ! waits "$wait"; then return 1; fi
    echo "build-node-image.sh: pull $try of $base failed; trying again in $wait s" >&2
    sleep "$wait"
    wait=$((wait * 2 > 300 ? 300 : wait * 2))
  done
} 3>&1

# stop_kind STATUS stops the kind build, prints its output and exits with
# STATUS.
stop_kind() {
  kill -TERM "$kind_pid" 2>/dev/null || true
  wait "$kind_pid" || true
  cat "$work/kind.log" >&2
  exit "$1"
}

main() {
  if (($# != 1)); then
    echo "usage: $0 OUTPUT_DIR" >&2
    exit 2
  fi
  local kind tarball name digests path started t0 seconds check image_id digest base_id sum old try wait rc t host
  local kept=()
  if [[ $runtime != podman && $runtime != docker ]]; then
    echo "build-node-image.sh: CONTAINER_RUNTIME must be podman or docker, not $runtime" >&2
    exit 2
  fi
  kind=$(kind version)
  if [[ $kind != "kind $kind_version "* || $(uname -sm) != 'Linux x86_64' ]]; then
    echo "build-node-image.sh: needs kind $kind_version on Linux x86_64, not $kind on $(uname -sm)" >&2
    exit 1
  fi
  rt=$(command -v "$runtime")
  host=${RUNNER_TEMP:-${XDG_CACHE_HOME:-$HOME/.cache}}/dra-voip/kind-node/$version
  if [[ ${KIND_NODE_REBUILD:-} != 1 ]] && old=$("$rt" image inspect --format '{{.Id}}' "$image" 2>/dev/null); then
    lock_host
    if jq -e --arg id "${old#sha256:}" --arg kind "$kind" --arg base "$base" --arg commit "$commit" \
      --arg sha256 "$sha256" --arg sha512 "$sha512" '.imageID == $id and .kind == $kind and .base == $base and
        .commit == $commit and .sha256 == $sha256 and .sha512 == $sha512' "$host/node-image.json" >/dev/null 2>&1; then
      mkdir -p "$1"
      keep "$host" "$1"
      exit 0
    fi
    echo "build-node-image.sh: $image is image ${old#sha256:}; set KIND_NODE_IMAGE_RECORD" \
      "to a node-image.json with that imageID, or KIND_NODE_REBUILD=1 to build again" >&2
    exit 1
  fi
  mkdir -p "$1"
  out=$(cd "$1" && pwd)
  temp=$image-build-$$ tagged=0
  work=$(mktemp -d)
  : >"$work/containers"
  trap cleanup EXIT

  tarball=$work/${url##*/}
  # 900 s a try: the 367 MB tarball at 0.4 MB/s.
  t=$(limit 2700)
  timeout "$t" curl --proto '=https' --proto-redir '=https' --fail --location --silent --show-error \
    --connect-timeout 15 --max-time 900 --retry 2 --retry-delay 10 --retry-all-errors --output "$tarball" "$url"
  if ! sha512sum --check --status <<<"$sha512  $tarball" ||
    ! sha256sum --check --status <<<"$sha256  $tarball"; then
    echo "build-node-image.sh: checksum mismatch for $url" >&2
    exit 1
  fi
  pull_base
  # docker leaves docker.io/ out of repository digests.
  name=${base%%:*}@${base#*@}
  digests=$("$rt" image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$base")
  if ! grep -qxF -e "$name" -e "${name#docker.io/}" <<<"$digests"; then
    echo "build-node-image.sh: $base does not have digest ${base#*@}" >&2
    exit 1
  fi

  # The shim caps memory as for any container here and names what it runs.
  path=$PATH
  if [[ $runtime == podman ]]; then
    mkdir "$work/bin"
    path=$work/bin:$PATH
    cat >"$work/bin/docker" <<'EOF'
#!/usr/bin/env bash
if [[ $1 == run ]]; then
  for a in "$@"; do
    if [[ $a == --name=* ]]; then echo "${a#--name=}" >>"$SHIM_NAMES"; fi
  done
  exec "$SHIM_PODMAN" run --memory=16g --memory-swap=16g "${@:2}"
fi
exec "$SHIM_PODMAN" "$@"
EOF
    chmod +x "$work/bin/docker"
  fi
  # 1800 s: about twice the 866 s a build took on a busy host. kind runs in
  # the background, so that a signal here stops it before the cleanup. Its
  # output is kept to find pull errors, and printed when it ends or stops.
  wait=15
  for ((try = 1; ; try++)); do
    t=$(limit 1800)
    started=$(date -u +%Y-%m-%dT%H:%M:%SZ) t0=$SECONDS
    SHIM_PODMAN=$rt SHIM_NAMES=$work/containers PATH=$path TMPDIR=$work \
      timeout "$t" kind build node-image --arch amd64 --type file --image "$temp" --base-image "$base" "$tarball" \
      >"$work/kind.log" 2>&1 &
    kind_pid=$!
    trap 'stop_kind 129' HUP
    trap 'stop_kind 130' INT
    trap 'stop_kind 143' TERM
    rc=0
    wait "$kind_pid" || rc=$?
    trap - HUP INT TERM
    seconds=$((SECONDS - t0))
    cat "$work/kind.log" >&2
    if ((rc == 0)); then break; fi
    if ! grep -q 'Failed to pull Images' "$work/kind.log" || grep -qE "$permanent" "$work/kind.log" || ((try == 7)) ||
      ! waits "$wait"; then
      exit "$rc"
    fi
    echo "build-node-image.sh: kind build $try could not pull the node's images; trying again in $wait s" >&2
    rm -rf -- "$work"/k8s-tar-extract-*
    sleep "$wait"
    wait=$((wait * 2 > 300 ? 300 : wait * 2))
  done

  check=dravoip-kind-node-check-$$
  echo "$check" >>"$work/containers"
  "$rt" run --rm --name "$check" --memory=16g --memory-swap=16g --network none \
    --entrypoint kubectl "$temp" version --client -o json >"$work/client.json"
  if ! jq -e --arg v "$version" --arg c "$commit" \
    '.clientVersion.gitVersion == $v and .clientVersion.gitCommit == $c' "$work/client.json" >/dev/null; then
    echo "build-node-image.sh: kubectl in $temp is not $version ($commit)" >&2
    exit 1
  fi
  "$rt" tag "$temp" "$image"
  tagged=1

  # IDs without docker's sha256: prefix, as podman prints them.
  image_id=$("$rt" image inspect --format '{{.Id}}' "$image")
  base_id=$("$rt" image inspect --format '{{.Id}}' "$base")
  image_id=${image_id#sha256:} base_id=${base_id#sha256:}
  # CI's image (docker) is only checked: not saved, and only its ID kept.
  if [[ $runtime == podman ]]; then
    digest=$("$rt" image inspect --format '{{.Digest}}' "$image")
    "$rt" save --format docker-archive --output "$work/$archive" "$image"
    sum=$(sha256sum "$work/$archive")
    kept=(--arg digest "$digest" --arg archive "$archive" --arg archivePath "$host/$archive"
      --arg archiveSHA256 "${sum%% *}")
  fi
  jq -n --arg kind "$kind" --arg runtime "$runtime" --arg platform linux/amd64 --arg version "$version" \
    --arg commit "$commit" --arg url "$url" --arg sha256 "$sha256" --arg sha512 "$sha512" \
    --arg base "$base" --arg baseID "$base_id" --arg image "$image" --arg imageID "$image_id" \
    "${kept[@]}" --arg started "$started" --argjson seconds "$seconds" '$ARGS.named' >"$work/node-image.json"
  lock_host
  if [[ $runtime == podman ]]; then mv "$work/$archive" "$host/"; fi
  mv "$work/node-image.json" "$host/"
  keep "$host" "$out"
  "$rt" rmi "$temp" >/dev/null
  temp=''
}

# Sourcing defines the functions only, for build-node-image_test.sh.
if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  main "$@"
fi
