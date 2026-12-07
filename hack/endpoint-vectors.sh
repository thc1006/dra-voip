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

# Usage: hack/endpoint-vectors.sh [-check] [DIR]
#
# Writes DIR/vectors.golden from the endpoint blocks in DIR/vectors.tsv, by
# default in pkg/endpoint/testdata: for each block its id, its canonical
# bytes in hex, their SHA-256 and its device name. Only printf, od and
# sha256sum compute them, so the Go tests check pkg/endpoint against values
# it did not produce. With -check it writes nothing and fails if
# vectors.golden is not what it would write.
#
# vectors.tsv has a line of 11 tab-separated fields per block: id, realm,
# localIP, advertisedIP, mediaFirst, mediaLast, the gate ingress IP and
# port, the relay backend port, kamailioSetID and authority. Lines that
# start with # are comments.

set -o errexit -o nounset -o pipefail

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
dir=${1:-$hack/../pkg/endpoint/testdata}
tsv=$dir/vectors.tsv
golden=$dir/vectors.golden

awk -F'\t' -v tsv="$tsv" '
  /^#/ { next }
  {
    ok = NF == 11
    for (i = 1; i <= NF; i++) if ($i == "") ok = 0
    if (!ok) { printf "%s: line %d: want 11 non-empty fields\n", tsv, NR; bad = 1 }
  }
  END { exit bad }' "$tsv" >&2

tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT
printf '# id\tcanonical bytes (hex)\tsha256\tdevice name\n' >"$tmp"
while IFS=$'\t' read -r id realm local advertised first last gate_ip gate_port backend_port set_id authority; do
  [[ $id == '#'* ]] && continue
  lines=(
    dra-voip-block-v2
    "realm=$realm"
    "localIP=$local"
    "advertisedIP=$advertised"
    "media=udp:$first-$last"
    "gateIngress=udp:$gate_ip:$gate_port"
    "relayBackend=tcp:127.0.0.1:$backend_port"
    "kamailioSetID=$set_id"
    "authority=$authority"
  )
  hex=$(printf '%s\n' "${lines[@]}" | od -An -v -tx1 | tr -d ' \n')
  sum=$(printf '%s\n' "${lines[@]}" | sha256sum)
  sum=${sum%% *}
  printf '%s\t%s\t%s\tep-%s\n' "$id" "$hex" "$sum" "${sum:0:24}" >>"$tmp"
done <"$tsv"

if ((check)); then
  if ! cmp -s "$tmp" "$golden"; then
    echo "${0##*/}: $golden is out of date; run ${0##*/} to rewrite it" >&2
    diff -u "$golden" "$tmp" >&2 || true
    exit 1
  fi
else
  cp "$tmp" "$golden"
fi
