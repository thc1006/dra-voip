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

# Usage: hack/release/package-chart.sh VERSION IMAGES DIR
#
# Packages deployments/helm/dra-voip, whose version must be VERSION or, for
# a release candidate, VERSION without its -rc.N, into
# DIR/dra-voip-VERSION.tgz with images.node, images.controller and
# images.executor set to the dra-voip-node, voip-controller and
# voip-kamailio-executor images of IMAGES, the images.txt of the release
# the chart's appVersion names. Uses $HELM, or helm.

set -o errexit -o nounset -o pipefail

if (($# != 3)); then
  echo "usage: $0 VERSION IMAGES DIR" >&2
  exit 2
fi
version=$1 images=$2 dir=$3
chart=deployments/helm/dra-voip
got=$(sed -n 's/^version: //p' "$chart/Chart.yaml")
rc=${version#"$got"}
if [[ $rc == "$version" || ! $rc =~ ^(-rc\.(0|[1-9][0-9]*))?$ ]]; then
  echo "package-chart.sh: $chart/Chart.yaml has version $got, not $version" >&2
  exit 1
fi
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
cp -r "$chart" "$stage/"
# A release candidate X.Y.Z-rc.N gets the suffix on its version and appVersion.
if [[ -n $rc ]]; then
  sed -i -e "s/^version: .*/version: $version/" -e "s/^appVersion: \"\(.*\)\"$/appVersion: \"\1$rc\"/" "$stage/dra-voip/Chart.yaml"
fi
for pair in node=dra-voip-node controller=voip-controller executor=voip-kamailio-executor; do
  key=${pair%%=*} name=${pair#*=}
  image=$(grep -E "/$name@sha256:[0-9a-f]{64}\$" "$images") || {
    echo "package-chart.sh: $images has no $name image by digest" >&2
    exit 1
  }
  if [[ $(grep -c "^  $key: \"\"\$" "$stage/dra-voip/values.yaml") != 1 ]]; then
    echo "package-chart.sh: $chart/values.yaml has no single empty images.$key" >&2
    exit 1
  fi
  sed -i "s|^  $key: \"\"\$|  $key: \"$image\"|" "$stage/dra-voip/values.yaml"
done
mkdir -p "$dir"
"${HELM:-helm}" package "$stage/dra-voip" --destination "$dir"
