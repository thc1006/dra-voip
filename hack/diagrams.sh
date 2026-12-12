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

# Usage: hack/diagrams.sh [-check] [DIR]
#
# Renders each Mermaid source DIR/NAME.mmd, by default in docs/diagrams, to
# DIR/NAME.svg with mermaid-cli in rootless podman, offline, with the Mermaid
# options GitHub uses. The first line of each SVG is a comment with the
# SHA-256 of its source and of the renderer: the image and the options. With
# -check it needs no podman and writes nothing: it fails if an SVG is
# missing, has no source, or has another source's or renderer's hash.

set -o errexit -o nounset -o pipefail

# Docker Hub's mermaid-cli 12.0.1, with Mermaid 12.2.0 and Chromium 156.
image=docker.io/minlag/mermaid-cli@sha256:18938e53497376d524e04b1fc0bf7b6d61a491ce9ff7032bb2855d57155acb10
# GitHub's own options, the theme included, so the SVG looks as the
# diagram does in GitHub's light theme.
config='{"securityLevel": "antiscript", "flowchart": {"diagramPadding": 48},
 "gantt": {"useWidth": 1200}, "pie": {"useWidth": 1200},
 "sequence": {"diagramMarginY": 40}, "theme": "default"}'
renderer=$(printf '%s\n' "$image" "$config" | sha256sum)

check=0
if [[ ${1:-} == -check ]]; then
  check=1
  shift
fi
if (($# > 1)); then
  echo "usage: ${0##*/} [-check] [DIR]" >&2
  exit 2
fi
hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
dir=${1:-$hack/../docs/diagrams}

stamp() { # MMD: the first line of the SVG rendered from MMD
  local sum
  sum=$(sha256sum <"$1")
  echo "<!-- ${1##*/} sha256 ${sum%% *}, renderer sha256 ${renderer%% *} -->"
}

shopt -s nullglob
sources=("$dir"/*.mmd)
if ((${#sources[@]} == 0)); then
  echo "${0##*/}: no .mmd file in $dir" >&2
  exit 1
fi

if ((check)); then
  bad=0
  for mmd in "${sources[@]}"; do
    svg=${mmd%.mmd}.svg
    if [[ ! -f $svg ]]; then
      echo "$svg is missing" >&2
      bad=1
    elif [[ $(head -n 1 "$svg") != "$(stamp "$mmd")" ]]; then
      echo "$svg is not rendered from ${mmd##*/} with this renderer" >&2
      bad=1
    fi
  done
  for svg in "$dir"/*.svg; do
    if [[ ! -f ${svg%.svg}.mmd ]]; then
      echo "$svg has no source" >&2
      bad=1
    fi
  done
  if ((bad)); then
    echo "${0##*/}: run make diagrams to render the SVGs again" >&2
    exit 1
  fi
  exit 0
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
printf '%s\n' "$config" >"$tmp/config.json"
for mmd in "${sources[@]}"; do
  # Mermaid's CSS selects on the SVG's id, so it must hold no dot.
  id=${mmd##*/}
  id=${id%.mmd}
  podman run --rm -i --network none -v "$tmp/config.json:/config.json:ro" "$image" \
    -q -c /config.json -I "${id//./-}" --no-font-embed -e svg -i - -o - <"$mmd" >"$tmp/out"
  { stamp "$mmd"; cat "$tmp/out"; } >"${mmd%.mmd}.svg"
done
