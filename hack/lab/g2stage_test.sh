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

# g2stage_test.sh checks g2stage.sh in a clone of a few files, with fakes
# of podman, make, go, curl, hack/fetch-helm.sh and hack/build-images.sh: its refusals, and a whole
# stage.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
# shellcheck source=hack/lib/selftest.sh
source "$root/hack/lib/selftest.sh"
C=$T/clone
mkdir -p "$C/hack/lab" "$C/deployments/helm/dra-voip" "$T/bin"
cp "$root/hack/lab/g2stage.sh" "$C/hack/lab/"
mkdir -p "$C/test/e2e/g2"
cp "$root/test/e2e/g2/gatefault-image.sh" "$C/test/e2e/g2/"
echo hold >"$C/test/e2e/g2/gatefault-hold.sh"
mkdir -p "$C/test/e2e/g2/m04"
echo m04lab >"$C/test/e2e/g2/m04/m04lab.sh"
mkdir -p "$C/test/e2e/g2/load"
for f in uac uas; do echo "$f" >"$C/test/e2e/g2/load/$f.xml"; done
mkdir -p "$C/images/rtpengine"
cp "$root/images/rtpengine/Containerfile" "$C/images/rtpengine/"
for f in g2path lib previous-logs relayident d11; do echo "echo $f" >"$C/hack/lab/$f.sh"; done
mkdir -p "$C/test/e2e/g1/cmd/observer"
echo '[Unit]' >"$C/test/e2e/g1/cmd/observer/dra-voip-observer.service"
printf 'images:\n  postgres: docker.io/library/postgres:17.12-alpine@sha256:69ba\n' >"$C/deployments/helm/dra-voip/values.yaml"
echo _output/ >"$C/.gitignore"
cat >"$C/hack/build-images.sh" <<'SH'
#!/bin/bash
mkdir -p _output/images
for n in "$@"; do printf '{"image": "localhost/dra-voip/%s:abc"}\n' "$n" >"_output/images/$n.json"; done
SH
mkdir -p "$C/deployments/baselines"
sum() { sha256sum <<<"$1" | cut -d' ' -f1; }
sed -e "s/^kv_sha256=.*/kv_sha256=$(sum chart)/" -e "s/^metallb_sha256=.*/metallb_sha256=$(sum manifest)/" \
  "$root/deployments/baselines/pins.sh" >"$C/deployments/baselines/pins.sh"
cat >"$C/hack/fetch-helm.sh" <<'SH'
#!/bin/bash
mkdir -p _output/helm/v4.3.3
printf '%s\n' '#!/bin/bash' 'echo "${CHART:-chart}" >"${!#}/kubevoip-0.6.8.tgz"' >_output/helm/v4.3.3/helm
chmod +x _output/helm/v4.3.3/helm
echo _output/helm
SH
chmod +x "$C/hack/build-images.sh" "$C/hack/fetch-helm.sh"
# podman save writes the image's name, build keeps the Containerfile, and
# run prints RTPengine's version; the others log their arguments.
cat >"$T/bin/podman" <<'SH'
#!/bin/bash
echo "podman $*" >>"$PODMAN_LOG"
[[ $1 == save ]] && echo "$6" >"$5"
[[ $1 == build && " $* " == *" -f - "* ]] && cat >"${PODMAN_LOG%/*}/stdin-containerfile"
[[ $1 == build && -f ${!#}/Containerfile ]] && cat "${!#}/Containerfile" >>"${PODMAN_LOG%/*}/containerfiles"
[[ $1 != run ]] || echo "${VERSION:-Version: mr26.0.1.33 git-157a endpoint-learning=delayed}"
exit 0
SH
cat >"$T/bin/curl" <<'SH'
#!/bin/bash
while [[ $1 != -o ]]; do shift; done
echo manifest >"$2"
SH
cat >"$T/bin/make" <<'SH'
#!/bin/bash
[[ $1 == lab-tools ]] || exit 1
mkdir -p _output/lab/bin
for b in g0run labctl probe resp; do echo "$b" >"_output/lab/bin/$b"; done
[[ -z ${MOVE_HEAD:-} ]] || git -c user.name=t -c user.email=t@t commit -q --allow-empty -m moved
[[ -z ${CHANGE:-} ]] || echo change >>"$CHANGE"
SH
# go build writes each package's path to its binary, in -o's directory or
# file; go version prints the build tags, and for voip-relay the commit
# that gatefault-image.sh wants.
cat >"$T/bin/go" <<'SH'
#!/bin/bash
echo "go CGO_ENABLED=${CGO_ENABLED:-} $*" >>"$GO_LOG"
case $1 in
build | test)
  while [[ $1 != -o ]]; do shift; done
  o=$2
  for p in "${@:3}"; do if [[ $o == */ ]]; then echo "$p" >"$o/${p##*/}"; else echo "$p" >"$o"; fi; done ;;
version)
  echo "build -tags=dravoip_faults"
  [[ $3 != voip-relay ]] || printf '\tbuild\tvcs.revision=%s\n\tbuild\tvcs.modified=false\n' "$(git rev-parse HEAD)" ;;
*) exit 1 ;;
esac
SH
chmod +x "$T/bin/"*
git -C "$C" init -q --object-format=sha256
git -C "$C" add -A
git -C "$C" -c user.name=t -c user.email=t@t commit -q -m t

# stage [ARG...] runs the clone's g2stage.sh and puts its exit status in rc.
stage() {
  rc=0
  (cd "$C" && env -u CGO_ENABLED PATH="$T/bin:$PATH" PODMAN_LOG="$T/podman.log" GO_LOG="$T/go.log" timeout -k 5 60 hack/lab/g2stage.sh "$@") >"$T/out" 2>&1 || rc=$?
}

stage
if ! { ((rc == 2)) && grep -q '^usage: g2stage.sh' "$T/out"; }; then fail "no STAGE: exit $rc, $(cat "$T/out")"; fi
echo change >>"$C/hack/lab/g2path.sh"
stage "$T/s"
if ! { ((rc == 2)) && grep -q 'has changes' "$T/out" && [[ ! -e $T/s ]]; }; then fail "changed tree: exit $rc, $(cat "$T/out")"; fi
git -C "$C" checkout -q hack/lab/g2path.sh
# When git status fails, whether the tree has changes is unknown.
echo bad >"$T/index"
GIT_INDEX_FILE=$T/index stage "$T/s"
if ! { ((rc != 0)) && grep -q 'index file' "$T/out" && [[ ! -e $T/s ]]; }; then fail "git status fails: exit $rc, $(cat "$T/out")"; fi
rm -rf "$T/s"
git -C "$C" worktree add -q "$T/wt"
(cd "$T/wt" && PATH=$T/bin:$PATH timeout -k 5 60 hack/lab/g2stage.sh "$T/s") >"$T/out" 2>&1 && rc=0 || rc=$?
if ! { ((rc == 2)) && grep -q 'not a directory' "$T/out"; }; then fail "worktree without -check: exit $rc, $(cat "$T/out")"; fi

stage "$T/s"
((rc == 0)) || fail "a stage: exit $rc, $(cat "$T/out")"
S=$T/s
for f in images/dra-voip-node.oci.tar images/dra-voip-node-faults.oci.tar images/voip-kamailio-executor.oci.tar images/postgres.oci.tar \
  voip-relay.json dra-voip-node-faults.buildinfo chart/values.yaml g2path.sh lib.sh previous-logs.sh relayident.sh d11.sh bin/g0run bin/probe bin/manifests bin/nftrules \
  bin/path bin/prepare bin/observer bin/dra-voip-observer.service bin/ngsend; do
  [[ -s $S/$f ]] || fail "stage has no $f"
done
# The handover sequences that x03seqlab.sh runs on cp.
[[ $(cat "$S/bin/kamailiocfg.test" 2>/dev/null) == ./test/media/kamailiocfg ]] || fail "bin/kamailiocfg.test is $(cat "$S/bin/kamailiocfg.test" 2>&1)"
grep -q '^go CGO_ENABLED=0 test -c -tags g0a ' "$T/go.log" || fail "no test build: $(cat "$T/go.log")"
# The NG sender that L5's m18.sh runs on cp, built from the stage's commit.
[[ $(cat "$S/bin/ngsend") == ./test/media/cmd/ngsend ]] || fail "bin/ngsend is $(cat "$S/bin/ngsend")"
# M04's lab driver adds a block with dra-voip-plan and plans and judges with m04.
[[ $(cat "$S/bin/m04") == ./test/e2e/g2/m04/cmd/m04 ]] || fail "bin/m04 is $(cat "$S/bin/m04")"
[[ $(cat "$S/bin/dra-voip-plan") == ./cmd/dra-voip-plan ]] || fail "bin/dra-voip-plan is $(cat "$S/bin/dra-voip-plan")"
[[ $(cat "$S/m04lab.sh" 2>/dev/null) == m04lab ]] || fail "the stage has no m04lab.sh"
[[ $(cat "$S/load/uac.xml" "$S/load/uas.xml" 2>&1) == $'uac\nuas' ]] || fail "the stage has not the scenarios of M04's load: $(ls "$S/load" 2>&1)"
# The gate fault cases' lab driver runs the hold helper on a worker and
# arms and judges with gatefault.
[[ $(cat "$S/gatefault-hold.sh" 2>/dev/null) == hold ]] || fail "the stage has no gatefault-hold.sh"
[[ $(cat "$S/bin/gatefault" 2>/dev/null) == ./test/e2e/g2/gatefault/cmd/gatefault ]] || fail "bin/gatefault is $(cat "$S/bin/gatefault" 2>&1)"
# X04's lab driver takes its steps from x04 and starts its UAs with sipua.
[[ $(cat "$S/bin/x04" 2>/dev/null) == ./test/e2e/g2/x04/cmd/x04 ]] || fail "bin/x04 is $(cat "$S/bin/x04" 2>&1)"
[[ $(cat "$S/bin/sipua" 2>/dev/null) == ./test/media/cmd/sipua ]] || fail "bin/sipua is $(cat "$S/bin/sipua" 2>&1)"
# N02's repair moves the media ports with ingress.
[[ $(cat "$S/bin/ingress" 2>/dev/null) == ./test/media/cmd/ingress ]] || fail "bin/ingress is $(cat "$S/bin/ingress" 2>&1)"
# The scripted G2 cases' lab driver will place its UAs with sipcase lab.
[[ $(cat "$S/bin/sipcase" 2>/dev/null) == ./test/e2e/g2/sipcase ]] || fail "bin/sipcase is $(cat "$S/bin/sipcase" 2>&1)"
[[ $(cat "$S/commit") == $(git -C "$C" rev-parse HEAD) ]] || fail "commit $(cat "$S/commit")"
if ! { grep -qx 'POSTGRES=localhost/dra-voip/postgres:17.12-alpine' "$S/images.env" && grep -qx 'RELAY=localhost/dra-voip/voip-relay:abc' "$S/images.env"; }; then fail "images.env: $(cat "$S/images.env")"; fi
[[ $(cat "$S/images/postgres.oci.tar") == localhost/dra-voip/postgres:17.12-alpine ]] || fail "postgres archive of $(cat "$S/images/postgres.oci.tar")"
# Without -rollback and -delayed no RTPengine is built.
if [[ -e $C/_output/images/rtpengine-26.3.json || -e $S/images-rollback ]] || grep -q ROLLBACK "$S/images.env"; then fail "RTPengine 26.3 in a stage without -rollback: $(cat "$S/images.env")"; fi
if [[ -e $C/_output/images/rtpengine.json || -e $S/images-delayed ]] || grep -q DELAYED "$S/images.env"; then fail "RTPengine in a stage without -delayed: $(cat "$S/images.env")"; fi
# The fault builds of dra-voip-node, as d11.sh and g3.sh's faults take it,
# and of the executor.
for n in dra-voip-node voip-kamailio-executor; do
  v=NODE_FAULTS
  [[ $n == dra-voip-node ]] || v=EXECUTOR_FAULTS
  grep -qx "$v=localhost/dra-voip/$n:faults" "$S/images.env" || fail "images.env: $(cat "$S/images.env")"
  [[ $(cat "$S/images/$n-faults.oci.tar") == "localhost/dra-voip/$n:faults" && -s $S/$n-faults.buildinfo ]] ||
    fail "faults archive of $(cat "$S/images/$n-faults.oci.tar")"
  grep -q "^go CGO_ENABLED=0 build -tags dravoip_faults -trimpath -o .* ./cmd/$n\$" "$T/go.log" || fail "no fault build of $n: $(cat "$T/go.log")"
  [[ $(cat "$C/_output/g2stage-faults/$n/Containerfile") == "FROM localhost/dra-voip/$n:abc"$'\n'"COPY $n /usr/local/bin/$n" ]] ||
    fail "the faults image of $n: $(cat "$C/_output/g2stage-faults/$n/Containerfile")"
  grep -q "podman build .*-t localhost/dra-voip/$n:faults" "$T/podman.log" || fail "no faults image of $n: $(cat "$T/podman.log")"
done
# The relay's fault build, as gatefault-image.sh makes it for the gate
# fault cases on kind, with its binary and sbom.txt for their judge.
relayf=localhost/dra-voip/voip-relay-faults:$(git -C "$C" rev-parse HEAD | cut -c1-12)
grep -qx "RELAY_FAULTS=$relayf" "$S/images.env" || fail "images.env: $(cat "$S/images.env")"
[[ $(cat "$S/images/voip-relay-faults.oci.tar" 2>/dev/null) == "$relayf" ]] || fail "no relay faults archive of $relayf"
grep -q '^go CGO_ENABLED=0 build -tags dravoip_faults -trimpath -o .* ./cmd/voip-relay$' "$T/go.log" || fail "no relay fault build: $(cat "$T/go.log")"
grep -q "podman build -q -t $relayf -f - .*" "$T/podman.log" || fail "no relay faults image: $(cat "$T/podman.log")"
[[ $(head -1 "$T/stdin-containerfile" 2>/dev/null) == "FROM localhost/dra-voip/voip-relay:abc" ]] ||
  fail "the relay faults image is not on RELAY: $(cat "$T/stdin-containerfile" 2>&1)"
if ! { [[ $(cat "$S/relay-faults/voip-relay" 2>/dev/null) == ./cmd/voip-relay ]] && grep -q vcs.revision "$S/relay-faults/sbom.txt"; }; then
  fail "the stage has not the relay fault build's voip-relay and sbom.txt"
fi
# SIPp's image, not among those that every node imports.
[[ $(cat "$S/sipp/sipp.oci.tar" 2>/dev/null) == localhost/dra-voip/sipp:abc && -s $S/sipp/sipp.json && ! -e $S/images/sipp.oci.tar ]] ||
  fail "the stage has no SIPp image of its own: $(ls "$S/sipp" "$S/images" 2>&1)"
grep -q 'podman untag localhost/dra-voip/postgres:17.12-alpine' "$T/podman.log" || fail "the postgres tag stays: $(cat "$T/podman.log")"
# SHA256SUMS lists every file but itself, and holds.
(cd "$S" && sha256sum --quiet -c SHA256SUMS) || fail "SHA256SUMS does not hold"
n=$(find "$S" -type f ! -name SHA256SUMS | wc -l)
(($(wc -l <"$S/SHA256SUMS") == n)) || fail "SHA256SUMS lists $(wc -l <"$S/SHA256SUMS") of $n files"
stage "$T/s"
if ! { ((rc == 2)) && grep -q 'exists' "$T/out"; }; then fail "existing STAGE: exit $rc, $(cat "$T/out")"; fi
MOVE_HEAD=1 stage "$T/moved"
if ! { ((rc == 2)) && grep -q 'HEAD moved' "$T/out" && [[ ! -e $T/moved ]]; }; then fail "HEAD moved in the build: exit $rc, $(cat "$T/out")"; fi
for f in hack/lab/g2path.sh hack/lab/new.go; do
  CHANGE=$f stage "$T/${f##*/}"
  if ! { ((rc == 2)) && grep -q "has changes after" "$T/out" && grep -q "$f" "$T/out" && [[ ! -e $T/${f##*/} ]]; }; then
    fail "$f changed in the build: exit $rc, $(cat "$T/out")"
  fi
  git -C "$C" checkout -q .
  rm -f "$C/hack/lab/new.go"
done

# With it the stage holds the image outside images/, whose archives every
# install loads.
S=$T/rollback
stage -check -rollback "$S"
((rc == 0)) || fail "-rollback: exit $rc, $(cat "$T/out")"
grep -qx 'RTPENGINE_ROLLBACK=localhost/dra-voip/rtpengine-26.3:abc' "$S/images.env" || fail "-rollback: images.env: $(cat "$S/images.env")"
[[ $(cat "$S/images-rollback/rtpengine-26.3.oci.tar" 2>/dev/null) == localhost/dra-voip/rtpengine-26.3:abc ]] || fail "-rollback: no archive of RTPengine 26.3"
grep -q 'images-rollback/rtpengine-26.3.oci.tar$' "$S/SHA256SUMS" || fail "-rollback: SHA256SUMS lacks RTPengine 26.3"
if ls "$S"/images/rtpengine* >/dev/null 2>&1; then fail "-rollback: images/ holds RTPengine: $(ls "$S/images")"; fi
if [[ -e $S/images-baseline ]] || grep -q BASELINE "$S/images.env"; then fail "baseline builds in a stage without -baseline: $(cat "$S/images.env")"; fi

# So it does the baseline builds, each on its release image.
S=$T/baseline
stage -check -baseline "$S"
((rc == 0)) || fail "-baseline: exit $rc, $(cat "$T/out")"
for v in NODE=dra-voip-node CONTROLLER=voip-controller RELAY=voip-relay; do
  n=${v#*=} name=localhost/dra-voip/${v#*=}:baseline
  grep -qx "${v%=*}_BASELINE=$name" "$S/images.env" || fail "-baseline: images.env: $(cat "$S/images.env")"
  [[ $(cat "$S/images-baseline/$n.oci.tar" 2>/dev/null) == "$name" ]] || fail "-baseline: no archive of $name"
  [[ -s $S/images-baseline/$n.buildinfo ]] || fail "-baseline: no buildinfo of $n"
  grep -q "^go CGO_ENABLED=0 build -tags dravoip_baseline -trimpath -o .*/$n ./cmd/$n\$" "$T/go.log" || fail "-baseline: $n not built: $(cat "$T/go.log")"
  grep -qx "FROM localhost/dra-voip/$n:abc" "$T/containerfiles" || fail "-baseline: $n is not on its release image: $(cat "$T/containerfiles")"
done
if [[ -e $S/images-kubevoip || -e $S/kubevoip ]]; then fail "KubeVoIP in a stage without -kubevoip"; fi
if ls "$S"/images/*baseline* >/dev/null 2>&1; then fail "-baseline: images/ holds a baseline build: $(ls "$S/images")"; fi

# With -delayed it holds an RTPengine from the image's Containerfile that
# differs only in the default compiled in and the version.
S=$T/delayed
stage -check -delayed "$S"
((rc == 0)) || fail "-delayed: exit $rc, $(cat "$T/out")"
grep -qx 'RTPENGINE_DELAYED=localhost/dra-voip/rtpengine-delayed:mr26.0.1.33' "$S/images.env" || fail "-delayed: images.env: $(cat "$S/images.env")"
[[ $(cat "$S/images-delayed/rtpengine-delayed.oci.tar" 2>/dev/null) == localhost/dra-voip/rtpengine-delayed:mr26.0.1.33 ]] || fail "-delayed: no archive of the image"
F=$C/_output/g2stage-delayed/Containerfile
cat >"$T/lines" <<'EOF'
 && sed -i 's/endpoint_learning el_config = EL_HEURISTIC;/endpoint_learning el_config = EL_DELAYED;/' main.c \
 && grep -q 'endpoint_learning el_config = EL_DELAYED;' main.c \
 && RTPENGINE_COMMIT="${RTPENGINE_COMMIT} endpoint-learning=delayed" \
EOF
# shellcheck disable=SC1003 # the line ends with a backslash
awk -v lines="$T/lines" '{print} $0 == "RUN cd daemon \\" {while ((getline l <lines) > 0) print l}' "$C/images/rtpengine/Containerfile" |
  diff - "$F" >"$T/diff" || fail "-delayed: Containerfile: $(cat "$T/diff")"
grep -q '^podman run .* localhost/dra-voip/rtpengine-delayed:mr26.0.1.33 rtpengine --version$' "$T/podman.log" ||
  fail "-delayed: the version is not that of the image: $(grep '^podman run' "$T/podman.log")"
VERSION='Version: mr26.0.1.33 git-157a' stage -check -delayed "$T/heuristic"
if ! { ((rc != 0)) && grep -q 'not with delayed learning' "$T/out"; }; then fail "-delayed, an image without it: exit $rc, $(cat "$T/out")"; fi

# And KubeVoIP's and MetalLB's images, under names that the lab keeps, with
# the chart and the manifest that pins.sh pins.
S=$T/kubevoip
stage -check -kubevoip "$S"
((rc == 0)) || fail "-kubevoip: exit $rc, $(cat "$T/out")"
for n in kubevoip-kubevoip:v0.6.8 kubevoip-kubevoip-kamailio:v0.5.0 kubevoip-kubevoip-rtpengine:v0.5.0 metallb-controller:v0.16.2 metallb-speaker:v0.16.2; do
  [[ $(cat "$S/images-kubevoip/${n%:*}.oci.tar" 2>/dev/null) == "localhost/dra-voip/$n" ]] || fail "-kubevoip: no archive of $n"
done
grep -q 'podman tag ghcr.io/kubevoip/kubevoip-rtpengine:v0.5.0@sha256:.* localhost/dra-voip/kubevoip-kubevoip-rtpengine:v0.5.0$' "$T/podman.log" || fail "-kubevoip: not the pinned RTPengine: $(cat "$T/podman.log")"
[[ $(cat "$S/kubevoip/kubevoip-0.6.8.tgz" "$S/kubevoip/metallb-native.yaml") == $'chart\nmanifest' ]] || fail "-kubevoip: $(ls "$S/kubevoip")"
CHART=other stage -check -kubevoip "$T/other"
if ((rc == 0)) || [[ -e $T/other/SHA256SUMS ]]; then fail "-kubevoip: a stage with another chart: exit $rc"; fi

# With -base it also holds the build of another commit, from a clone at
# that commit, under names that images/ does not have.
base=$(git -C "$C" rev-parse HEAD)
echo new >"$C/deployments/helm/dra-voip/new"
sed -i 's/:abc/:def/' "$C/hack/build-images.sh"
git -C "$C" add -A
git -C "$C" -c user.name=t -c user.email=t@t commit -qm next
S=$T/base
stage -check -base "$base" "$S"
((rc == 0)) || fail "-base: exit $rc, $(cat "$T/out")"
for n in NODE=dra-voip-node CONTROLLER=voip-controller RELAY=voip-relay EXECUTOR=voip-kamailio-executor; do
  image=${n#*=}
  grep -qx "${n%%=*}=localhost/dra-voip/$image:abc" "$S/images-base.env" || fail "-base: images-base.env: $(cat "$S/images-base.env")"
  grep -qx "${n%%=*}=localhost/dra-voip/$image:def" "$S/images.env" || fail "-base: images.env: $(cat "$S/images.env")"
  [[ $(cat "$S/images-base/base-$image.oci.tar" 2>/dev/null) == "localhost/dra-voip/$image:abc" ]] || fail "-base: no archive of the base's $image"
done
[[ $(cat "$S/commit-base") == "$base" && ! -e $S/chart-base/new && -e $S/chart/new ]] || fail "-base: commit-base $(cat "$S/commit-base"), $(ls "$S/chart-base")"
grep -q 'images-base/base-voip-relay.oci.tar$' "$S/SHA256SUMS" || fail "-base: SHA256SUMS lacks the base's images"
stage -check -base HEAD "$T/same"
if ! { ((rc == 2)) && [[ ! -e $T/same ]]; }; then fail "-base HEAD: exit $rc, $(cat "$T/out")"; fi

((fails == 0)) || exit 1
echo "g2stage_test: ok"
