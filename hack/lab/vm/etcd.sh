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

# Usage: etcd.sh snapshot|restore NAME
#
# Runs as root on a kubeadm control plane whose etcd has one member.
# snapshot saves etcd to /var/lib/dravoip/etcd/NAME.db, and restore puts
# that back in place of etcd's data. As etcd's recovery guide recommends for
# Kubernetes, the restore raises the revision, by a billion, and marks the
# older ones compacted, so that every watch starts again. That holds only
# for a snapshot saved since the last restore, so restore refuses any other,
# and snapshot refuses a NAME that is there. A restore stops kubelet, the
# API server and etcd alone, and returns once the API server is ready. If
# it cannot put the snapshot's data in place, etcd keeps its own. Both print
# etcdutl's status of the snapshot, one line of JSON. The tools are those of
# etcd's own image.

set -o errexit -o nounset -o pipefail

root=${DRAVOIP_ROOT:-} # tests
usage() { echo "usage: etcd.sh snapshot|restore NAME" >&2; exit 2; }
[[ $# == 2 && $2 =~ ^[a-z0-9][a-z0-9-]*$ ]] || usage
dir=$root/var/lib/dravoip/etcd
db=$dir/$2.db
last=$dir/last-restore
fail() { echo "etcd.sh: $*" >&2; exit 1; }

# flag prints the value of etcd's flag $1.
flag() { sed -n "s/^ *- --$1=//p" "$root/etc/kubernetes/manifests/etcd.yaml"; }

snapshot() {
  local pki=$root/etc/kubernetes/pki/etcd pid bin
  [[ ! -e $db ]] || fail "$db is there"
  pid=$(pgrep -x etcd) || fail "etcd does not run"
  bin=$root/proc/$pid/root/usr/local/bin
  install -d -m 0700 "$dir"
  # The container, and its tools, are gone when a restore needs them.
  cp "$bin/etcdctl" "$bin/etcdutl" "$dir/"
  "$dir/etcdctl" --endpoints https://127.0.0.1:2379 --cacert "$pki/ca.crt" --cert "$pki/server.crt" --key "$pki/server.key" \
    snapshot save "$db" >&2
}

# put_back ends a restore: etcd's data is there again, and kubelet runs.
put_back() {
  [[ -d $data/member ]] || mv "$data/replaced" "$data/member" || true
  systemctl start kubelet
}

restore() {
  local new c
  data=$root$(flag data-dir)
  # Inside data, which may be a mount of its own.
  new=$data/restored
  [[ -s $db && -d $data/member ]] || fail "no $db or no $data/member"
  [[ ! -e $last || $db -nt $last ]] || fail "$db is from before the last restore"
  trap put_back EXIT
  systemctl stop kubelet
  for c in kube-apiserver etcd; do
    crictl ps -q --name "^$c\$" | xargs -r crictl stop --timeout 10 >&2
  done
  rm -rf "$new" "$data/replaced"
  "$dir/etcdutl" snapshot restore "$db" --data-dir "$new" --name "$(flag name)" --initial-cluster "$(flag initial-cluster)" \
    --initial-advertise-peer-urls "$(flag initial-advertise-peer-urls)" --bump-revision 1000000000 --mark-compacted >&2
  mv "$data/member" "$data/replaced"
  mv "$new/member" "$data/member"
  touch "$last"
  systemctl start kubelet
  trap - EXIT
  rm -rf "$new" "$data/replaced"
  for _ in {1..120}; do
    kubectl --kubeconfig "$root/etc/kubernetes/admin.conf" --request-timeout=5s get --raw /readyz >/dev/null 2>&1 && return
    sleep 1
  done
  fail "the API server is not ready 120 tries after the restore"
}

case $1 in
snapshot | restore) "$1" ;;
*) usage ;;
esac
"$dir/etcdutl" snapshot status "$db" --write-out json
