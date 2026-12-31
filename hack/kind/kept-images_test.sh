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

# Usage: hack/kind/kept-images_test.sh
#
# Runs hack/kind/kept-images.sh in a repository of its own with build
# scripts that only write records and a fake podman and docker, whose
# load gives an image the ID FAKE_ID, or else the ID its record has, and
# whose image inspect fails when FAKE_ID is none. docker prints sha256:
# before an ID and its node image build keeps no archive. The RTPengine
# build fails when FAKE_BUILD_FAIL is set and the Helm download when
# FAKE_HELM_FAIL is, and git ls-tree fails when FAKE_GIT is fail and
# lists nothing when it is empty. Set VERBOSE=1 to print passing checks
# too.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# shellcheck source=hack/lib/selftest.sh
source "$hack/../lib/selftest.sh"
rc=0 err=
tree=$tmp/tree kept=$tmp/kept
export FAKE_LOG=$tmp/log FAKE_ID=''
unset CONTAINER_RUNTIME

mkdir -p "$tree/hack/kind" "$tree/images/rtpengine" "$tmp/bin"
cp "$hack/kept-images.sh" "$tree/hack/kind/"
echo 'FROM base' >"$tree/images/rtpengine/Containerfile"
cat >"$tree/hack/kind/build-node-image.sh" <<'FAKE'
#!/usr/bin/env bash
if [[ ${CONTAINER_RUNTIME:-podman} == docker ]]; then
  echo '{"image": "localhost/dra-voip/kind-node:v1", "imageID": "id-node"}' >"$1/node-image.json"
  exit
fi
echo node >"$1/node.tar"
sum=$(sha256sum <"$1/node.tar")
jq -n --arg sum "${sum%% *}" '{image: "localhost/dra-voip/kind-node:v1", imageID: "id-node", archive: "node.tar", archiveSHA256: $sum}' >"$1/node-image.json"
FAKE
cat >"$tree/hack/build-images.sh" <<'FAKE'
#!/usr/bin/env bash
[[ -z ${FAKE_BUILD_FAIL:-} ]] || exit 1
mkdir -p "$(dirname "$0")/../_output/images"
echo '{"image": "localhost/dra-voip/rtpengine:mr1", "imageID": "id-rtpengine"}' >"$(dirname "$0")/../_output/images/$1.json"
FAKE
: >"$tree/hack/build-inputs_test.sh"
cat >"$tree/hack/fetch-helm.sh" <<'FAKE'
#!/usr/bin/env bash
[[ -z ${FAKE_HELM_FAIL:-} ]] || exit 1
mkdir -p "$1" && echo helm >"$1/fetched"
FAKE
cat >"$tmp/bin/podman" <<'FAKE'
#!/usr/bin/env bash
echo "${0##*/} $*" >>"$FAKE_LOG"
id=
[[ ${0##*/} != docker ]] || id=sha256:
case $1 in
  # An archive holds its image's name.
  save) echo "${*: -1}" >"${*: -2:1}" ;;
  load) cp "$3" "$FAKE_LOG.loaded" ;;
  image)
    [[ $FAKE_ID != none ]] || exit 1
    n=rtpengine
    grep -q node "$FAKE_LOG.loaded" && n=node
    echo "$id${FAKE_ID:-id-$n}"
    ;;
esac
FAKE
cp "$tmp/bin/podman" "$tmp/bin/docker"
cat >"$tmp/bin/git" <<FAKE
#!/usr/bin/env bash
if [[ \${FAKE_GIT:-} && \$* == *ls-tree* ]]; then
  [[ \$FAKE_GIT == empty ]]
  exit
fi
exec $(command -v git) "\$@"
FAKE
chmod +x "$tmp"/bin/* "$tree"/hack/*.sh "$tree"/hack/kind/*.sh
echo _output >"$tree/.gitignore"
git -C "$tree" init -q
commit() { git -C "$tree" add -A && git -C "$tree" -c user.name=t -c user.email=t@example.invalid commit -q -m t; }
commit

run() { # ARGS...
  rm -f "$FAKE_LOG" "$FAKE_LOG.loaded"
  rm -rf "$tree/_output"
  rc=0
  PATH=$tmp/bin:$PATH "$tree/hack/kind/kept-images.sh" "$@" >"$tmp/stdout" 2>"$tmp/err" || rc=$?
  err=$(<"$tmp/err")
}
# detail: what check prints under a fail.
detail() { echo "rc=$rc"; printf '%s\n' "$err"; }
has() { grep -qF -- "$1" <<<"$err"; }
calls() { [[ $(grep -c -- "$1" "$FAKE_LOG" 2>/dev/null) -eq $2 ]]; }
took() { [[ $(xargs <"$tmp/stdout") == "$1" ]]; }

run keep "$kept"
check "keep succeeds" test "$rc" -eq 0
check "keep saves RTPengine's image" calls "^podman save --format docker-archive --output $kept/rtpengine/rtpengine.tar localhost/dra-voip/rtpengine:mr1\$" 1
check "keep keeps both records" test -s "$kept/kind-node/node-image.json" -a -s "$kept/rtpengine/rtpengine.json"
check "keep fetches Helm" test -s "$kept/helm/fetched"
check "keep writes a hash and the runtime for each image" test "$(cut -d' ' -f1,3 "$kept/inputs" | xargs)" == "kind-node podman rtpengine podman"

run take "$kept"
check "take succeeds" test "$rc" -eq 0
check "take prints both images" took "kind-node rtpengine"
check "take loads both archives" calls '^podman load --input ' 2
check "take copies RTPengine's record" cmp -s "$kept/rtpengine/rtpengine.json" "$tree/_output/images/rtpengine.json"
check "take removes no image" calls '^podman rmi ' 0

# inputs can match while a refresh left the node record broken.
rec=$kept/kind-node/node-image.json
mv "$rec" "$rec.good"
for bad in missing truncated empty; do
  case $bad in
    truncated) echo '{' >"$rec" ;;
    empty) : >"$rec" ;;
  esac
  run take "$kept"
  check "a $bad node record does not fail take" test "$rc" -eq 0
  check "a $bad node record takes only RTPengine" took "rtpengine"
  check "a $bad node record loads only RTPengine" calls '^podman load --input ' 1
done
mv "$rec.good" "$rec"

cp "$kept/inputs" "$tmp/inputs"
FAKE_HELM_FAIL=1 run keep "$kept"
check "a failed Helm download fails keep" test "$rc" -ne 0
check "a failed Helm download leaves the kept images" cmp -s "$tmp/inputs" "$kept/inputs"

run take "$tmp/none"
check "take without the directory succeeds" test "$rc" -eq 0
check "take without the directory prints nothing" took ""
check "take without the directory loads nothing" test ! -e "$FAKE_LOG"

FAKE_ID=other run take "$kept"
check "an image loaded under another ID is not taken" took ""
check "an image loaded under another ID is named" has "loads localhost/dra-voip/kind-node:v1 as other, not the imageID of $kept/kind-node/node-image.json"
check "an image loaded under another ID is removed" calls '^podman rmi localhost/dra-voip/' 2
check "another ID copies no record" test ! -e "$tree/_output/images/rtpengine.json"

FAKE_ID=none run take "$kept"
check "an image that cannot be inspected after the load is not taken" took ""
check "an image that cannot be inspected after the load is removed" calls '^podman rmi localhost/dra-voip/' 2

CONTAINER_RUNTIME=docker run take "$kept"
check "another runtime takes nothing" took ""
check "another runtime is told why" has "$kept has no kind-node that docker built from the files of HEAD"
check "another runtime loads nothing" calls ' load ' 0

echo changed >>"$kept/kind-node/node.tar"
run take "$kept"
check "a changed node archive is not taken" took "rtpengine"
check "a changed node archive is named" has "the archive of $kept/kind-node/node-image.json has SHA-256 "
check "a changed node archive is not loaded" calls '^podman load --input ' 1

# A commit that changes a file RTPengine is built from.
run keep "$kept"
echo 'RUN true' >>"$tree/images/rtpengine/Containerfile"
commit
run take "$kept"
check "RTPengine of other files is not taken" took "kind-node"
check "RTPengine of other files is named" has "$kept has no rtpengine that podman built from the files of HEAD"
check "RTPengine of other files is not loaded" calls '^podman load --input ' 1
echo '# changed' >>"$tree/hack/kind/build-node-image.sh"
commit
run take "$kept"
check "a node image of another script is not taken" took ""

# Each other file RTPengine is built from.
for f in hack/build-images.sh hack/build-inputs_test.sh; do
  run keep "$kept"
  echo '# changed' >>"$tree/$f"
  commit
  run take "$kept"
  check "RTPengine of another $f is not taken" took "kind-node"
done

# keep builds from the working tree, so it must be HEAD's.
rm -rf "$kept"
echo 'RUN false' >>"$tree/images/rtpengine/Containerfile"
run keep "$kept"
check "keep refuses a changed build file" test "$rc" -ne 0
check "keep names the changed build file" has " M images/rtpengine/Containerfile"
check "keep of a changed tree writes no inputs" test ! -e "$kept/inputs"
git -C "$tree" checkout -q -- images/rtpengine/Containerfile
: >"$tree/images/rtpengine/new.patch"
run keep "$kept"
check "keep refuses an untracked build file" has "?? images/rtpengine/new.patch"
check "keep of an untracked file writes no inputs" test ! -e "$kept/inputs"
rm "$tree/images/rtpengine/new.patch"
run keep "$kept"
FAKE_BUILD_FAIL=1 run keep "$kept"
check "keep fails when a build fails" test "$rc" -ne 0
check "keep that fails in a build leaves no older inputs" test ! -e "$kept/inputs"

# Lines that match the hash of no file and of an empty listing.
run keep "$kept"
empty=$(sha256sum <<<'' | cut -d' ' -f1)
printf '%s\n' "kind-node  podman" "kind-node $empty podman" "rtpengine  podman" "rtpengine $empty podman" >"$kept/inputs"
for g in fail empty; do
  FAKE_GIT=$g run take "$kept"
  check "take with FAKE_GIT=$g takes nothing" took ""
  check "take with FAKE_GIT=$g is told why" has "$kept has no kind-node that podman built from the files of HEAD"
done

# A git that cannot list HEAD's files.
run keep "$kept"
mv "$tree/.git" "$tree/.git.away"
run take "$kept"
check "take without a readable HEAD takes nothing" took ""
check "take without a readable HEAD loads nothing" calls ' load ' 0
rm -rf "$kept"
run keep "$kept"
check "keep without a readable HEAD fails" test "$rc" -ne 0
check "keep without a readable HEAD writes no inputs" test ! -e "$kept/inputs"
mv "$tree/.git.away" "$tree/.git"

export CONTAINER_RUNTIME=docker
run keep "$kept"
check "keep with docker succeeds" test "$rc" -eq 0
check "keep with docker saves the node image itself" calls "^docker save --output $kept/kind-node/kind-node.tar localhost/dra-voip/kind-node:v1\$" 1
check "keep with docker records docker" test "$(cut -d' ' -f3 "$kept/inputs" | xargs)" == "docker docker"
check "keep with docker runs no podman" calls '^podman ' 0
run take "$kept"
check "take with docker takes both by docker's prefixed IDs" took "kind-node rtpengine"
unset CONTAINER_RUNTIME

run take
check "take without a directory is a wrong usage" test "$rc" -eq 2
CONTAINER_RUNTIME=crio run take "$kept"
check "other runtimes are refused" has "CONTAINER_RUNTIME must be podman or docker, not crio"

if ((fails)); then
  echo "kept-images_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "kept-images_test: $passes checks passed"
