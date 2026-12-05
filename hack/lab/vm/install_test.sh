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

# Usage: hack/lab/vm/install_test.sh
#
# Runs install.sh against a fake root with DRAVOIP_ROOT. PATH holds only
# fakes, which append their argv to one log, and links to plain file tools,
# so a command without a fake fails instead of changing this machine. Each
# run starts in an empty directory of its own. Set VERBOSE=1 to print
# passing checks too.

# shellcheck disable=SC2016 # fake bodies expand when the fakes run

set -o errexit -o nounset -o pipefail

vm=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script=$vm/install.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 n=0 err=
cwd_before=$(ls -A)

check() { # NAME COMMAND...
  local name=$1
  shift
  err=
  if "$@"; then
    passes=$((passes + 1))
    if [[ ${VERBOSE:-} == 1 ]]; then echo "PASS $name"; fi
  else
    fails=$((fails + 1))
    echo "FAIL $name"
    if [[ -n $err ]]; then printf '%s\n' "$err" | sed 's/^/    /'; fi
    sed 's/^/    | /' "$T/out" | head -5
  fi
}

# fake NAME BODY: a command that logs its argv, then runs BODY.
fake() {
  printf '#!%s\nprintf "%%s\\n" "%s $*" >>"$FAKE/log"\n%s\n' "$sys/bash" "$1" "$2" >"$T/bin/$1"
  chmod +x "$T/bin/$1"
}

# setup: a fresh case in $T with the image's files in $R and fakes in $T/bin.
setup() {
  T=$tmp/$((n += 1)) R=$tmp/$n/root sys=$tmp/$n/sys
  mkdir -p "$T/bin" "$sys" "$R/etc/dravoip"
  local t
  for t in bash awk cat chmod cp cut grep head mkdir mktemp mv printf rm sed sha256sum sort tr wc; do
    ln -s "$(command -v "$t")" "$sys/$t"
  done
  cat >"$R/etc/dravoip/versions.env" <<'EOF'
DRAVOIP_CONTAINERD_SHA256=CONTAINERD_SHA
DRAVOIP_CONTAINERD_VERSION=2.3.8
DRAVOIP_CRI_TOOLS_DEB=1.37.0-1.1
DRAVOIP_DEBIAN_SNAPSHOT=20261201T000000Z
DRAVOIP_K8S_KEY_FINGERPRINT=DE15B14486CD377B9E876E1A234654DA9A296436
DRAVOIP_K8S_REPO=https://pkgs.k8s.io/core:/stable:/v1.37/deb/
DRAVOIP_KUBERNETES_CNI_DEB=1.9.1-1.1
DRAVOIP_KUBE_DEB=1.37.3-1.1
DRAVOIP_RUNC_SHA256=RUNC_SHA
DRAVOIP_RUNC_VERSION=1.5.3
EOF
  : >"$T/log"
  # dpkg-query prints an installed package and one removed with its
  # config kept, as dpkg-query -W lists both.
  fake dpkg-query 'printf "ii \tchrony\t4.6.1-3\tamd64\nrc \tsystemd-timesyncd\t257.13-1~deb13u1\tamd64\n"'
}

# run ROLE [VMUSER]: runs install.sh for ROLE as VMUSER, dravoip by default,
# in the empty directory $T/cwd; sets rc.
run() {
  rc=0
  mkdir -p "$T/cwd"
  (cd "$T/cwd" && env -i PATH="$T/bin:$sys" HOME="$T/home" FAKE="$T" DRAVOIP_ROOT="$R" \
    "$sys/bash" "$script" "$1" "${2-dravoip}") >"$T/out" 2>&1 || rc=$?
}

ok() {
  [[ $rc == 0 && -f $R/var/lib/dravoip/install-done && ! -e $R/var/lib/dravoip/install-failed ]] || {
    err="rc $rc"
    return 1
  }
}

failed() { # STAGE-PREFIX
  local first
  first=$(head -1 "$R/var/lib/dravoip/install-failed" 2>/dev/null || true)
  [[ $rc != 0 && $first == "$1"* && ! -e $R/var/lib/dravoip/install-done ]] || {
    err="rc $rc, install-failed '$first', want '$1...'"
    return 1
  }
}

# A ua VM with a cold APT cache.
setup
run ua
check "ua: succeeds" ok
check "ua: install-done has the versions" grep -qx 'DRAVOIP_DEBIAN_SNAPSHOT=20261201T000000Z' "$R/var/lib/dravoip/install-done"
check "ua: install-done is readable by the VM user" test "$(stat -c %a "$R/var/lib/dravoip/install-done")" = 644
check "ua: install-done asks dpkg for each package's status" grep -qxF 'dpkg-query -W -f ${db:Status-Abbrev}\t${Package}\t${Version}\t${Architecture}\n' "$T/log"
check "ua: install-done keeps an installed package's status" grep -qxP 'ii \tchrony\t4\.6\.1-3\tamd64' "$R/var/lib/dravoip/install-done"
check "ua: install-done keeps a removed package's status" grep -qxP 'rc \tsystemd-timesyncd\t257\.13-1~deb13u1\tamd64' "$R/var/lib/dravoip/install-done"

# A bad role, user, version line or missing version stops the run, and an
# install-done of an earlier run does not stay next to install-failed.
setup
mkdir -p "$R/var/lib/dravoip"
: >"$R/var/lib/dravoip/install-done"
run nfs
check "usage: unknown role fails" failed usage:
for u in 'bad user' -x '' Dravoip 'a;b'; do
  setup
  run ua "$u"
  check "usage: user '$u' fails" failed usage:
done
setup
sed -i /RUNC_VERSION/d "$R/etc/dravoip/versions.env"
run ua
check "versions: a missing key fails" failed 'read-versions: no DRAVOIP_RUNC_VERSION'
# printf -v would run the $( ) of an array subscript in a key.
for l in "DRAVOIP_A[\$(mkdir $tmp/pwned)]=1" 'DRAVOIP_X=' 'dravoip_x=1' 'DRAVOIP_X'; do
  setup
  echo "$l" >>"$R/etc/dravoip/versions.env"
  run ua
  check "versions: line '$l' fails" failed 'read-versions: bad line'
  check "versions: line '$l' runs nothing" test ! -e "$tmp/pwned"
done

# Nothing writes outside the fake root and the test's own directory.
strays=$(find "$tmp" -path '*/cwd/*' -print | head -5)
check "runs leave their working directories empty" test -z "$strays"
check "the working directory is as it was" test "$(ls -A)" = "$cwd_before"

total=$((passes + fails))
if ((fails)); then
  echo "install_test: $fails of $total checks failed"
  exit 1
fi
echo "install_test: $total checks passed"
