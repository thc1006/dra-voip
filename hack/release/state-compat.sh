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

# Usage: hack/release/state-compat.sh DIR
#
# Checks state.db between the code of the current directory's checkout and
# the newest release vX.Y.Z before its HEAD, in the order of an upgrade and
# a downgrade, writes the record to DIR/compat.md and, when it ends without
# an error, true or false to DIR/applicable:
#   this       this commit's dra-voip-node, built by build-binary.sh into
#              DIR/current, exports testdata/state/HEAD as stored;
#   old        the release's dra-voip-node, built by build-binary.sh into
#              DIR/previous, exports the fixture of its tag as stored;
#   upgrade    this code opens that fixture, migrates it and exports it as
#              stored: TestReleaseFixtures, with the fixture copied to
#              internal/state/testdata/state/<release> unless it is there;
#   downgrade  the release's binary verifies the state.db this code writes,
#              testdata/state/HEAD, and the one this code migrated from the
#              release's fixture, each as usable, or refuses it as a schema
#              it does not read.
# Before the first release only the first check applies. Any check that
# cannot run fails, the build of a binary included.

set -o errexit -o nounset -o pipefail

if (($# != 1)); then
  echo "usage: $0 DIR" >&2
  exit 2
fi
mkdir -p "$1"
out=$(cd "$1" && pwd)
hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
go=${GO:-go}
fixture=internal/state/testdata/state
record=$out/compat.md

# A failing git tag stops the script; only finding no release is not an error.
tags=$(git tag --merged HEAD --no-contains HEAD --list 'v*' --sort=-v:refname)
prev=$(grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' <<<"$tags" | head -n 1) || true

# copy FILE: a copy of FILE in $out with mode 0600, as the node opens it.
copy() {
  local c
  c=$(mktemp "$out/state.XXXXXX")
  cat "$1" >"$c"
  echo "$c"
}
# uuid EXPORT: the product UUID the export's meta holds.
uuid() {
  jq -r 'select(.decoded.productUUID? != null) | .decoded.productUUID' "$1"
}
# exported NODE DIR WHAT fails unless NODE, the dra-voip-node of WHAT,
# exports the fixture in DIR as stored.
exported() {
  "$1" state export "$(copy "$2/state.db")" "$(uuid "$2/export.jsonl")" >"$out/exported.jsonl"
  if ! cmp -s "$out/exported.jsonl" "$2/export.jsonl"; then
    echo "state-compat.sh: $3's dra-voip-node exports its fixture otherwise than stored" >&2
    diff "$2/export.jsonl" "$out/exported.jsonl" | head -n 20 >&2 || true
    exit 1
  fi
}

"$hack/build-binary.sh" HEAD dra-voip-node "$out/current" >&2
exported "$out/current/dra-voip-node" "$fixture/HEAD" "this commit"
this="| this | this commit's dra-voip-node exports its own fixture | as stored |"

if [[ -z $prev ]]; then
  {
    echo '### state.db across releases'
    echo
    echo 'Not applicable: no release vX.Y.Z comes before this commit, so there is no'
    echo 'earlier dra-voip-node or state fixture to check against.'
    echo
    echo '| Step | Check | Result |'
    echo '|---|---|---|'
    echo "$this"
  } | tee "$record"
  echo false >"$out/applicable"
  exit 0
fi

"$hack/build-binary.sh" "$prev" dra-voip-node "$out/previous" >&2
node=$out/previous/dra-voip-node
old=$out/fixture
mkdir -p "$old"
git archive "$prev" "$fixture/HEAD" | tar -x -C "$old" --strip-components=5
for f in state.db export.jsonl SHA256SUMS; do
  [[ -f $old/$f ]] || { echo "state-compat.sh: $prev has no $fixture/HEAD/$f" >&2; exit 1; }
done

exported "$node" "$old" "$prev"

if [[ -d $fixture/$prev ]]; then
  diff -r "$old" "$fixture/$prev" >&2 || {
    echo "state-compat.sh: $fixture/$prev differs from the fixture of the tag" >&2
    exit 1
  }
else
  cp -r "$old" "$fixture/$prev"
fi
DRAVOIP_MIGRATED_DIR=$out/migrated "$go" test -count=1 -run '^(TestHeadFixture|TestReleaseFixtures)$' ./internal/state/ >&2

# downgrade FILE WHAT: sets result to how the release's binary verifies
# FILE, the state.db WHAT.
downgrade() {
  local rc=0 verdict evidence
  "$node" state verify "$(copy "$1")" "$(uuid "$fixture/HEAD/export.jsonl")" 0 >"$out/downgrade.json" || rc=$?
  read -r verdict evidence < <(jq -r '"\(.verdict) \(.evidence // "")"' "$out/downgrade.json") || true
  if ((rc == 80)) && [[ $verdict == 0 ]]; then
    result='reads it as usable'
  elif ((rc == 82)) && [[ $verdict == 2 && $evidence == 'schema '* ]]; then
    result="refuses it: $evidence"
  else
    echo "state-compat.sh: $prev's dra-voip-node verifies $2 with exit status $rc: $(<"$out/downgrade.json")" >&2
    exit 1
  fi
}
downgrade "$fixture/HEAD/state.db" "this code's state.db"
written=$result
downgrade "$out/migrated/$prev/state.db" "the state.db this code migrated from its fixture"

{
  echo "### state.db across releases: $prev and this commit"
  echo
  echo '| Step | Check | Result |'
  echo '|---|---|---|'
  echo "$this"
  echo "| old | $prev's dra-voip-node exports its own fixture | as stored |"
  echo "| upgrade | this code opens, migrates and exports $prev's fixture | as stored |"
  echo "| downgrade | $prev's dra-voip-node verifies the state.db this code writes | $written |"
  echo "| downgrade | $prev's dra-voip-node verifies the state.db this code migrated from its fixture | $result |"
  echo
  jq -r '"dra-voip-node of \(.ref): commit \(.commit), tree \(.tree), GOTOOLCHAIN \(.gotoolchain), sha256 \(.sha256)"' \
    "$out/previous/dra-voip-node.json"
  echo
  echo '```'
  cat "$out/previous/dra-voip-node.sbom.txt"
  echo '```'
} | tee "$record"
echo true >"$out/applicable"
