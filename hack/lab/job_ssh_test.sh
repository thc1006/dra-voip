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

# lab.sh runs a labctl job across a real ssh connection to an sshd of this
# user on loopback. When the connection is lost, lab.sh says the job's
# state is unknown; then, and after SIGINT or SIGTERM to ssh or the death
# of lab.sh, the job goes on, and status, cancel and a killed supervisor
# are told apart over new connections. The job is labctl down, whose fake virsh hangs
# and writes a heartbeat while the file hang exists. The test refuses a host
# with a lab.

set -o errexit -o nounset -o pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
"$root/hack/lab/no-lab.sh"
sshd=/usr/sbin/sshd
T=$(mktemp -d)
R=$T/remote
sshd_pid=
cleanup() {
  rm -f "$R/hang"
  if [[ -n $sshd_pid ]]; then kill "$sshd_pid" 2>/dev/null || true; fi
  rm -rf "$T"
}
trap cleanup EXIT
# shellcheck source=hack/lib/selftest.sh
source "$root/hack/lib/selftest.sh"
# sshd runs each command with this shell; a CI user's may be nologin.
login_shell() { "$(getent passwd "$(id -u)" | cut -d: -f7)" -c true; }
needs "$sshd" test -x "$sshd"
needs "login shell that runs commands" login_shell
needs "user namespace" unshare -rm true

mkdir -p "$R/fake" "$R/dra-voip-lab/bin/current"
chmod 0700 "$R/dra-voip-lab"
(cd "$root" && go build -o "$R/dra-voip-lab/bin/current/labctl" ./test/media/cmd/labctl)
# shellcheck disable=SC2016 # the fake expands its own variables
printf '%s\n' '#!/usr/bin/env bash' \
  'tool=${0##*/}' \
  'while [[ $tool == virsh && -e $FAKE/hang ]]; do echo beat >>"$FAKE/heartbeat"; sleep 0.1; done' \
  'if [[ $tool == sudo ]]; then shift 2; tool=$1; shift; fi' \
  'case "$tool $*" in' \
  '  "nft list tables") echo "table inet host_firewall" ;;' \
  '  virsh* | nft* | iptables-save* | ip6tables-save* | ls* | find* | "cat -- /sys/kernel/security/apparmor/profiles") ;;' \
  '  *) echo "fake: no answer for $tool $*" >&2; exit 99 ;;' \
  'esac' >"$R/fake/fake"
chmod +x "$R/fake/fake"
for t in virsh sudo nft ls find; do ln -s fake "$R/fake/$t"; done

ssh-keygen -q -t ed25519 -N '' -f "$T/host_key"
ssh-keygen -q -t ed25519 -N '' -f "$T/user_key"
cp "$T/user_key.pub" "$T/authorized_keys"
# sshd's port is above the host's range for outgoing connections, or below
# it when the range ends at 65535, so that no connection gets it.
read -r lo hi </proc/sys/net/ipv4/ip_local_port_range
if ((hi < 65535)); then first=$((hi + 1)) span=$((65535 - hi)); else first=1024 span=$((lo - 1024)); fi
((span > 0)) || { echo "job_ssh_test: no port outside the range $lo to $hi" >&2; exit 1; }
port=$((first + RANDOM % span))
cat >"$T/sshd_config" <<EOF
ListenAddress 127.0.0.1
Port $port
HostKey $T/host_key
AuthorizedKeysFile $T/authorized_keys
PidFile $T/sshd.pid
UsePAM no
StrictModes no
PasswordAuthentication no
KbdInteractiveAuthentication no
EOF
cat >"$T/ssh_config" <<EOF
Host lab
  HostName 127.0.0.1
  Port $port
  User $(id -un)
  IdentityFile $T/user_key
  IdentitiesOnly yes
  UserKnownHostsFile $T/known_hosts
  StrictHostKeyChecking yes
  BatchMode yes
  ConnectTimeout 10
  ServerAliveInterval 5
  ServerAliveCountMax 6
EOF
echo "[127.0.0.1]:$port $(cat "$T/host_key.pub")" >"$T/known_hosts"
"$sshd" -D -e -f "$T/sshd_config" 2>"$T/sshd.log" &
sshd_pid=$!
end=$((SECONDS + 30))
until ssh -F "$T/ssh_config" lab true 2>/dev/null; do
  ((SECONDS < end)) || { echo "job_ssh_test: sshd on port $port does not answer: $(cat "$T/sshd.log")" >&2; exit 1; }
  sleep 0.1
done

export LAB_HOST=lab LAB_SSH_CONFIG=$T/ssh_config
# labctl runs in a mount namespace of its own in which the libvirt image
# directory is empty: it would refuse even an empty lab directory there,
# which no-lab.sh lets pass.
# shellcheck disable=SC2016 # sh -c expands it
isolated='d=/var/lib/libvirt/images; if [ -d "$d" ]; then mount -t tmpfs tmpfs "$d" || exit 1; fi; exec "$@"'
export LAB_REMOTE_PREFIX="cd '$R' && HOME='$R' FAKE='$R' PATH='$R/fake':\$PATH unshare -rm sh -c '$isolated' sh "
labsh=$root/hack/lab/lab.sh
beats() { { wc -l <"$R/heartbeat"; } 2>/dev/null || echo 0; }
# grows: the heartbeat goes on for another half second.
grows() {
  local n
  n=$(beats)
  sleep 0.5
  (($(beats) > n))
}
supervisor() { sed -n 's/^ *"pid": \([0-9]*\),$/\1/p' "$R/dra-voip-lab/jobs/$1/job.json"; }

# drop HOW: lab.sh run down while hang exists, then the connection is
# dropped HOW: lost (sshd's side of it killed), int or term to ssh, or
# kill to lab.sh. Sets id and rc.
drop() {
  touch "$R/hang"
  rm -f "$R/heartbeat"
  : >"$T/out"
  # A background job starts with SIGINT ignored; ssh must see it.
  env --default-signal=INT "$labsh" run down >"$T/out" 2>&1 &
  local pid=$! ssh_pid=
  for _ in $(seq 300); do
    # Until job wait runs, sshd may still fork, and a kill would miss
    # the new process.
    id=$(sed -n 's/^job //p' "$T/out")
    if [[ -n $id ]] && (($(beats) > 0)) && pgrep -f "job wait -state dra-voip-lab $id" >/dev/null; then
      ssh_pid=$(pgrep -P "$pid" -x ssh || true)
      break
    fi
    sleep 0.1
  done
  rc=0
  if [[ -z $ssh_pid || -z $id ]]; then
    kill -KILL "$pid" 2>/dev/null || true
    fail "$1: the job did not reach virsh, or labctl job wait did not run: $(cat "$T/out")"
    return
  fi
  case $1 in
  lost)
    # sshd serves the connection in a session of its own; its last
    # process outlives a kill of the first.
    local sid own
    own=$(ps -o sid= -p $$ | tr -d " ")
    sid=$(ps -o sid= -p "$(pgrep -n -P "$sshd_pid")" | tr -d " ")
    if [[ -z $sid || $sid == "$own" ]]; then
      fail "lost: no session of sshd's own to kill"
      kill -TERM "$ssh_pid"
    else
      pkill -KILL -s "$sid"
    fi
    ;;
  int) kill -INT "$ssh_pid" ;;
  term) kill -TERM "$ssh_pid" ;;
  kill)
    kill -KILL "$pid"
    kill -TERM "$ssh_pid"
    ;;
  esac
  for _ in $(seq 300); do
    kill -0 "$pid" || break
    sleep 0.1
  done 2>/dev/null
  if kill -KILL "$pid" 2>/dev/null; then
    fail "$1: lab.sh still runs 30 s after the drop"
    kill -TERM "$ssh_pid" || true
  fi
  { wait "$pid"; } 2>/dev/null || rc=$?
  ! grep -qiE 'stopped|canceled|^done' "$T/out" || fail "$1: lab.sh says the job ended: $(cat "$T/out")"
  grows || fail "$1: the job stopped with the connection"
}

# The connection is lost: lab.sh says so, and a new one sees the job
# running and cancels it.
drop lost
((rc == 6)) || fail "lost: lab.sh exited $rc, want 6 for a dropped ssh"
grep -q "job $id goes on, its state is unknown" "$T/out" || fail "lost: no unknown state: $(cat "$T/out")"
out=$("$labsh" status "$id") && rc=0 || rc=$?
[[ $out == running ]] || fail "lost: status printed '$out' (exit $rc), want running"
sup=$(supervisor "$id")
out=$("$labsh" cancel "$id") && rc=0 || rc=$?
[[ $out == canceled && $rc == 0 ]] || fail "lost: cancel printed '$out' (exit $rc), want canceled and 0"
! grows || fail "lost: the job runs on after cancel"
not_alive "$sup" || fail "lost: no supervisor pid, or '$sup' runs on after cancel"
rm -f "$R/hang"
if ! (cd "$R" && HOME=$R FAKE=$R PATH=$R/fake:$PATH unshare -rm sh -c "$isolated" sh dra-voip-lab/bin/current/labctl down >"$T/down" 2>&1); then
  if grep -q locked "$T/down"; then
    fail "lost: the lab lock was kept after cancel: $(cat "$T/down")"
  else
    fail "lost: labctl down after cancel failed: $(cat "$T/down")"
  fi
fi

# SIGINT to ssh; the job ends on its own while nobody is connected.
drop int
((rc != 0)) || fail "int: lab.sh exited 0"
rm -f "$R/hang"
for _ in $(seq 300); do
  [[ -e $R/dra-voip-lab/jobs/$id/done.json ]] && break
  sleep 0.1
done
out=$("$labsh" status "$id") && rc=0 || rc=$?
[[ $out == "done 0" && $rc == 0 ]] || fail "int: status printed '$out' (exit $rc), want done 0"

# SIGTERM to ssh; then the supervisor is killed.
drop term
((rc != 0)) || fail "term: lab.sh exited 0"
kill -KILL "$(supervisor "$id")"
rm -f "$R/hang"
out=$("$labsh" status "$id") && rc=0 || rc=$?
[[ $out == unknown* && $rc == 5 ]] || fail "term: status printed '$out' (exit $rc), want unknown and 5"

# lab.sh itself dies; the job is canceled later.
drop kill
out=$("$labsh" cancel "$id") && rc=0 || rc=$?
[[ $out == canceled && $rc == 0 ]] || fail "kill: cancel printed '$out' (exit $rc), want canceled and 0"
rm -f "$R/hang"

if ((fails > 0)); then
  echo "job_ssh_test: $fails failed" >&2
  exit 1
fi
echo "job_ssh_test: ok"
