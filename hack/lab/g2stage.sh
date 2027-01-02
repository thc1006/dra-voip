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

# g2stage.sh makes the stage that hack/lab/g2path.sh, d11.sh and the G3
# runner's g3.sh take, from HEAD of the clone it is run in, which must
# have no changes and keep its HEAD until the stage is made.
#
#   g2stage.sh [-check] [-rollback] [-baseline] [-delayed] [-kubevoip] [-base COMMIT] STAGE
#
# STAGE, which must not exist, gets images/*.oci.tar of dra-voip-node,
# its dravoip_faults build, voip-controller, voip-relay, its
# dravoip_faults build from test/e2e/g2/gatefault-image.sh,
# voip-kamailio-executor, its dravoip_faults build and the chart's
# PostgreSQL under the names images.env lists, each Go image's build
# record, the buildinfo of the node's and the executor's fault build, the
# relay fault build's voip-relay and sbom.txt in relay-faults/,
# SIPp's image and its record in sipp/, which only the load
# case takes to its UA VMs, chart/, g2path.sh, lib.sh, previous-logs.sh,
# relayident.sh, d11.sh, gatefault-hold.sh, m04lab.sh, SIPp's two scenarios
# for M04's load in load/, commit, and bin/
# with manifests, nftrules, path, prepare, observer and its unit, ngsend, m04,
# dra-voip-plan, gatefault, x04, sipua, ingress, sipcase, and the lab tools of
# make lab-tools: g0run and the tools it runs from its own directory.
# SHA256SUMS, written last, lists every other file. A formal stage comes
# from a clone whose .git is a directory; -check also takes a git
# worktree, where Go records the commit in a binary too. -rollback also
# builds RTPengine 26.3 for g3.sh's option rollback, into images-rollback/
# with its name in images.env. -baseline also puts the dravoip_baseline
# builds of dra-voip-node, voip-controller and voip-relay, for B01, into
# images-baseline/ with each one's buildinfo, and their names in
# images.env. -delayed does as -rollback with RTPengine mr26.0.1.33
# compiled with delayed endpoint learning as its default, for
# learning-delayed, into images-delayed/. -kubevoip also puts what g3.sh's
# option kubevoip installs for B02 and B03 into images-kubevoip/ and
# kubevoip/: the images, chart and manifest of
# deployments/baselines/pins.sh. -base also builds the
# dra-voip-node, voip-controller, voip-relay and voip-kamailio-executor of
# COMMIT, an older build that a run installs first and upgrades from, in a
# clone of its own in _output/upgrade-base/COMMIT, for g3.sh's options base
# and base-node: images-base/ holds them, images-base.env their names as
# images.env does, and chart-base/ and commit-base are COMMIT's. A STAGE
# inside the clone must be in a directory that git ignores.
# Exit status: 0 when the stage is made, 2 for a usage error or a tree it
# does not take, and that of the failed step when one fails, which is 2
# too for make.
set -o errexit -o nounset -o pipefail

check="" rollback="" baseline="" delayed="" kubevoip="" base=""
[[ ${1:-} == -check ]] && check=1 && shift
[[ ${1:-} == -rollback ]] && rollback=1 && shift
[[ ${1:-} == -baseline ]] && baseline=1 && shift
[[ ${1:-} == -delayed ]] && delayed=1 && shift
[[ ${1:-} == -kubevoip ]] && kubevoip=1 && shift
[[ ${1:-} == -base && -n ${2:-} ]] && base=$2 && shift 2
(($# == 1)) || {
  echo "usage: g2stage.sh [-check] [-rollback] [-baseline] [-delayed] [-kubevoip] [-base COMMIT] STAGE" >&2
  exit 2
}
S=$(realpath -m "$1")
cd "$(git rev-parse --show-toplevel)"
commit=$(git rev-parse HEAD)
changes=$(git status --porcelain)
if [[ -n $changes ]]; then
  echo "g2stage.sh: the tree has changes" >&2
  exit 2
fi
if [[ -z $check && ! -d .git ]]; then
  echo "g2stage.sh: .git is not a directory; a formal stage needs a clone, -check takes a worktree" >&2
  exit 2
fi
if [[ -e $S ]]; then
  echo "g2stage.sh: $S exists" >&2
  exit 2
fi
if [[ -n $base ]]; then
  base=$(git rev-parse --verify "$base^{commit}")
  if [[ $base == "$commit" ]]; then
    echo "g2stage.sh: the base is HEAD" >&2
    exit 2
  fi
fi
mkdir -p "$S/bin" "$S/images" "$S/sipp" "$S/load"

go=(dra-voip-node voip-controller voip-relay voip-kamailio-executor)
hack/build-images.sh "${go[@]}" sipp ${rollback:+rtpengine-26.3}
img() { jq -re .image "_output/images/$1.json"; }
pg=$(sed -n 's/^  postgres: //p' deployments/helm/dra-voip/values.yaml)
pgl=localhost/dra-voip/postgres:17.12-alpine
podman image exists "$pg" || podman pull -q "$pg" >/dev/null
podman tag "$pg" "$pgl"
for n in dra-voip-node voip-kamailio-executor; do
  F=_output/g2stage-faults/$n
  mkdir -p "$F"
  CGO_ENABLED=0 go build -tags dravoip_faults -trimpath -o "$F/$n" "./cmd/$n"
  go version -m "$F/$n" >"$S/$n-faults.buildinfo"
  printf 'FROM %s\nCOPY %s /usr/local/bin/%s\n' "$(img "$n")" "$n" "$n" >"$F/Containerfile"
  podman build -q -t "localhost/dra-voip/$n:faults" "$F" >/dev/null
  podman save --format oci-archive -o "$S/images/$n-faults.oci.tar" "localhost/dra-voip/$n:faults"
done
relayf=$(test/e2e/g2/gatefault-image.sh "$(img voip-relay)" _output/g2stage-relay-faults)
podman save --format oci-archive -o "$S/images/voip-relay-faults.oci.tar" "$relayf"
mkdir "$S/relay-faults"
cp _output/g2stage-relay-faults/voip-relay _output/g2stage-relay-faults/sbom.txt "$S/relay-faults/"
printf 'NODE=%s\nNODE_FAULTS=%s\nCONTROLLER=%s\nRELAY=%s\nRELAY_FAULTS=%s\nEXECUTOR=%s\nEXECUTOR_FAULTS=%s\nPOSTGRES=%s\n' \
  "$(img dra-voip-node)" localhost/dra-voip/dra-voip-node:faults "$(img voip-controller)" "$(img voip-relay)" "$relayf" \
  "$(img voip-kamailio-executor)" localhost/dra-voip/voip-kamailio-executor:faults "$pgl" >"$S/images.env"
for n in "${go[@]}"; do
  podman save --format oci-archive -o "$S/images/$n.oci.tar" "$(img "$n")"
  cp "_output/images/$n.json" "$S/"
done
podman save --format oci-archive -o "$S/images/postgres.oci.tar" "$pgl"
podman save --format oci-archive -o "$S/sipp/sipp.oci.tar" "$(img sipp)"
cp _output/images/sipp.json "$S/sipp/"
cp test/e2e/g2/load/uac.xml test/e2e/g2/load/uas.xml "$S/load/"
podman untag "$pgl" "$pgl"
if [[ -n $rollback ]]; then
  echo "RTPENGINE_ROLLBACK=$(img rtpengine-26.3)" >>"$S/images.env"
  mkdir "$S/images-rollback"
  podman save --format oci-archive -o "$S/images-rollback/rtpengine-26.3.oci.tar" "$(img rtpengine-26.3)"
fi
if [[ -n $baseline ]]; then
  F=_output/g2stage-baseline
  mkdir -p "$F" "$S/images-baseline"
  for n in dra-voip-node voip-controller voip-relay; do
    name=localhost/dra-voip/$n:baseline
    CGO_ENABLED=0 go build -tags dravoip_baseline -trimpath -o "$F/$n" "./cmd/$n"
    go version -m "$F/$n" >"$S/images-baseline/$n.buildinfo"
    printf 'FROM %s\nCOPY %s /usr/local/bin/%s\n' "$(img "$n")" "$n" "$n" >"$F/Containerfile"
    podman build -q -t "$name" "$F" >/dev/null
    podman save --format oci-archive -o "$S/images-baseline/$n.oci.tar" "$name"
  done
  printf '%s_BASELINE=localhost/dra-voip/%s:baseline\n' NODE dra-voip-node CONTROLLER voip-controller RELAY voip-relay >>"$S/images.env"
fi
if [[ -n $delayed ]]; then
  F=_output/g2stage-delayed d=localhost/dra-voip/rtpengine-delayed:mr26.0.1.33
  mkdir -p "$F"
  # voip-relay runs RTPengine with fixed arguments only, so its default
  # changes, and its version says so.
  sed '/^RUN cd daemon \\$/r /dev/stdin' images/rtpengine/Containerfile >"$F/Containerfile" <<'EOF'
 && sed -i 's/endpoint_learning el_config = EL_HEURISTIC;/endpoint_learning el_config = EL_DELAYED;/' main.c \
 && grep -q 'endpoint_learning el_config = EL_DELAYED;' main.c \
 && RTPENGINE_COMMIT="${RTPENGINE_COMMIT} endpoint-learning=delayed" \
EOF
  podman build -t "$d" "$F" >&2
  v=$(podman run --rm --network none "$d" rtpengine --version 2>&1) || true
  if [[ $v != *" endpoint-learning=delayed" ]]; then
    echo "g2stage.sh: $d is $v, not with delayed learning" >&2
    exit 1
  fi
  echo "RTPENGINE_DELAYED=$d" >>"$S/images.env"
  mkdir "$S/images-delayed"
  podman save --format oci-archive -o "$S/images-delayed/rtpengine-delayed.oci.tar" "$d"
fi
if [[ -n $kubevoip ]]; then
  # shellcheck source=deployments/baselines/pins.sh
  . deployments/baselines/pins.sh
  mkdir "$S/images-kubevoip" "$S/kubevoip"
  for i in "${kv_images[@]}" "${metallb_images[@]}"; do
    # ghcr.io/A/B:TAG@DIGEST is localhost/dra-voip/A-B:TAG on the lab.
    n=${i%@*} n=${n#*/} n=${n//\//-}
    podman image exists "$i" || podman pull -q "$i" >/dev/null
    podman tag "$i" "localhost/dra-voip/$n"
    podman save --format oci-archive -o "$S/images-kubevoip/${n%:*}.oci.tar" "localhost/dra-voip/$n"
    podman untag "localhost/dra-voip/$n" "localhost/dra-voip/$n"
  done
  "$(hack/fetch-helm.sh)/v4.3.3/helm" pull "$kv_chart" --version "$kv_version" --destination "$S/kubevoip"
  curl -fsSL --proto '=https' --retry 3 -o "$S/kubevoip/metallb-native.yaml" "$metallb_url"
  printf '%s  %s\n' "$kv_sha256" "$S/kubevoip/kubevoip-$kv_version.tgz" "$metallb_sha256" "$S/kubevoip/metallb-native.yaml" | sha256sum --quiet -c
fi
if [[ -n $base ]]; then
  B=$PWD/_output/upgrade-base/$base
  if [[ ! -d $B ]]; then
    git clone -q --no-checkout . "$B"
    git -C "$B" checkout -q --detach "$base"
  fi
  (cd "$B" && hack/build-images.sh "${go[@]}")
  mkdir "$S/images-base"
  for n in "${go[@]}"; do
    ref=$(jq -re .image "$B/_output/images/$n.json")
    # g3.sh copies it beside the archive in images/, so its name differs.
    podman save --format oci-archive -o "$S/images-base/base-$n.oci.tar" "$ref"
    cp "$B/_output/images/$n.json" "$S/images-base/"
    case $n in
      dra-voip-node) echo "NODE=$ref" ;;
      voip-controller) echo "CONTROLLER=$ref" ;;
      voip-relay) echo "RELAY=$ref" ;;
      voip-kamailio-executor) echo "EXECUTOR=$ref" ;;
    esac
  done >"$S/images-base.env"
  echo "POSTGRES=$pgl" >>"$S/images-base.env"
  cp -r "$B/deployments/helm/dra-voip" "$S/chart-base"
  echo "$base" >"$S/commit-base"
fi

make lab-tools
cp _output/lab/bin/* "$S/bin/"
CGO_ENABLED=0 go build -trimpath -o "$S/bin/" ./hack/demo/manifests ./hack/kind/nftrules ./test/e2e/g2/cmd/path \
  ./hack/demo/prepare ./test/e2e/g1/cmd/observer ./test/media/cmd/ngsend ./test/e2e/g2/m04/cmd/m04 ./cmd/dra-voip-plan ./test/e2e/g2/gatefault/cmd/gatefault \
  ./test/e2e/g2/x04/cmd/x04 ./test/media/cmd/sipua ./test/media/cmd/ingress ./test/e2e/g2/sipcase
# The handover sequences that x03seqlab.sh runs on cp.
CGO_ENABLED=0 go test -c -tags g0a -trimpath -o "$S/bin/kamailiocfg.test" ./test/media/kamailiocfg
cp test/e2e/g1/cmd/observer/dra-voip-observer.service "$S/bin/"
cp -r deployments/helm/dra-voip "$S/chart"
cp hack/lab/g2path.sh hack/lab/lib.sh hack/lab/previous-logs.sh hack/lab/relayident.sh hack/lab/d11.sh test/e2e/g2/gatefault-hold.sh test/e2e/g2/m04/m04lab.sh "$S/"
# In this order a commit between the two shows as a moved HEAD.
changes=$(git status --porcelain)
now=$(git rev-parse HEAD)
why=
if [[ $now != "$commit" ]]; then
  why="HEAD moved from $commit to $now in the build"
elif [[ -n $changes ]]; then
  why="the tree has changes after the build:"$'\n'"$changes"
fi
if [[ -n $why ]]; then
  echo "g2stage.sh: $why" >&2
  rm -rf "$S"
  exit 2
fi
echo "$commit" >"$S/commit"
sums=$(cd "$S" && find . -type f -printf '%P\0' | sort -z | xargs -0 sha256sum)
echo "$sums" >"$S/SHA256SUMS"
