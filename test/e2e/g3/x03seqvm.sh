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

# x03seqvm.sh does what TestLabSequences needs of root on cp, where
# Kamailio's Pod and etcd run. etcd.sh is beside it.
#
#   x03seqvm.sh kill CONTAINER        SIGKILL it, wait for its next start, and
#                                     print the time of its first log line then
#   x03seqvm.sh logs CONTAINER        print the Pod's log files of it
#   x03seqvm.sh mark TEXT             write TEXT to Kamailio's stderr
#   x03seqvm.sh kamcmd UID GID ARG... run kamcmd on Kamailio's ctl socket
#   x03seqvm.sh second                run another executor for up to 20 s
#   x03seqvm.sh put SET JSON          write SetAuthority SET into etcd
#   x03seqvm.sh snapshot|restore NAME run etcd.sh; a restore ends NAME
#   x03seqvm.sh dbset ID              print how many rows of set ID the set database has
#   x03seqvm.sh kubelet stop|start    of the relay's node, as x03seqlab.sh's key allows

set -o errexit -o nounset -o pipefail

usage() {
  echo "usage: x03seqvm.sh kill|logs CONTAINER | mark TEXT | kamcmd UID GID ARG... | second | put SET JSON | snapshot|restore NAME | dbset ID | kubelet stop|start" >&2
  exit 2
}
fail() { echo "x03seqvm.sh: $*" >&2; exit 1; }

# id [-a] CONTAINER prints the ID of Kamailio's Pod's CONTAINER, with -a
# also when it does not run.
id() { crictl ps "${@:1:$#-1}" -q --latest --name "^${!#}\$" --label io.kubernetes.pod.namespace=kamailio; }
# field ID TEMPLATE prints what crictl knows of a container.
field() { crictl inspect -o go-template --template "$2" "$1"; }
pid() {
  local p
  p=$(field "$(id "$1")" '{{.info.pid}}')
  [[ $p =~ ^[1-9][0-9]*$ ]] || fail "$1 does not run"
  echo "$p"
}

end_container() {
  local old new
  old=$(id "$1")
  kill -KILL "$(pid "$1")"
  for _ in {1..300}; do
    new=$(id "$1" || true)
    if [[ -n $new && $new != "$old" ]] && { [[ $1 != kamailio || $(crictl logs "$new" 2>&1) == *G2-READY* ]]; }; then
      head -n 1 "$(field "$new" '{{.status.logPath}}')" | cut -d ' ' -f 1
      return
    fi
    sleep 0.2
  done
  fail "$1 does not run again after 300 looks"
}

logs() {
  local path f
  path=$(field "$(id -a "$1")" '{{.status.logPath}}')
  for f in $(printf '%s\n' "${path%/*}"/*.log | sort -V); do cat "$f"; done
}

second() {
  local argv
  mapfile -d '' argv <"/proc/$(pid executor)/cmdline"
  timeout 20 crictl exec "$(id executor)" "${argv[@]}"
}

put() {
  local pki=/etc/kubernetes/pki/etcd p
  p=$(pgrep -x etcd) || fail "etcd does not run"
  "/proc/$p/root/usr/local/bin/etcdctl" --endpoints https://127.0.0.1:2379 --cacert "$pki/ca.crt" --cert "$pki/server.crt" --key "$pki/server.key" \
    put "/registry/dra.voip/setauthorities/$1" "$2"
}

dbset() {
  [[ $1 =~ ^[1-9][0-9]*$ ]] || usage
  crictl exec "$(id postgres)" psql -h /run/postgresql -U kamailio -d kamailio -tAc "SELECT count(*) FROM rtpengine WHERE setid = $1"
}

# The key runs only systemctl VERB kubelet there.
kubelet() {
  [[ $1 == stop || $1 == start ]] || usage
  local dir
  dir=$(dirname "$0")
  ssh -i "$dir/kubelet-key" -o BatchMode=yes -o ConnectTimeout=10 -o UserKnownHostsFile="$dir/known_hosts" "dravoip@$(<"$dir/relay-node")" "$1"
}

cmd=${1:-}
shift || usage
case $cmd/$# in
kill/1) end_container "$1" ;;
logs/1) logs "$1" ;;
mark/1) printf '%s\n' "$1" >"/proc/$(pid kamailio)/fd/2" ;;
kamcmd/[3-9]) exec nsenter -t "$(pid kamailio)" -m -S "$1" -G "$2" kamcmd -s unix:/run/kamailio/kamailio_ctl "${@:3}" ;;
second/0) second ;;
put/2) put "$1" "$2" ;;
dbset/1) dbset "$1" ;;
kubelet/1) kubelet "$1" ;;
snapshot/1) "$(dirname "$0")/etcd.sh" snapshot "$1" ;;
restore/1)
  "$(dirname "$0")/etcd.sh" restore "$1"
  rm "/var/lib/dravoip/etcd/$1.db"
  ;;
*) usage ;;
esac
