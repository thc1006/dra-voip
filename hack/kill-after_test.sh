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

# Usage: hack/kill-after_test.sh
#
# Every timeout that the tests under hack and test run as a command has -k,
# --kill-after or -s KILL among its options. timeout runs its command in a
# process group of its own, so a caller's timeout cannot stop what TERM
# leaves; on 2026-12-19 a g2path.sh that went on after TERM spun at 99 % CPU
# on a gate host for hours. The checker first proves itself on sample lines.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
fails=0
# scan FILE...: prints FILE:LINE: TEXT for each timeout in command position
# without -k, --kill-after or -s KILL; text in quotes before it, comments
# and words such as --timeout or timeout-minutes are not commands. Known
# limits: a timeout inside a bash -c string or held in a variable, and
# options of nice, sudo or xargs before it, are not seen. Nor is one after
# a " #" inside quotes on its line, which the checker takes for a comment:
# echo "a #b"; timeout 5 x
scan() {
  perl -ne '
    next if /^\s*#/;
    s/(?:^|\s)#.*//;
    if (/(?:^|[;&|({\x60!]|\$\(|\b(?:exec|then|do|else|if|elif|while|until|time|command|nice|setsid|sudo|xargs)\s)\s*(?:(?:[A-Za-z_]\w*=(?:"[^"]*"|\x27[^\x27]*\x27|\S)*|env(?:\s+(?:-[uCS]\s+\S+|-\S+))*)\s+)*timeout\s+(.*)/) {
      my @w = split /\s+/, $1;
      my $kill = 0;
      while (@w && $w[0] =~ /^-/) {
        my $o = shift @w;
        if ($o =~ /^(?:-k|--kill-after)(=?\S+)?$/) { $kill = 1; shift @w unless defined $1; }
        elsif ($o =~ /^(?:-s|--signal)$/) { my $v = shift @w // ""; $kill = 1 if $v =~ /^(?:SIG)?KILL$|^9$/; }
        elsif ($o =~ /^(?:-s|--signal=)(?:SIG)?(?:KILL|9)$/) { $kill = 1; }
      }
      print "$ARGV:$.: $_" unless $kill;
    }
    close ARGV if eof;' "$@"
}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# Each line of bad must be found, no line of good.
# shellcheck disable=SC2016 # sample lines, not to be expanded
printf '%s\n' '	timeout 15 x' 'timeout --foreground 15 x' 'timeout "$n" x' 'a && timeout 5 x' 'r=$(timeout 5 x)' \
  '{ exec timeout 3 x; }' 'PATH="$p:$PATH" env -u A timeout 40 y' 'timeout -s TERM 5 x' '{ timeout 5 x; }' \
  'then timeout 5 x' 'do timeout 5 x' 'if ! timeout 5 x; then' 'while timeout 5 x; do' 'r=`timeout 5 x`' \
  'elif timeout 5 x; then' 'until timeout 5 x; do' 'time timeout 5 x' 'command timeout 5 x' 'nice timeout 5 x' \
  'setsid timeout 5 x' 'sudo timeout 5 x' 'xargs timeout 5 x' 'env -i A=1 timeout 5 x' 'if timeout 5 x; then' \
  'else timeout 5 x' >"$tmp/bad"
printf '%s\n' 'timeout -k 5 15 x' 'timeout --kill-after=5 15 x' 'timeout -k5 15 x' 'timeout -s KILL 15 x' \
  'timeout --foreground -k 5 15 x' 'timeout --signal=KILL 15 x' 'grep -c "timeout 60 x" f' '# timeout 15 x' \
  'check "a" calls timeout' 'helm install --timeout 5m x' 'timeout-minutes: 15' 'fake timeout "exec x"' \
  'timeout -sKILL 15 x' 'timeout -s9 15 x' 'timeout -s 9 15 x' 'x # wait; timeout 15 y' >"$tmp/good"
found=$(scan "$tmp/bad" | wc -l)
((found == $(wc -l <"$tmp/bad"))) || { echo "FAIL the checker finds $found of $(wc -l <"$tmp/bad") lines without a kill:" && scan "$tmp/bad"; fails=$((fails + 1)); }
if out=$(scan "$tmp/good") && [[ -n $out ]]; then echo "FAIL the checker names lines that kill or run no timeout: $out"; fails=$((fails + 1)); fi
# This file's own sample lines are left out.
mapfile -d '' files < <(find "$root/hack" "$root/test" -name '*_test.sh' ! -name kill-after_test.sh -print0)
if out=$(scan "${files[@]}") && [[ -n $out ]]; then
  echo "FAIL timeout without -k, --kill-after or -s KILL:"
  echo "$out"
  fails=$((fails + 1))
fi
((fails == 0)) && echo "kill-after_test.sh: ok"
