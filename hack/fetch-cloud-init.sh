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

# Usage: hack/fetch-cloud-init.sh [DIR]
#
# Puts cloud-init 25.1.4, the version in the lab's Debian 13 image, into DIR,
# _output/cloud-init by default, and prints the path of DIR/cloud-init, which
# runs it: TestCloudInitSchema in test/media/lab takes it from
# DRAVOIP_CLOUD_INIT. The Debian 13 packages it needs for cloud-init schema,
# netplan's Python API included, are unpacked, not installed, and run on a
# CPython 3.13 build, the Python their extension modules are built for. It
# runs with Debian 13's C library and shared libraries through their own
# dynamic loader: libnetplan needs glibc 2.38, which Debian 12 lacks, and
# cloud-init skips the network config on a host with netplan but no API.
# Each download must match the sha256 pinned below. A DIR that holds these
# pins is kept. Linux amd64 only.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

# From trixie's Packages index. deb.debian.org drops a version that a point
# release replaces; snapshot.debian.org keeps it.
debs=(
  "1b120a44110e7234c9cf9ccde78fb5d5ea1292c94ef0ca70d09a580f72980df3 pool/main/c/cloud-init/cloud-init_25.1.4-1+deb13u1_all.deb"
  "72cee7fff9e57e8410956e3071ffe910d9de14ddedf14d598a616319428b369c pool/main/p/python-attrs/python3-attr_25.3.0-1_all.deb"
  "8f439d6e7f92c67644e33b050a2988886923112d21e37b55a0a3404a846f659c pool/main/c/configobj/python3-configobj_5.0.9-1_all.deb"
  "3271804134e18dbc8dbd146f58399817789373e86a58be44d10ce159cf8c4600 pool/main/j/jinja2/python3-jinja2_3.1.6-1_all.deb"
  "431bf89846f6c5d0dd33b89c779d50fb57ff8446eb32285d4194601169420a2d pool/main/p/python-json-patch/python3-jsonpatch_1.32-5_all.deb"
  "f2bea696a502de3dc54decb19671ffc4224194781d9272a2d8b176ecd2f87e8d pool/main/p/python-json-pointer/python3-json-pointer_2.4-3_all.deb"
  "e826c2777771ca3852bf3ea4c5df11d8bec99648375c849225eb557411d1b694 pool/main/p/python-jsonschema/python3-jsonschema_4.19.2-6_all.deb"
  "1057cbd1dbb47ca26400c4f96fff24249ef1a3d8300390740051d09b1488dac8 pool/main/p/python-jsonschema-specifications/python3-jsonschema-specifications_2023.12.1-2_all.deb"
  "f82dbd759e6b9c111dc764b3ce7744633d0c97948aaa77294984b80e9db44a24 pool/main/m/markupsafe/python3-markupsafe_2.1.5-1+b3_amd64.deb"
  "96246105498eccac13513e18cfc1771ce9644b559e22d60bb518dcffeb4eeb73 pool/main/p/python-oauthlib/python3-oauthlib_3.2.2-3_all.deb"
  "225df288973a2930418f95d71f6ab075c0f0a1fbb5f42c44f53330738de9d89b pool/main/r/referencing/python3-referencing_0.36.2-1_all.deb"
  "dd015869b0ba0663a8f252995329c2c630e11bd588f0018b63075a54b6c0a9f0 pool/main/r/rpds-py/python3-rpds-py_0.21.0-2+b1_amd64.deb"
  "cd1caa92b2860d1de83311cb77f9fab1ee66034ef997cc436d41a1707458666d pool/main/s/six/python3-six_1.17.0-1_all.deb"
  "0019c4e7848c83a0d6bcb78cca902b5cdb1714aa6370ba01955b1fed6f667056 pool/main/p/pyyaml/python3-yaml_6.0.2-1+b2_amd64.deb"
  "7d271bd47c6647b16aec9facc656c39eca763062ec392aea615dd6597b8304c2 pool/main/r/requests/python3-requests_2.32.3+dfsg-5+deb13u1_all.deb"
  "8132c30c09060562e540025a5d5b1ee9dd3496234c36eab57339e8b94f9e6b38 pool/main/p/python-urllib3/python3-urllib3_2.3.0-3+deb13u2_all.deb"
  "5cf05020b0e5c523ace373a4feac7e074de3e95df30b5a2d584842accba6e60b pool/main/p/python-idna/python3-idna_3.10-1+deb13u1_all.deb"
  "939b1a979218ec23b5f9469e2ad8a809de588f586bbaf3292b4e617d987824bd pool/main/p/python-certifi/python3-certifi_2025.1.31+ds-1_all.deb"
  "84acc2d79eb675e00c41a8031157e87529a97bc550430d9a6146069285fee8bc pool/main/p/python-charset-normalizer/python3-charset-normalizer_3.4.2-1_amd64.deb"
  "007b5541494d01127d367385cff32caf976c3cf3e4300554d34b1579d5461180 pool/main/n/netplan.io/libnetplan1_1.1.2-7_amd64.deb"
  "7cfe53f3eff772127fd22e503876e3dd2b34b4c2a68fe9a524ce214e5bb7927a pool/main/p/python-cffi/python3-cffi-backend_1.17.1-3_amd64.deb"
  "910a9ed9403408af11b26e6461e448c10f5bbef59a2b427e74ea277fff76a9c6 pool/main/n/netplan.io/python3-netplan_1.1.2-7_amd64.deb"
  # The C library and what libnetplan and the extension modules load, so
  # that none comes from the host.
  "b59b0625cd1a791375d40dab23a4d5d3d0641e3d0a773501becdc3725b7f99cf pool/main/g/glibc/libc6_2.41-12+deb13u5_amd64.deb"
  "e2baf92c57d1db1753e5781a61450d9a01e7833c7bd2dfe87776a6811c11ecc2 pool/main/g/glib2.0/libglib2.0-0t64_2.84.4-3~deb13u5_amd64.deb"
  "8a5475402801de445a17887bb72d03613565a6a84b216b4b606d1462c613eeb2 pool/main/liby/libyaml/libyaml-0-2_0.2.5-2_amd64.deb"
  "c1bf4c4c3ff48c57fabf93307dfb56996b60cfa33927afc4158b5db36fb2721e pool/main/u/util-linux/libuuid1_2.41.5-0+deb13u1_amd64.deb"
  "6d00f45f2e80e078e906e3eedecd3ba6913e39fef49bff361ee583f17f00ec05 pool/main/u/util-linux/libmount1_2.41.5-0+deb13u1_amd64.deb"
  "81535f3c2c0efc732965907c8749103a0a26377c761622c9ce39b4c92dcde52f pool/main/u/util-linux/libblkid1_2.41.5-0+deb13u1_amd64.deb"
  "0ebdc340de33333639c3c63874cd4b15ac2e83dfa1ef3053b7eefaf4919f4f68 pool/main/libf/libffi/libffi8_3.4.8-2_amd64.deb"
  "e226f661d918f04daf38cdbc4806b7ed7d6ef95c7eb0ade692fc350e31970040 pool/main/p/pcre2/libpcre2-8-0_10.46-1~deb13u3_amd64.deb"
  "68bb8d32bd8d6d7d2f5952a169db03d1484b46ae1e52abccdec42a19dccea5d5 pool/main/libs/libselinux/libselinux1_3.8.1-1_amd64.deb"
  "8c27c342230503b73dfde629642c3b352e87b554e06d60cf58772f236a305ceb pool/main/z/zlib/zlib1g_1.3.dfsg+really1.3.1-1+deb13u1_amd64.deb"
  "3c71917b490d1a17aed43196a2787a256ecf060526cdb20216a74bedc061b150 pool/main/g/gcc-14/libgcc-s1_14.2.0-19_amd64.deb"
  "212b399aae2f7299203d261a57e49372e09565a9a5ea971905f94a3960366c05 pool/main/g/gcc-14/libatomic1_14.2.0-19_amd64.deb"
)
mirrors=(https://deb.debian.org/debian https://snapshot.debian.org/archive/debian/20261201T000000Z)
python_url=https://github.com/astral-sh/python-build-standalone/releases/download/20260901/cpython-3.13.15%2B20260901-x86_64-unknown-linux-gnu-install_only_stripped.tar.gz
python_sum=8a689a077337bea6d1c4bc0b7df1d52fcaa28f5f67e50df8bf417c1e3f9d8874

host() { echo "$(uname -s)/$(uname -m)"; }

# As in fetch-helm.sh: each try has connect_timeout and max_time, and a run
# downloads for at most budget seconds. The Python build is about 20 MB.
connect_timeout=20 max_time=120 retries=3 budget=300

fetch() { # URL FILE
  local left=$((budget - SECONDS)) rc=0
  if ((left <= 0)); then
    echo "fetch-cloud-init.sh: the ${budget}s download budget is used up before $1" >&2
    return 1
  fi
  timeout "$left" curl --fail --silent --show-error --location --proto '=https' --retry "$retries" \
    --retry-all-errors --connect-timeout "$connect_timeout" --max-time "$max_time" -o "$2" "$1" || rc=$?
  if ((rc == 124)); then
    echo "fetch-cloud-init.sh: the ${budget}s download budget ran out during $1" >&2
  fi
  return "$rc"
}

verify() { # FILE PINNED
  local got
  got=$(sha256sum "$1")
  got=${got%% *}
  [[ $got == "$2" ]] && return 0
  echo "fetch-cloud-init.sh: sha256 mismatch for ${1##*/}: got $got, pinned $2" >&2
  return 1
}

# fetch_deb SUM PATH FILE tries each mirror in turn.
fetch_deb() {
  local m
  for m in "${mirrors[@]}"; do
    if fetch "$m/${2//+/%2B}" "$3" && verify "$3" "$1"; then return 0; fi
  done
  return 1
}

# pins names what DIR holds once install has made it.
pins() { printf '%s\n' "$python_sum" "${debs[@]}" | sha256sum | cut -c1-64; }

# install DIR runs in a subshell, so its trap removes a part download. It
# builds in a temp dir inside DIR and renames it, so DIR/current is whole.
install() (
  local dir=$1 tmp entry
  mkdir -p "$dir"
  tmp=$(mktemp -d "$dir/.fetch.XXXXXX")
  trap 'rm -rf "$tmp"' EXIT
  fetch "$python_url" "$tmp/python.tar.gz"
  verify "$tmp/python.tar.gz" "$python_sum"
  tar -xzf "$tmp/python.tar.gz" -C "$tmp"
  for entry in "${debs[@]}"; do
    fetch_deb "${entry%% *}" "${entry#* }" "$tmp/pkg.deb"
    dpkg-deb -x "$tmp/pkg.deb" "$tmp/root"
  done
  rm -f "$tmp/python.tar.gz" "$tmp/pkg.deb"
  cat >"$tmp/cloud-init" <<'EOF'
#!/bin/sh
d=$(dirname "$(readlink -f "$0")")
lib=$d/root/usr/lib/x86_64-linux-gnu
PYTHONPATH=$d/root/usr/lib/python3/dist-packages exec "$lib/ld-linux-x86-64.so.2" --library-path "$lib" \
  "$d/python/bin/python3" -s -B "$d/root/usr/bin/cloud-init" "$@"
EOF
  chmod 0755 "$tmp/cloud-init"
  pins >"$tmp/pins"
  rm -rf "$dir/current"
  mv "$tmp" "$dir/current"
)

main() {
  if [[ $(host) != Linux/x86_64 ]]; then
    echo "fetch-cloud-init.sh: linux amd64 only, not $(host)" >&2
    exit 1
  fi
  local dir=${1:-$root/_output/cloud-init}
  if [[ ! -x $dir/current/cloud-init || $(cat "$dir/current/pins" 2>/dev/null) != "$(pins)" ]]; then
    install "$dir"
  fi
  echo "$dir/current/cloud-init"
}

# Sourcing defines the functions only, for hack/fetch-cloud-init_test.sh.
if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  main "$@"
fi
