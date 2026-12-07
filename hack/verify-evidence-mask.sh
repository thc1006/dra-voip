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

# Usage: hack/verify-evidence-mask.sh DIR
#
# Fails if a file under DIR holds a host detail that evidence must not
# publish: this host's short or full name, $HOME, /home/, a pattern from
# MASK_PATTERNS (one per line), $USER where it names a user (/home/USER,
# USER@, USER=USER), or an IPv4 address in 100.64.0.0/10 or outside 0.0.0.0/8,
# 10.0.0.0/8, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16, the
# documentation ranges 192.0.2.0/24, 198.51.100.0/24 and 203.0.113.0/24, and
# 224.0.0.0/3, which holds multicast groups, the broadcast address and masks
# such as 255.255.255.0. Empty values are skipped. Text files are read by line
# and binary ones, such as pcap and WAV files, as raw bytes; sbom.txt files,
# lists of packages and versions, get only the string checks.
#
# An address counts only next to one of = @ / ( [ : , ; " ' < "IN IP4 " or a
# line start before it and one of : / ) ] , ; " ' > or a line end after it, or
# with blanks on one side. A CR before the line end, as in CR LF, counts as
# the line end. An address with a blank before it and a blank or the line end
# after it, as in "libfoo 1.2.3.4", reads as a version.
#
# Not seen: addresses between blanks ("from 8.8.8.8 port") or next to any
# other character, such as the dot in tcpdump's "8.8.8.8.53", addresses in the
# binary headers of a pcap, and file and directory names. Seen though
# harmless: four-part versions after an epoch, such as "1:2.36.1.2", outside
# sbom.txt.
#
# Prints the file and line of each hit, or the number of hits in a binary
# file, never the text, and exits 1 if there is one, or if a file is a
# symlink, is unreadable or cannot be listed. Exits 2 when a tool it needs
# is missing.

set -o errexit -o nounset -o pipefail

if (($# != 1)) || [[ ! -d $1 ]]; then
  echo "usage: $0 DIR" >&2
  exit 2
fi
# Without some of these, hits would go unreported.
for t in awk cut file find grep hostname tr wc; do
  if ! command -v "$t" >/dev/null; then
    echo "$0: $t not found" >&2
    exit 2
  fi
done

patterns=()
add() {
  if [[ -n $1 && $1 != / ]]; then patterns+=(-e "$1"); fi
}
add "$(hostname -s 2>/dev/null)"
add "$(hostname -f 2>/dev/null)"
add "${HOME:-}"
add /home/
while IFS= read -r p; do add "$p"; done <<<"${MASK_PATTERNS:-}"
if [[ -n ${USER:-} ]]; then
  add "/home/$USER"
  add "$USER@"
  add "USER=$USER"
fi

# Prints the number of each line that holds an address to mask.
# shellcheck disable=SC2016 # awk program
addresses='
function masked(a,  o) {
  split(a, o, ".")
  if (o[1] > 255 || o[2] > 255 || o[3] > 255 || o[4] > 255) return 0
  if (o[1] == 100 && o[2] >= 64 && o[2] <= 127) return 1
  if (o[1] == 0 || o[1] == 10 || o[1] == 127 || o[1] >= 224) return 0
  if ((o[1] == 172 && o[2] >= 16 && o[2] <= 31) || (o[1] == 169 && o[2] == 254)) return 0
  if (o[1] == 192 && (o[2] == 168 || (o[2] == 0 && o[3] == 2))) return 0
  return !((o[1] == 198 && o[2] == 51 && o[3] == 100) || (o[1] == 203 && o[2] == 0 && o[3] == 113))
}
{
  # Drops the CR of a CR LF line end.
  sub(/\r$/, "")
  rest = $0; off = 0
  while (match(rest, /[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+/)) {
    at = off + RSTART
    before = at > 1 ? substr($0, at - 1, 1) : "^"
    after = substr($0, at + RLENGTH, 1)
    if (at > 7 && substr($0, at - 7, 7) == "IN IP4 ") before = "^"
    # 2 for a delimiter, 1 for a blank or a line end after, 0 for neither.
    b = index("^=@/([:,;\"\047<", before) ? 2 : index(" \t", before) ? 1 : 0
    a = index(":/)],;\"\047>", after) && after != "" ? 2 : index(" \t", after) || after == "" ? 1 : 0
    if (a && b && a + b > 2 && masked(substr(rest, RSTART, RLENGTH))) { print NR; next }
    off += RSTART + RLENGTH - 1
    rest = substr(rest, RSTART + RLENGTH)
  }
}'

list=$(mktemp)
trap 'rm -f "$list"' EXIT
hits=0
if ! find "$1" ! -type d -print0 >"$list"; then
  echo "$1: cannot list every file" >&2
  hits=1
fi
while IFS= read -r -d '' f; do
  if [[ -L $f || ! -f $f ]]; then
    echo "$f: not a regular file" >&2
    hits=1
    continue
  fi
  if [[ ! -r $f ]]; then
    echo "$f: unreadable" >&2
    hits=1
    continue
  fi
  if [[ $(file -b --mime-encoding "$f") == binary ]]; then
    n=$(grep -c -a -F "${patterns[@]}" "$f") || true
    a=$(LC_ALL=C tr -c '[:print:]\t\n' '\n' <"$f" | awk "$addresses" | wc -l)
    if ((n + a)); then
      echo "$f: $n lines with a masked string, $a with an address" >&2
      hits=1
    fi
    continue
  fi
  while IFS= read -r line; do
    echo "$f:$line: masked string" >&2
    hits=1
  done < <(LC_ALL=C grep -a -n -F "${patterns[@]}" "$f" | cut -d: -f1)
  if [[ ${f##*/} != sbom.txt ]]; then
    while IFS= read -r line; do
      echo "$f:$line: address" >&2
      hits=1
    done < <(awk "$addresses" "$f")
  fi
done <"$list"
exit "$hits"
