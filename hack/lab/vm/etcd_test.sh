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

# Usage: hack/lab/vm/etcd_test.sh
#
# Runs etcd.sh on a fake root with fakes of etcd's tools, crictl, systemctl
# and kubectl, which log their calls, and of sleep and mv.

# shellcheck disable=SC2016 # fake bodies expand when the fakes run

set -o errexit -o nounset -o pipefail

script=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/etcd.sh
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
R=$T/root image=$T/root/proc/42/root/usr/local/bin
export LOG=$T/log DRAVOIP_ROOT=$R PATH=$T/bin:$PATH
mkdir -p "$T/bin" "$image" "$R/etc/kubernetes/manifests" "$R/data/member"
echo live >"$R/data/member/db"
printf '    - --%s\n' data-dir=/data name=cp initial-cluster=cp=https://192.0.2.1:2380 \
  initial-advertise-peer-urls=https://192.0.2.1:2380 >"$R/etc/kubernetes/manifests/etcd.yaml"

fake() { printf '#!/bin/bash\necho "%s $*" >>"$LOG"\n%s\n' "${1##*/}" "$2" >"$1" && chmod +x "$1"; }
fake "$T/bin/pgrep" 'echo 42'
fake "$T/bin/systemctl" ''
fake "$T/bin/crictl" '[[ $1 != ps ]] || echo "id-${4//[^a-z-]/}"'
fake "$T/bin/sleep" ''
fake "$T/bin/kubectl" '[[ -z ${FAKE_NOT_READY:-} ]]'
# The mv of the snapshot's data fails with FAKE_MV_FAIL.
printf '#!/bin/bash\n[[ -z ${FAKE_MV_FAIL:-} || $1 != */restored/member ]] && PATH=/usr/bin:/bin exec mv "$@"\n' >"$T/bin/mv"
chmod +x "$T/bin/mv"
fake "$image/etcdctl" 'echo saved >"${@: -1}"'
fake "$image/etcdutl" '[[ $2 != status ]] || { echo "{\"revision\": 7}"; exit; }
[[ -z ${FAKE_FAIL:-} ]] || exit 1
mkdir "$5" "$5/member" && cp "$3" "$5/member/db"'

fail() { echo "FAIL $*"; cat "$LOG"; exit 1; }

live() { [[ $(<"$R/data/member/db") == live && $(tail -n 1 "$LOG") == "systemctl start kubelet" ]]; }
db=$R/var/lib/dravoip/etcd/d14.db pki=$R/etc/kubernetes/pki/etcd

[[ $("$script" snapshot d14) == '{"revision": 7}' ]] || fail "the snapshot does not print its status alone"
[[ $(<"$R/data/member/db") == live ]] || fail "the snapshot changed etcd's data"
[[ $(stat -c %a "${db%/*}") == 700 ]] || fail "others can read the snapshots"
grep -qxF "etcdctl --endpoints https://127.0.0.1:2379 --cacert $pki/ca.crt --cert $pki/server.crt --key $pki/server.key snapshot save $db" "$LOG" ||
  fail "etcdctl does not save $db from this etcd"
if "$script" snapshot d14 2>/dev/null; then fail "a second snapshot took the place of the first"; fi

for f in FAKE_FAIL FAKE_MV_FAIL; do
  : >"$LOG"
  if env "$f=1" "$script" restore d14 2>/dev/null; then fail "no error from a restore with $f"; fi
  live || fail "a restore with $f does not leave etcd's data and start kubelet"
done

: >"$LOG"
[[ $("$script" restore d14) == '{"revision": 7}' ]] || fail "the restore does not print the snapshot's status alone"
[[ $(<"$R/data/member/db") == saved && $(ls "$R/data") == member ]] || fail "etcd's data is not the snapshot's alone"
want="systemctl stop kubelet
crictl ps -q --name ^kube-apiserver\$
crictl stop --timeout 10 id-kube-apiserver
crictl ps -q --name ^etcd\$
crictl stop --timeout 10 id-etcd
etcdutl snapshot restore $R/var/lib/dravoip/etcd/d14.db --data-dir $R/data/restored --name cp --initial-cluster cp=https://192.0.2.1:2380 --initial-advertise-peer-urls https://192.0.2.1:2380 --bump-revision 1000000000 --mark-compacted
systemctl start kubelet
kubectl --kubeconfig $R/etc/kubernetes/admin.conf --request-timeout=5s get --raw /readyz
etcdutl snapshot status $R/var/lib/dravoip/etcd/d14.db --write-out json"
[[ $(<"$LOG") == "$want" ]] || fail "the restore's calls are not
$want"

: >"$LOG"
if "$script" restore other 2>/dev/null; then fail "no error from a restore without its snapshot"; fi
if "$script" restore d14 2>/dev/null; then fail "no error from a second restore of a snapshot"; fi
[[ ! -s $LOG ]] || fail "a restore that is refused ran something"
"$script" snapshot later >/dev/null
if FAKE_NOT_READY=1 "$script" restore later 2>/dev/null; then fail "no error when the API server does not get ready"; fi
for args in "" "snapshot" "snapshot ../x" "remove d14"; do
  rc=0
  # shellcheck disable=SC2086 # the words are the arguments
  "$script" $args 2>/dev/null || rc=$?
  ((rc == 2)) || fail "etcd.sh $args exits $rc, not 2"
done
echo "etcd_test: ok"
