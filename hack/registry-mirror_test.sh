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

# Usage: hack/registry-mirror_test.sh
#
# Runs hack/registry-mirror.sh with HOME and daemon.json in a temp dir and
# fake sudo, systemctl and docker on PATH; the fake docker lists the
# mirrors of daemon.json after a restart, and sudo cat fails with
# FAKE_READ_FAIL set. Set VERBOSE=1 to print passing checks too.

set -o errexit -o nounset -o pipefail

script=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/registry-mirror.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 rc=0 err=

mkdir "$tmp/bin"
cat >"$tmp/bin/sudo" <<'EOF2'
#!/usr/bin/env bash
[[ $1 != cat || -z $FAKE_READ_FAIL ]] || exit 1
exec "$@"
EOF2
cat >"$tmp/bin/systemctl" <<'EOF2'
#!/usr/bin/env bash
echo "$*" >>"$FAKE_LOG"
[[ -z $FAKE_IGNORE ]] || exit 0
jq -r '."registry-mirrors"[]? + "/"' "$FAKE_DAEMON" >"$FAKE_DAEMON.mirrors"
EOF2
cat >"$tmp/bin/docker" <<'EOF2'
#!/usr/bin/env bash
cat "$FAKE_DAEMON.mirrors" 2>/dev/null || true
EOF2
chmod +x "$tmp"/bin/*
export FAKE_LOG=$tmp/log FAKE_DAEMON=$tmp/daemon.json FAKE_IGNORE='' FAKE_READ_FAIL=''

run() { # RUNTIME
  rm -rf "$tmp/runner" "$tmp/log" "$FAKE_DAEMON.mirrors"
  mkdir "$tmp/runner"
  rc=0
  HOME=$tmp/runner CONTAINER_RUNTIME=$1 PATH=$tmp/bin:$PATH \
    bash -c 'source "$1" && daemon=$FAKE_DAEMON && main' _ "$script" >/dev/null 2>"$tmp/err" || rc=$?
  err=$(<"$tmp/err")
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
    printf '%s\n' "$err" | sed 's/^/    /'
  fi
}
conf=$tmp/runner/.config/containers/registries.conf.d/50-docker-io-mirror.conf

rm -f "$FAKE_DAEMON"
run podman
check "podman succeeds" test "$rc" -eq 0
check "podman mirrors docker.io on mirror.gcr.io for digests only" test "$(tr -d ' ' <"$conf" | tr '\n' ,)" == \
  '[[registry]],prefix="docker.io",location="docker.io",,[[registry.mirror]],location="mirror.gcr.io",pull-from-mirror="digest-only",'
check "podman leaves docker alone" test ! -e "$FAKE_DAEMON" -a ! -e "$tmp/log"

echo '{"exec-opts": ["native.cgroupdriver=cgroupfs"], "registry-mirrors": ["https://old.example"]}' >"$FAKE_DAEMON"
run docker
check "docker succeeds" test "$rc" -eq 0
check "docker keeps the daemon's other settings" test \
  "$(jq -c . "$FAKE_DAEMON")" == '{"exec-opts":["native.cgroupdriver=cgroupfs"],"registry-mirrors":["https://mirror.gcr.io"]}'
check "docker is restarted" test "$(<"$tmp/log")" == "restart docker"
check "docker leaves podman alone" test ! -e "$conf"

rm -f "$FAKE_DAEMON"
run docker
check "docker without daemon.json succeeds" test "$rc" -eq 0
check "docker without daemon.json gets one" test "$(jq -c . "$FAKE_DAEMON")" == '{"registry-mirrors":["https://mirror.gcr.io"]}'

echo '{"debug": false}' >"$FAKE_DAEMON"
FAKE_READ_FAIL=1 run docker
check "an unreadable daemon.json fails" test "$rc" -ne 0
check "an unreadable daemon.json is left as it was" test "$(jq -c . "$FAKE_DAEMON")" == '{"debug":false}'
check "an unreadable daemon.json restarts nothing" test ! -e "$tmp/log"

FAKE_IGNORE=1 run docker
check "a daemon without the mirror fails" test "$rc" -eq 1
check "a daemon without the mirror is reported" grep -qF "docker does not list mirror.gcr.io" <<<"$err"

run crio
check "another runtime is refused" test "$rc" -eq 2

if ((fails)); then
  echo "registry-mirror_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "registry-mirror_test: $passes checks passed"
