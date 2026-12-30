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

# Usage: hack/archive-suite_test.sh
#
# Runs hack/archive-suite.sh on suites in a temporary directory, with an
# ssh that runs the command here, in a fake home.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0

mkdir "$tmp/bin"
# With FAKE_CORRUPT=PATH, the far side changes the copy of PATH once,
# right after the command that wrote it.
cat >"$tmp/bin/ssh" <<'FAKE'
#!/usr/bin/env bash
shift
HOME=$FAKE_HOME bash -c "$*" || exit
f=$FAKE_HOME/dra-voip-evidence/G0/${FAKE_CORRUPT-}
if [[ -n ${FAKE_CORRUPT-} && -f $f && ! -e $FAKE_HOME/corrupted ]]; then
  echo x >>"$f" && touch "$FAKE_HOME/corrupted"
fi
FAKE
chmod +x "$tmp/bin/ssh"

r1=20261209T130000Z-aaaa r2=20261209T130100Z-bbbb

# suite NAME JQ: makes the suite NAME of two analyzed runs, with suite.json
# changed by JQ.
suite() {
  local d=$tmp/$1
  mkdir -p "$d/$r1/capture" "$d/$r2"
  echo a >"$d/$r1/run.json"
  echo b >"$d/$r1/capture/bridge.pcap"
  echo c >"$d/$r2/run.json"
  (cd "$d" && sha256sum "$r1/run.json" "$r1/capture/bridge.pcap" "$r2/run.json" >SHA256SUMS)
  jq -n --arg r1 "$r1" --arg r2 "$r2" '{suiteID: "20261209T125900Z-cccc", environment: "g0a-podman",
    runs: [{runID: $r1, result: {decision: "keep"}}, {runID: $r2, result: {decision: "keep"}}]}' |
    jq "$2" >"$d/suite.json"
  echo "$d"
}

# check NAME WANT DIR [SAYS [VAR=VALUE]...]: archives DIR into a new fake
# home; it must exit WANT and say SAYS on stderr.
check() {
  local name=$1 want=$2 d=$3 says=${4-} rc=0
  shift 3 && shift $(($# > 0))
  rm -rf "${tmp:?}/home" && mkdir "$tmp/home"
  env PATH="$tmp/bin:$PATH" FAKE_HOME="$tmp/home" "$@" "$hack/archive-suite.sh" "$d" lab >/dev/null 2>"$tmp/err" || rc=$?
  if [[ $rc != "$want" ]] || { [[ -n $says ]] && ! grep -qF -- "$says" "$tmp/err"; }; then
    echo "FAIL $name: exit $rc, want $want; stderr: $(<"$tmp/err")"
    fails=$((fails + 1))
  fi
}

ok=$(suite ok .)
check archive 0 "$ok"
g0=$tmp/home/dra-voip-evidence/G0
for f in "$r1/run.json" "$r1/capture/bridge.pcap" "$r2/run.json" index/g0a-podman/20261209T125900Z-cccc.json index/g0a-podman/20261209T125900Z-cccc.SHA256SUMS; do
  [[ -f $g0/$f ]] || { echo "FAIL archive: no $f"; fails=$((fails + 1)); }
done

# With HOST -, the suite goes to this host's home, and ssh is not used.
mkdir "$tmp/nossh" && printf '#!/bin/sh\nexit 1\n' >"$tmp/nossh/ssh" && chmod +x "$tmp/nossh/ssh"
rm -rf "${tmp:?}/home" && mkdir "$tmp/home"
rc=0
HOME=$tmp/home PATH="$tmp/nossh:$PATH" "$hack/archive-suite.sh" "$ok" - >/dev/null 2>"$tmp/err" || rc=$?
if [[ $rc != 0 || ! -f $g0/$r1/capture/bridge.pcap || ! -f $g0/index/g0a-podman/20261209T125900Z-cccc.json ]]; then
  echo "FAIL this host: exit $rc; stderr: $(<"$tmp/err")"
  fails=$((fails + 1))
fi

# A file of the suite's own that SHA256SUMS lists goes to the index.
robust=$(suite robust .)
echo f >"$robust/robustness.txt"
(cd "$robust" && sha256sum robustness.txt >>SHA256SUMS)
check "suite file" 0 "$robust"
if ! cmp -s "$robust/robustness.txt" "$g0/index/g0a-podman/20261209T125900Z-cccc.robustness.txt" ||
  ! cmp -s "$robust/SHA256SUMS" "$g0/index/g0a-podman/20261209T125900Z-cccc.SHA256SUMS" ||
  [[ ! -f $g0/index/g0a-podman/20261209T125900Z-cccc.json || -e $g0/robustness.txt ]]; then
  echo "FAIL suite file: not in the index as robustness.txt with SHA256SUMS unchanged: $(ls -R "$g0")"
  fails=$((fails + 1))
fi
badtop=$(suite badtop .)
echo g >"$badtop/Bad Name"
(cd "$badtop" && sha256sum "Bad Name" >>SHA256SUMS)
check "bad suite file" 1 "$badtop" "is not a suite file to archive"
# A file named json would be the suite's index mark, SUITE-ID.json.
marker=$(suite marker .)
echo h >"$marker/json"
(cd "$marker" && sha256sum json >>SHA256SUMS)
check "suite file json" 1 "$marker" "json is not a suite file to archive"
toplink=$(suite toplink .)
ln -s "$robust/robustness.txt" "$toplink/robustness.txt"
(cd "$toplink" && sha256sum robustness.txt >>SHA256SUMS)
check "suite file link" 1 "$toplink" "robustness.txt is not a suite file to archive"
# The host's check covers the suite file's copy in the index and the copy
# of SHA256SUMS.
for p in index/g0a-podman/20261209T125900Z-cccc.robustness.txt index/g0a-podman/20261209T125900Z-cccc.SHA256SUMS.part; do
  check "far copy differs ($p)" 1 "$robust" "lab: a file does not match" FAKE_CORRUPT="$p"
  [[ ! -e $g0/index/g0a-podman/20261209T125900Z-cccc.json ]] ||
    { echo "FAIL far copy differs ($p): the index was written"; fails=$((fails + 1)); }
done

check unapproved 1 "$(suite unapproved '.unapproved = true')" "not approved"
check "not analyzed" 1 "$(suite pending '.runs[1].result = null')" "not analyzed"
check "bad run ID" 1 "$(suite badid '.runs[1].runID = "x; rm -rf ~"')" "not a run or suite ID"
changed=$(suite changed .)
echo d >"$changed/$r2/run.json"
check "changed file" 1 "$changed" "does not match"

unlisted=$(suite unlisted .)
echo e >"$unlisted/$r1/extra.wav"
check "unlisted file" 1 "$unlisted" "$r1/extra.wav is not listed"
link=$(suite link .)
ln -s /etc/hostname "$link/$r1/link"
check "unlisted link" 1 "$link" "$r1/link is not listed"

# A name is checked as SHA256SUMS lists it, spaces included.
spaces=$(suite spaces .)
echo i >"$spaces/$r1/x "
(cd "$spaces" && sha256sum "$r1/x " >>SHA256SUMS)
check "name with spaces" 0 "$spaces"
[[ -f "$g0/$r1/x " ]] || { echo "FAIL name with spaces: no '$r1/x '"; fails=$((fails + 1)); }
lead=$(suite lead .)
echo j >"$lead/ y"
(cd "$lead" && sha256sum " y" >>SHA256SUMS)
check "suite file with a space" 1 "$lead" " y is not a suite file to archive"

escaped=$(suite escaped .)
echo k >"$escaped/$r1/a\\b"
(cd "$escaped" && sha256sum "$r1/a\\b" >>SHA256SUMS)
check "escaped name" 1 "$escaped" "SHA256SUMS escapes the name $r1/a\\\\b"

# The host's check fails on a copy that differs, and the suite's index,
# its mark of an archived suite, is not written.
check "far copy differs" 1 "$ok" "lab: a file does not match" FAKE_CORRUPT="$r1/run.json"
[[ ! -e $g0/index/g0a-podman/20261209T125900Z-cccc.json ]] ||
  { echo "FAIL far copy differs: the index was written"; fails=$((fails + 1)); }

# A suite archived already, in part, is not archived again over it.
idx=index/g0a-podman/20261209T125900Z-cccc
for p in "$r2" "$idx.json" "$idx.SHA256SUMS" "$idx.SHA256SUMS.part" "$idx.robustness.txt"; do
  rm -rf "${tmp:?}/home" && mkdir -p "$(dirname "$tmp/home/dra-voip-evidence/G0/$p")"
  touch "$tmp/home/dra-voip-evidence/G0/$p"
  rc=0
  PATH="$tmp/bin:$PATH" FAKE_HOME=$tmp/home "$hack/archive-suite.sh" "$robust" lab >/dev/null 2>"$tmp/err" || rc=$?
  if [[ $rc != 1 ]] || [[ -e $tmp/home/dra-voip-evidence/G0/$r1 ]]; then
    echo "FAIL archived already ($p): exit $rc, $r1 copied: $(ls "$tmp/home/dra-voip-evidence/G0")"
    fails=$((fails + 1))
  fi
done

((fails == 0)) || exit 1
echo "archive-suite: all checks pass"
