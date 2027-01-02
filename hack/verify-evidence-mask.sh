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
# publish: this host's short or full name, also inside a longer word, other
# than localhost, localhost.* and the name alone in github.com/NAME and
# NAME/dra-voip, $HOME, /home/, a pattern from MASK_PATTERNS (one per line),
# $USER as /home/USER, USER@, USER=USER or, unless it is root or runner, a
# word with no letter, digit or _ next to it, other than in github.com/USER
# and USER/dra-voip, an IPv4 address in 100.64.0.0/10 or outside 0.0.0.0/8,
# 10.0.0.0/8, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16, the
# documentation ranges 192.0.2.0/24, 198.51.100.0/24 and 203.0.113.0/24, and
# 224.0.0.0/3, which holds multicast groups, the broadcast address and masks
# such as 255.255.255.0, or an IPv6 address in 2000::/3 outside the
# documentation ranges 2001:db8::/32 and 3fff::/20. Strings count in any case,
# and empty values are skipped. When USER or HOME is unset or empty, the name
# or the home of the user ID that runs the check takes its place. Text files
# are read by line and binary ones, such as pcap and WAV files, as raw bytes;
# sbom.txt files, lists of packages and versions, get only the string checks.
#
# An IPv4 address counts unless what is next to it makes it part of a word, a
# longer number or a version: a letter, digit, _, . or - before it, or a
# letter, digit, _, -, + or ~ after it, or a dot and a digit after it other
# than tcpdump's port in "A.53 >" or "A.53:". A - counts as a blank when an
# address stands on its other side, as in the range "A-B". It also passes
# after "version", "section", "upgrade from" or "upgraded from", in any case
# and with blanks, : or = between. An IPv6 address, with :: or eight groups,
# counts by the same rules, from each run of hex digits and colons that starts
# with a group in 2000::/3 and is not inside a longer run. A colon before the
# run is the delimiter before it when the key before the colon ends in a
# character other than a hex digit or a colon, or in a letter past f or a _
# and at most two hex digits, as in "addr:A", "ipv6:A" and "via:A". An address
# that ends in an IPv4 address is left to the IPv4 check. A CR before the line
# end, as in CR LF, counts as the line end.
#
# Not seen: addresses inside a word or a longer number, such as "host-8.8.8.8"
# and "id=8.8.8.8.1". Seen though harmless: versions with no such word before
# them, such as "libfoo 1.2.3.4" and "1:2.36.1.2", outside sbom.txt.
#
# The packet headers in a pcap or pcapng capture are checked for addresses as
# tcpdump -nn prints them; such a file fails if tcpdump is missing or cannot
# read all of it.
#
# Compressed files of the types in the loop below, such as gzip, zip and docx,
# tar and cpio archives, which can hold compressed files, and UTF-16 and
# UTF-32 text that file(1) tells apart fail whatever they hold, since the
# checks cannot read them. Other compressed data, such as in a PDF or rar file
# or after a line of text, is not seen. Other binary files are read as they
# are and again without NUL bytes, as UTF-16 text with no byte order mark,
# which file(1) calls binary, has one next to each ASCII character.
#
# File and directory names below DIR get the same checks. Each path that is a
# hit, through its own name or a directory's, is counted and never printed,
# and a file there is not read.
#
# Prints the file and line of each hit, the number of hits in a binary file or
# the number of names that are hits, never the text, and exits 1 if there is
# one, or if a file is a symlink, is unreadable or cannot be listed. Exits 2
# when a tool it needs is missing or hostname -s fails.

set -o errexit -o nounset -o pipefail

if (($# != 1)) || [[ ! -d $1 ]]; then
  echo "usage: $0 DIR" >&2
  exit 2
fi
# Without some of these, hits would go unreported.
tools=(awk cut file find grep hostname tr wc)
if [[ -z ${USER:-} ]]; then tools+=(id); fi
if [[ -z ${HOME:-} ]]; then tools+=(id getent); fi
for t in "${tools[@]}"; do
  if ! command -v "$t" >/dev/null; then
    echo "$0: $t not found" >&2
    exit 2
  fi
done

patterns=()
add() {
  if [[ -n $1 && $1 != / ]]; then patterns+=(-e "$1"); fi
}
if ! short=$(hostname -s 2>/dev/null); then
  echo "$0: hostname -s failed" >&2
  exit 2
fi
hosts=
for h in "$short" "$(hostname -f 2>/dev/null)"; do
  # What a host with no name of its own calls itself.
  if [[ -n $h && $h != localhost && $h != localhost.* ]]; then hosts+=$h$'\n'; fi
done
add "${HOME:-$(getent passwd "$(id -u)" | cut -d: -f6)}"
add /home/
while IFS= read -r p; do add "$p"; done <<<"${MASK_PATTERNS:-}"
# An environment may leave USER unset; the user ID then gives the name.
user=${USER:-$(id -un 2>/dev/null)} || user=
if [[ -n $user ]]; then
  add "/home/$user"
  add "$user@"
  add "USER=$user"
fi
# The name as a word too, unless it is root or runner, which every host of
# its kind has.
if [[ $user == root || $user == runner ]]; then user=; fi

# word tells whether the n characters at at in s have no letter, digit or _
# next to them; public, whether they are also a name in github.com/NAME or
# NAME/dra-voip: the repository owner's account is public.
# shellcheck disable=SC2016 # awk program
public='
function word(s, at, n) {
  return (at > 1 ? substr(s, at - 1, 1) : "") !~ /[a-z0-9_]/ && substr(s, at + n, 1) !~ /[a-z0-9_]/
}
function public(s, at, n) {
  return word(s, at, n) && ((at > 11 && substr(s, at - 11, 11) == "github.com/") || substr(s, at + n, 9) == "/dra-voip")
}'

# Prints the number of each line that holds $MASK_USER as a word, in any case,
# other than as a public name.
# shellcheck disable=SC2016 # awk program
userword=$public'
BEGIN { u = tolower(ENVIRON["MASK_USER"]); n = length(u) }
{
  s = tolower($0)
  for (o = 0; (i = index(substr(s, o + 1), u)); o += i) {
    if (word(s, o + i, n) && !public(s, o + i, n)) { print NR; next }
  }
}'

# Prints the number of each line that holds a name from $MASK_HOSTS, one per
# line, in any case and also inside a longer word, other than as a public name.
# shellcheck disable=SC2016 # awk program
hostword=$public'
BEGIN { m = split(tolower(ENVIRON["MASK_HOSTS"]), h, "\n") }
{
  s = tolower($0)
  for (k = 1; k <= m; k++) {
    n = length(h[k])
    for (o = 0; n && (i = index(substr(s, o + 1), h[k])); o += i) {
      if (!public(s, o + i, n)) { print NR; next }
    }
  }
}'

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
# 1 if t starts with an address, or ends with one if end is 1: an IPv4
# address or a run of hex digits and colons with a colon in it.
function edge(t, end) {
  if (end) return t ~ /([0-9]+\.[0-9]+\.[0-9]+\.[0-9]+|[0-9A-Fa-f]*:[0-9A-Fa-f:]*)$/
  return t ~ /^([0-9]+\.[0-9]+\.[0-9]+\.[0-9]+|[0-9A-Fa-f]*:[0-9A-Fa-f:]*)/
}
# 0 if what is around columns s to e - 1 makes them part of a word, a longer
# number or a version.
function alone(s, e,  w, b, a) {
  b = s > 1 ? substr($0, s - 1, 1) : ""
  a = substr($0, e, 1)
  # A dash with an address on its other side makes a range, as in "A-B".
  # At most 41 characters are read, the length of the longest IPv6 address.
  if (b == "-" && edge(substr($0, s > 42 ? s - 42 : 1, s > 42 ? 41 : s - 2), 1)) b = " "
  if (a == "-" && edge(substr($0, e + 1, 41), 0)) a = " "
  if (b ~ /[A-Za-z0-9_.-]/ || a ~ /[A-Za-z0-9_+~-]/) return 0
  # tcpdump writes a port after a dot: "A.53 > B.4000:".
  if (substr($0, e, 2) ~ /^\.[0-9]/ && substr($0, e, 8) !~ /^\.[0-9]+(:| >)/) return 0
  # Only the 16 characters before, so that a long line costs no more per
  # address than a short one.
  w = tolower(substr($0, s > 16 ? s - 16 : 1, s > 16 ? 16 : s - 1))
  return w !~ /(^|[^a-z])(version|section|upgrade from|upgraded from)[ \t:=]*$/
}
# 1 for an IPv6 address in 2000::/3 outside the documentation ranges
# 2001:db8::/32 and 3fff::/20.
function global6(a,  g, n, i, e) {
  a = tolower(a)
  if (a ~ /[^:]:$/) a = substr(a, 1, length(a) - 1)
  if (a !~ /^[23][0-9a-f][0-9a-f][0-9a-f]:/ || a ~ /^2001:0*db8:/) return 0
  if (a ~ /^3fff:([0-9a-f]?[0-9a-f]?[0-9a-f]?|0[0-9a-f]*):/) return 0
  e = gsub(/::/, "::", a)
  if (e > 1 || a ~ /:::/) return 0
  n = split(a, g, ":")
  for (i = 1; i <= n; i++) if (length(g[i]) > 4) return 0
  return e ? n <= 9 : n == 8
}
{
  # Drops the CR of a CR LF line end.
  sub(/\r$/, "")
  rest = $0; off = 0
  while (match(rest, /[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+/)) {
    at = off + RSTART
    if (masked(substr(rest, RSTART, RLENGTH)) && alone(at, at + RLENGTH)) { print NR; next }
    off += RSTART + RLENGTH - 1
    rest = substr(rest, RSTART + RLENGTH)
  }
  rest = $0; off = 0
  # Runs of hex digits and colons that start with a group in 2000::/3 and
  # not inside a longer run. A colon after a key, as in "addr:A", "ipv6:A"
  # or "via:A", is the delimiter before the run: the key ends in a character
  # other than a hex digit or a colon, or in a letter past f or _ and at
  # most two hex digits. A leading :? would make mawk quadratic here.
  while (match(rest, /[23][0-9A-Fa-f][0-9A-Fa-f][0-9A-Fa-f]:[0-9A-Fa-f:]*/)) {
    at = off + RSTART
    p = at > 1 ? substr($0, at - 1, 1) : ""
    if (p == ":") {
      k = substr($0, at > 5 ? at - 5 : 1, at > 5 ? 4 : at - 2)
      p = k == "" || k ~ /([G-Zg-z_][0-9A-Fa-f]?[0-9A-Fa-f]?|[^0-9A-Fa-f:])$/ ? "" : ":"
    }
    if (p !~ /[0-9A-Fa-f:]/ && global6(substr(rest, RSTART, RLENGTH)) && alone(at, at + RLENGTH)) { print NR; next }
    off += RSTART + RLENGTH - 1
    rest = substr(rest, RSTART + RLENGTH)
  }
}'

# Succeeds if the string $1 holds something to mask.
masks() {
  LC_ALL=C grep -q -a -i -F "${patterns[@]}" <<<"$1" ||
    [[ -n $(MASK_HOSTS=$hosts awk "$hostword" <<<"$1") ]] ||
    { [[ -n $user ]] && [[ -n $(MASK_USER=$user awk "$userword" <<<"$1") ]]; } ||
    [[ -n $(awk "$addresses" <<<"$1") ]]
}

# report KIND LINES names each line of f whose number is in LINES as a KIND.
report() {
  local line
  [[ -n $2 ]] || return 0
  while IFS= read -r line; do
    echo "$f:$line: $1" >&2
    hits=1
  done <<<"$2"
}

list=$(mktemp)
nonul=$(mktemp)
packets=$(mktemp)
trap 'rm -f "$list" "$nonul" "$packets"' EXIT
hits=0 names=0
if ! find "$1" -mindepth 1 -print0 >"$list"; then
  echo "$1: cannot list every file" >&2
  hits=1
fi
while IFS= read -r -d '' f; do
  # The path below DIR, so that DIR's own path does not count.
  if masks "${f#"$1"}"; then
    names=$((names + 1))
    continue
  fi
  if [[ -d $f && ! -L $f ]]; then continue; fi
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
  mime=$(file -b --mime "$f")
  enc=${mime##*charset=}
  case ${mime%%;*} in
    application/gzip | application/x-gzip | application/x-xz | application/x-bzip2 | \
      application/zstd | application/x-lzma | application/x-lzip | application/x-lz4 | \
      application/x-compress | application/zlib | application/zip | application/*+zip | \
      application/vnd.openxmlformats-officedocument.* | application/vnd.oasis.opendocument.* | \
      application/java-archive | application/vnd.android.package-archive | \
      application/x-7z-compressed | application/x-tar | application/x-gtar | application/x-cpio)
      echo "$f: compressed or an archive, unpack it to check it" >&2
      hits=1
      continue
      ;;
  esac
  if [[ $enc == utf-16* || $enc == utf-32* ]]; then
    echo "$f: $enc text, convert it to UTF-8 to check it" >&2
    hits=1
    continue
  fi
  # A scanner that fails prints no hit, so its status counts too; grep
  # exits 1 when nothing matches.
  unread=
  if [[ $enc == binary ]]; then
    # Read once more without NUL bytes: UTF-16 text with no byte order mark,
    # which file(1) calls binary, has one next to each ASCII character.
    LC_ALL=C tr -d '\000' <"$f" >"$nonul"
    n=0 a=0
    for g in "$f" "$nonul"; do
      rc=0
      c=$(LC_ALL=C grep -c -a -i -F "${patterns[@]}" "$g") || rc=$?
      ((rc <= 1)) || unread=1
      h=$(LC_ALL=C tr -c '[:print:]\t\n' '\n' <"$g" | MASK_HOSTS=$hosts awk "$hostword" | wc -l) || unread=1
      c=$((c + h))
      if [[ -n $user ]]; then
        u=$(LC_ALL=C tr -c '[:print:]\t\n' '\n' <"$g" | MASK_USER=$user awk "$userword" | wc -l) || unread=1
        c=$((c + u))
      fi
      n=$((c > n ? c : n))
      c=$(LC_ALL=C tr -c '[:print:]\t\n' '\n' <"$g" | awk "$addresses" | wc -l) || unread=1
      a=$((c > a ? c : a))
    done
    if ((n + a)); then
      echo "$f: $n lines with a masked string, $a with an address" >&2
      hits=1
    fi
    if [[ -n $unread ]]; then
      echo "$f: cannot read all of it" >&2
      hits=1
    fi
    # The packet headers, as tcpdump prints them. Read from standard input,
    # which AppArmor's profile for tcpdump allows from any directory.
    if [[ ${mime%%;*} == application/vnd.tcpdump.pcap || $(file -b "$f") == pcapng* ]]; then
      if ! command -v tcpdump >/dev/null; then
        echo "$f: a capture, and tcpdump is not found to read it" >&2
        hits=1
      elif ! LC_ALL=C tcpdump -nn -r - <"$f" >"$packets" 2>/dev/null; then
        echo "$f: tcpdump cannot read all of it" >&2
        hits=1
      else
        a=$(awk "$addresses" "$packets" | wc -l)
        if ((a)); then
          echo "$f: $a packets with an address" >&2
          hits=1
        fi
      fi
    fi
    continue
  fi
  # Not process substitutions: bash can lose the status of one it waits for.
  rc=0
  found=$(LC_ALL=C grep -a -n -i -F "${patterns[@]}" "$f" | cut -d: -f1) || rc=$?
  ((rc <= 1)) || unread=1
  report "masked string" "$found"
  found=$(MASK_HOSTS=$hosts awk "$hostword" "$f") || unread=1
  report "host name" "$found"
  if [[ -n $user ]]; then
    found=$(MASK_USER=$user awk "$userword" "$f") || unread=1
    report "user name" "$found"
  fi
  if [[ ${f##*/} != sbom.txt ]]; then
    found=$(awk "$addresses" "$f") || unread=1
    report address "$found"
  fi
  if [[ -n $unread ]]; then
    echo "$f: cannot read all of it" >&2
    hits=1
  fi
done <"$list"
if ((names)); then
  echo "$1: file or directory names to mask: $names" >&2
  hits=1
fi
exit "$hits"
