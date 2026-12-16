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

# Usage: hack/build-images_container_test.sh
#
# Runs hack/build-images.sh nft-helper with the real CONTAINER_RUNTIME
# (podman by default) twice and sends it INT, once during the build and once
# during the smoke test. A wrapper first on the script's PATH holds that step
# until the run is checked, so a build from the cache cannot end first and
# the script must stop the step itself. Each run must exit 130, mark its log
# failed and leave no container and no process of its attempt. Rootless podman 5.4
# leaves the working containers of a build it was stopped in: the test
# removes those of the attempt and names them, and leaves other builds'
# containers alone. Needs the runtime and the network the build needs, so
# make verify does not run it.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
runtime=${CONTAINER_RUNTIME:-podman}
out=$root/_output/images
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
real=$(command -v "$runtime")
mkdir "$tmp/bin"
fails=0

fail() {
  echo "FAIL: $*" >&2
  fails=$((fails + 1))
}

# build_containers lists the IDs and names of podman's build containers,
# which only --external shows; docker has none.
build_containers() {
  [[ $runtime == podman ]] || return 0
  podman ps -a --external --format '{{.ID}} {{.Names}} {{.Status}}' | awk '$3 == "Storage" {print $1, $2}' | sort
}

# attempt_bases LOG lists the names podman gives the working containers of
# the build that LOG records: the base image's and each step's image ID.
attempt_bases() {
  sed -n 's|^STEP 1/[0-9]*: FROM \([^ ]*\).*|\1|p' "$1" | sed 's|[@:].*||; s|.*/||'
  sed -n 's/^--> \([0-9a-f]\{12\}\)$/\1/p' "$1"
}

# interrupt PHASE STEP: runs the script, sends INT once PHASE, build or
# smoke, has started the runtime's STEP command, and checks what it leaves.
interrupt() {
  local phase=$1 step=$2 pid attempt ctr rc=0 end=$((SECONDS + 1800)) failed=$fails before bases id name own=()
  before=$(build_containers)
  # Starts STEP and holds it until the checks are done or the test is gone.
  cat >"$tmp/bin/$runtime" <<EOF
#!/usr/bin/env bash
[[ \$1 == $step ]] || exec "$real" "\$@"
"$real" "\$@" &
touch "$tmp/$phase.held"
end=\$((SECONDS + 600))
until [[ -e $tmp/$phase.sent || ! -d $tmp ]] || ((SECONDS > end)); do sleep 0.1; done
wait "\$!"
EOF
  chmod +x "$tmp/bin/$runtime"
  touch "$tmp/start"
  mkdir -p "$out"
  # Its own process group, so INT is not ignored as in a background job.
  set -m
  PATH=$tmp/bin:$PATH CONTAINER_RUNTIME=$runtime "$root/hack/build-images.sh" nft-helper >"$tmp/$phase.out" 2>&1 &
  pid=$!
  set +m
  until [[ -e $tmp/$phase.held ]]; do
    if ! kill -0 "$pid" 2>/dev/null || ((SECONDS > end)); then
      kill -KILL "$pid" 2>/dev/null || true
      fail "$phase: the script ended or ran 1800 s before the $phase"
      sed "s/^/$phase: /" "$tmp/$phase.out" >&2
      return
    fi
    sleep 0.1
  done
  # The attempt's log, as mktemp names it, before any suffix.
  attempt=$(find "$out" -maxdepth 1 -newer "$tmp/start" -regextype posix-extended \
    -regex '.*/nft-helper\.[0-9]{8}T[0-9]{6}Z\.[[:alnum:]]{6}')
  ctr=dravoip-verify-${attempt##*/}
  kill -INT "$pid"
  # The held step is let go only after the checks, so the script must stop
  # it; its signal handling takes about 90 s at most.
  end=$((SECONDS + 120))
  while kill -0 "$pid" 2>/dev/null && ((SECONDS < end)); do sleep 0.1; done
  if kill -0 "$pid" 2>/dev/null; then
    fail "$phase: the script still runs 120 s after INT"
    touch "$tmp/$phase.sent"
  fi
  wait "$pid" || rc=$?
  ((rc == 130)) || fail "$phase: exit $rc, want 130"
  [[ -e $attempt.failed.log ]] || fail "$phase: no $attempt.failed.log"
  [[ -z $("$runtime" ps -aq --filter "name=^$ctr\$") ]] || fail "$phase: container $ctr left"
  ! pgrep -f -- "$attempt" >/dev/null || fail "$phase: processes of $attempt left: $(pgrep -af -- "$attempt")"
  ! pgrep -f -- "$tmp/bin/" >/dev/null || fail "$phase: the held $step left: $(pgrep -af -- "$tmp/bin/")"
  touch "$tmp/$phase.sent"
  # Read once: grep -q in a pipe can end it early, and pipefail then fails it.
  bases=$(attempt_bases "$attempt.failed.log")
  # Other builds on the same store have their own; those are left alone.
  while read -r id name; do
    if [[ $name == *-working-container* ]] && grep -qxF -- "${name%-working-container*}" <<<"$bases"; then
      own+=("$id")
    fi
  done < <(comm -13 <(echo "$before") <(build_containers) | sed '/^$/d')
  if ((${#own[@]})); then
    echo "$phase: removing the attempt's working containers ${own[*]}" >&2
    podman rm --force "${own[@]}" >/dev/null || fail "$phase: could not remove ${own[*]}"
  fi
  ((fails == failed)) || sed "s/^/$phase: /" "$tmp/$phase.out" >&2
}

interrupt build build
interrupt smoke run
if ((fails)); then
  echo "build-images_container_test: $fails failed" >&2
  exit 1
fi
echo "build-images_container_test: passed"
