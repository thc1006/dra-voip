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

# g2stage.sh makes the stage hack/lab/g2path.sh takes, from HEAD of the
# clone it is run in, which must have no changes.
#
#   g2stage.sh [-check] STAGE
#
# STAGE, which must not exist, gets images/*.oci.tar of dra-voip-node,
# voip-controller, voip-relay, voip-kamailio-executor and the chart's
# PostgreSQL under the names images.env lists, each Go image's build
# record, chart/, g2path.sh, commit, and bin/ with manifests, nftrules,
# path and the lab tools of make lab-tools: g0run and the tools it runs
# from its own directory. SHA256SUMS, written last, lists every other
# file. Go records the commit in a binary only in a clone whose .git is a
# directory, which a formal run needs; -check also takes a git worktree.
# Exit status: 0 when the stage is made, 1 when a step failed, 2 for a
# usage error or a tree it does not take.
set -o errexit -o nounset -o pipefail

check=
[[ ${1:-} == -check ]] && check=1 && shift
(($# == 1)) || {
  echo "usage: g2stage.sh [-check] STAGE" >&2
  exit 2
}
S=$(realpath -m "$1")
cd "$(git rev-parse --show-toplevel)"
if [[ -n $(git status --porcelain) ]]; then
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
mkdir -p "$S/bin" "$S/images"

go=(dra-voip-node voip-controller voip-relay voip-kamailio-executor)
hack/build-images.sh "${go[@]}"
img() { jq -re .image "_output/images/$1.json"; }
pg=$(sed -n 's/^  postgres: //p' deployments/helm/dra-voip/values.yaml)
pgl=localhost/dra-voip/postgres:17.12-alpine
podman image exists "$pg" || podman pull -q "$pg" >/dev/null
podman tag "$pg" "$pgl"
printf 'NODE=%s\nCONTROLLER=%s\nRELAY=%s\nEXECUTOR=%s\nPOSTGRES=%s\n' "$(img dra-voip-node)" "$(img voip-controller)" \
  "$(img voip-relay)" "$(img voip-kamailio-executor)" "$pgl" >"$S/images.env"
for n in "${go[@]}"; do
  podman save --format oci-archive -o "$S/images/$n.oci.tar" "$(img "$n")"
  cp "_output/images/$n.json" "$S/"
done
podman save --format oci-archive -o "$S/images/postgres.oci.tar" "$pgl"
podman untag "$pgl" "$pgl"

make lab-tools
cp _output/lab/bin/* "$S/bin/"
CGO_ENABLED=0 go build -trimpath -o "$S/bin/" ./hack/demo/manifests ./hack/kind/nftrules ./test/e2e/g2/cmd/path
cp -r deployments/helm/dra-voip "$S/chart"
cp hack/lab/g2path.sh hack/lab/lib.sh "$S/"
git rev-parse HEAD >"$S/commit"
sums=$(cd "$S" && find . -type f -printf '%P\0' | sort -z | xargs -0 sha256sum)
echo "$sums" >"$S/SHA256SUMS"
