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

# Usage: hack/diagrams_test.sh
#
# Runs hack/diagrams.sh on copies of docs/diagrams, with a podman stub for
# rendering. Set VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script=$hack/diagrams.sh
diagrams=$hack/../docs/diagrams
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0

# The stub logs its arguments, reads the source and prints a fixed SVG, or
# fails when STUB_FAIL is set.
mkdir "$tmp/bin"
cat >"$tmp/bin/podman" <<'EOF'
#!/usr/bin/env bash
echo "$*" >>"$STUB_LOG"
cat >/dev/null
[[ -z ${STUB_FAIL:-} ]] || exit 3
echo '<svg id="stub"></svg>'
EOF
chmod +x "$tmp/bin/podman"
export STUB_LOG=$tmp/podman.log

run() { # ARGS...
  rc=0
  PATH=$tmp/bin:$PATH "$script" "$@" >"$tmp/out" 2>"$tmp/err" || rc=$?
}
check() { # NAME COMMAND...
  local name=$1
  shift
  if "$@"; then
    passes=$((passes + 1))
    if [[ ${VERBOSE:-} == 1 ]]; then echo "PASS $name"; fi
  else
    fails=$((fails + 1))
    echo "FAIL $name (rc=$rc)"
    sed 's/^/    /' "$tmp/err"
  fi
}
copy() { # DIR: a fresh copy of docs/diagrams in DIR
  rm -rf "$1"
  mkdir -p "$1"
  cp "$diagrams"/* "$1/"
}
sums() { sha256sum "$1"/*; }
unchanged() { [[ $(sums "$1") == "$2" ]]; }
has_err() { grep -qF "$1" "$tmp/err"; }

d=$tmp/ok
copy "$d"
before=$(sums "$d")
run -check "$d"
check "check passes on the committed files" [ "$rc" -eq 0 ]
check "check writes nothing" unchanged "$d" "$before"

d=$tmp/edited
copy "$d"
echo '    Available --> Retired: retired' >>"$d/block-states.mmd"
before=$(sums "$d")
run -check "$d"
check "source edited: check fails" [ "$rc" -eq 1 ]
check "source edited: names the SVG" has_err "block-states.svg is not rendered from block-states.mmd with this renderer"
check "source edited: names the target" has_err "make diagrams"
check "source edited: check writes nothing" unchanged "$d" "$before"

d=$tmp/stamp-edited
copy "$d"
sed -i '1 s/[0-9a-f]\{8\} -->/00000000 -->/' "$d/block-path.svg"
run -check "$d"
check "hash edited: check fails" [ "$rc" -eq 1 ]

# A copy of the script with another image digest.
mkdir "$tmp/other"
sed 's/@sha256:[0-9a-f]\{8\}/@sha256:00000000/' "$script" >"$tmp/other/diagrams.sh"
chmod +x "$tmp/other/diagrams.sh"
d=$tmp/other-image
copy "$d"
rc=0
"$tmp/other/diagrams.sh" -check "$d" >"$tmp/out" 2>"$tmp/err" || rc=$?
check "another image: check fails" [ "$rc" -eq 1 ]
check "another image: names the renderer" has_err "block-path.svg is not rendered from block-path.mmd with this renderer"

d=$tmp/missing-svg
copy "$d"
rm "$d/block-path.zh-TW.svg"
run -check "$d"
check "SVG missing: check fails" [ "$rc" -eq 1 ]
check "SVG missing: names it" has_err "block-path.zh-TW.svg is missing"

d=$tmp/orphan
copy "$d"
rm "$d/block-states.zh-TW.mmd"
run -check "$d"
check "source removed: check fails" [ "$rc" -eq 1 ]
check "source removed: names the SVG" has_err "block-states.zh-TW.svg has no source"

d=$tmp/render
mkdir "$d"
printf 'flowchart TB\n    a --> b\n' >"$d/one.mmd"
: >"$STUB_LOG"
run "$d"
check "render: exit 0" [ "$rc" -eq 0 ]
want="^<!-- one.mmd sha256 $(sha256sum <"$d/one.mmd" | cut -d' ' -f1), renderer sha256 [0-9a-f]{64} -->$"
check "render: the first line has the hashes of the source and the renderer" grep -qE "$want" <(head -n 1 "$d/one.svg")
check "render: then the SVG" [ "$(tail -n +2 "$d/one.svg")" == '<svg id="stub"></svg>' ]
check "render: offline" grep -qF -- '--network none' "$STUB_LOG"
check "render: image pinned by digest" grep -qE '@sha256:[0-9a-f]{64} ' "$STUB_LOG"
run -check "$d"
check "render: check passes" [ "$rc" -eq 0 ]

d=$tmp/render-fails
mkdir "$d"
printf 'flowchart TB\n    a --> b\n' >"$d/one.mmd"
echo old >"$d/one.svg"
STUB_FAIL=1 run "$d"
check "podman fails: render fails" [ "$rc" -ne 0 ]
check "podman fails: the SVG is kept" [ "$(cat "$d/one.svg")" == old ]

run -check "$tmp/none"
check "no sources: check fails" [ "$rc" -eq 1 ]
run -check a b
check "two directories: usage" [ "$rc" -eq 2 ]

echo "${0##*/}: $passes passed, $fails failed"
((fails == 0))
