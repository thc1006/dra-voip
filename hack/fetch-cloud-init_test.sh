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

# Usage: hack/fetch-cloud-init_test.sh
#
# Runs hack/fetch-cloud-init.sh with a stubbed host and download, two fake
# packages and a fake Python, so it needs no network. Set VERBOSE=1 to print
# passing checks too.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script=$hack/fetch-cloud-init.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fails=0 passes=0 rc=0 err='' out=''
dir=$tmp/ci

sum() { sha256sum "$1" | cut -d' ' -f1; }
# deb NAME FILE...: a package that holds each FILE with its name as content.
deb() {
  local name=$1 f
  shift
  mkdir -p "$tmp/src/$name/DEBIAN"
  printf 'Package: %s\nVersion: 1\nArchitecture: all\nMaintainer: t\nDescription: t\n' "$name" >"$tmp/src/$name/DEBIAN/control"
  for f in "$@"; do
    mkdir -p "$tmp/src/$name/$(dirname "$f")"
    echo "$f" >"$tmp/src/$name/$f"
  done
  dpkg-deb --root-owner-group -b "$tmp/src/$name" "$tmp/fake/$name.deb" >/dev/null
}
mkdir -p "$tmp/fake" "$tmp/py/python/bin"
deb cloud-init usr/bin/cloud-init
# The fake loader prints how the wrapper runs it.
loader=$tmp/src/libfake/usr/lib/x86_64-linux-gnu/ld-linux-x86-64.so.2
mkdir -p "$(dirname "$loader")"
# shellcheck disable=SC2016 # expanded by the fake.
printf '#!/bin/sh\necho "$PYTHONPATH loader $*"\n' >"$loader"
chmod 0755 "$loader"
deb libfake usr/lib/x86_64-linux-gnu/libfake.so.1
printf '#!/bin/sh\n' >"$tmp/py/python/bin/python3"
chmod 0755 "$tmp/py/python/bin/python3"
tar -czf "$tmp/fake/python.tar.gz" -C "$tmp/py" python
py=$(sum "$tmp/fake/python.tar.gz") ci=$(sum "$tmp/fake/cloud-init.deb") lib=$(sum "$tmp/fake/libfake.deb")

cat >"$tmp/driver.sh" <<'DRIVER'
source "$SCRIPT"
host() { echo "$FAKE_HOST"; }
fetch() {
  echo "$1" >>"$FAKE_LOG"
  if [[ -n $FAKE_DOWN && $1 == "$FAKE_DOWN"* ]]; then return 22; fi
  case $1 in
    */python.tar.gz) cp "$FAKE/python.tar.gz" "$2" ;;
    */cloud-init_1%2Bdeb13u1_all.deb) cp "$FAKE/cloud-init.deb" "$2" ;;
    */libfake_1_amd64.deb) cp "$FAKE/libfake.deb" "$2" ;;
    *) return 22 ;;
  esac
}
mirrors=(https://one.example/debian https://two.example/debian)
python_url=https://py.example/python.tar.gz python_sum=$FAKE_PY
debs=("$FAKE_CI pool/c/cloud-init_1+deb13u1_all.deb" "$FAKE_LIB pool/l/libfake_1_amd64.deb")
main "$@"
DRIVER

# run [VAR=VALUE...]: runs the script on DIR with every sum matching unless
# overridden, as in "run FAKE_PY=0".
run() {
  rm -f "$tmp/fetch.log"
  rc=0
  env SCRIPT="$script" FAKE="$tmp/fake" FAKE_LOG="$tmp/fetch.log" FAKE_HOST=Linux/x86_64 FAKE_DOWN= \
    FAKE_PY="$py" FAKE_CI="$ci" FAKE_LIB="$lib" "$@" bash "$tmp/driver.sh" "$dir" >"$tmp/out" 2>"$tmp/err" || rc=$?
  out=$(<"$tmp/out") err=$(<"$tmp/err")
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
fetched() { [[ $(cat "$tmp/fetch.log" 2>/dev/null) == "$1" ]]; }
has() { grep -qF "$1" <<<"$err"; }
fresh() { rm -rf "$dir"; }
left() { [[ -z $(find "$dir" -maxdepth 1 -name '.fetch.*' 2>/dev/null) ]]; }

pins=$(
  # shellcheck source=/dev/null
  source "$script"
  # shellcheck disable=SC2154 # set by the script.
  for p in "$python_sum" "${debs[@]}"; do [[ $p =~ ^[0-9a-f]{64}( pool/main/[^ ]+\.deb)?$ ]] || echo "bad pin: $p"; done
  echo "${#debs[@]} packages, cloud-init ${debs[0]##*/}"
)
check "pins every download with a sha256" test "$pins" == "33 packages, cloud-init cloud-init_25.1.4-1+deb13u1_all.deb"

fresh
run FAKE_HOST=Darwin/arm64
check "other host fails" test "$rc" -ne 0
check "other host is reported" has "linux amd64 only, not Darwin/arm64"
check "other host downloads nothing" fetched ""

run
check "match succeeds" test "$rc" -eq 0
check "match fetches Python, then each package from the first mirror" fetched "https://py.example/python.tar.gz
https://one.example/debian/pool/c/cloud-init_1%2Bdeb13u1_all.deb
https://one.example/debian/pool/l/libfake_1_amd64.deb"
check "match prints the command" test "$out" == "$dir/current/cloud-init"
check "match unpacks the packages" test -f "$dir/current/root/usr/bin/cloud-init" -a -f "$dir/current/root/usr/lib/x86_64-linux-gnu/libfake.so.1"
check "match keeps no download" test ! -e "$dir/current/python.tar.gz" -a ! -e "$dir/current/pkg.deb"
check "the command runs cloud-init on that Python through the packages' loader" test "$("$out" schema --x)" == \
  "$dir/current/root/usr/lib/python3/dist-packages loader --library-path $dir/current/root/usr/lib/x86_64-linux-gnu $dir/current/python/bin/python3 -s -B $dir/current/root/usr/bin/cloud-init schema --x"

run
check "a DIR with these pins is reused" test "$rc" -eq 0
check "reuse downloads nothing" fetched ""

run FAKE_LIB=0
check "another pin fetches again" test "$rc" -ne 0 -a -s "$tmp/fetch.log"
check "another pin keeps no part download" left

# Another Python build, as a new pin brings, replaces the one installed.
cp "$tmp/fake/python.tar.gz" "$tmp/python-1.tar.gz"
echo '# build 2' >>"$tmp/py/python/bin/python3"
tar -czf "$tmp/fake/python.tar.gz" -C "$tmp/py" python
run FAKE_PY="$(sum "$tmp/fake/python.tar.gz")"
check "another Python pin succeeds" test "$rc" -eq 0
check "another Python pin fetches Python again" grep -qxF https://py.example/python.tar.gz "$tmp/fetch.log"
check "another Python pin installs that build" grep -qxF '# build 2' "$dir/current/python/bin/python3"
mv "$tmp/python-1.tar.gz" "$tmp/fake/python.tar.gz"

fresh
run FAKE_DOWN=https://one.example/
check "a mirror down falls back to the next" test "$rc" -eq 0
check "the next mirror gets each package" test "$(grep -c '^https://two.example/' "$tmp/fetch.log")" -eq 2

for c in "python.tar.gz FAKE_PY=$ci" "pkg.deb FAKE_CI=$lib"; do
  read -r name set <<<"$c"
  fresh
  run "$set"
  check "${set%%=*} fails" test "$rc" -ne 0
  check "${set%%=*} is reported" has "sha256 mismatch for $name"
  check "${set%%=*} installs nothing" test ! -e "$dir/current"
  check "${set%%=*} keeps no part download" left
done

if ((fails)); then
  echo "fetch-cloud-init_test.sh: $fails failed, $passes passed" >&2
  exit 1
fi
echo "fetch-cloud-init_test.sh: $passes passed"
