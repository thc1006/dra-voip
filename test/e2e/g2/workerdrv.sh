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

# The functions that the drivers of the G2 worker cases share, by the
# same names on kind and on the lab. A driver sources this file with
# OUT_DIR as its argument. With STAGE set, as the G3 runner sets it on
# the lab, the driver runs on the lab's cluster through hack/lab/lib.sh;
# otherwise on the kind cluster of the path case, which drv_up makes.

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
if [[ -n ${STAGE:-} ]]; then
  out=$1
  # shellcheck source=hack/lab/lib.sh
  source "$here/../../../hack/lab/lib.sh"
  kc() { k "$@"; }
  step() { log "$@"; }
  fail() {
    log "$@"
    exit 1
  }
  # The lab's wait_for evaluates a command line.
  await() { wait_for "$1" "$(printf '%q ' "${@:3}")" || fail "no $2 within $1 s"; }
  # try_await SECONDS COMMAND... waits as await does, and fails only
  # itself.
  try_await() { wait_for "$1" "$(printf '%q ' "${@:2}")"; }
  node_ip() {
    case $1 in
    cp) echo 10.78.0.10 ;;
    worker-a) echo "$a" ;;
    worker-b) echo "$b" ;;
    ua-1) echo 10.78.0.21 ;;
    ua-2) echo 10.78.0.22 ;;
    *) fail "no address of node $1" ;;
    esac
  }
  node_sh() {
    local ip
    ip=$(node_ip "$1")
    # The VM's login shell is POSIX sh, which cannot read bash's $'...'.
    on "$ip" 'sudo bash -s' <<<"$2"
  }
  # journal is test/e2e/g2/lib.sh's.
  journal() {
    rm -f "$out/$3"
    node_sh "$1" "cat /var/lib/dra-voip/journal/$2/ng.journal" |
      dd of="$out/$3.part" bs=64K iflag=fullblock conv=sparse status=none || { rm -f "$out/$3.part"; return 1; }
    mv "$out/$3.part" "$out/$3"
  }
  # node_put NODE FILE PATH copies FILE to PATH on NODE.
  node_put() { put "$(node_ip "$1")" "$2" "$3"; }
  # k's request timeout would end a watch.
  kc_watch() { kubectl --kubeconfig "$kc" "$@"; }
  # add_relay NS NAME NODE is demo.sh's add_relay: relay NAME in NS on
  # NODE, kept in OUT_DIR/relays, once voip-controller created its Pod.
  add_relay() {
    g2_relay "$1" "$2" "$3" nowait
    mkdir -p "$out/relays"
    k get -n "$1" relay "$2" -o json >"$out/relays/$2.json"
  }
  # unschedulable NS POD is demo.sh's unschedulable: POD has no node, and
  # the scheduler found that no worker can allocate its claim.
  unschedulable() {
    k get -n "$1" pod "$2" -o json | jq -e '.spec.nodeName == null and any(.status.conditions[]?;
      .type == "PodScheduled" and .reason == "Unschedulable" and (.message | contains("cannot allocate all claims")))'
  }
  # The runner installed the chart and the relays before the driver, with
  # the chart's values of the case's row. labcap captures until the exit:
  # the lab's bridge, with both hops of SIP, and on the workers both hops
  # of NG and the media of every block, into OUT_DIR/capture. All of them
  # listen within LABCAP_WAIT seconds, 120 unless set. Fd 3, the lab lock,
  # is closed for labcap, so that the lock ends with the driver. labcap gets
  # the driver's drv_labcap flags too.
  # The trap of TERM runs the exit commands itself: TERM can arrive in the
  # trap of EXIT before drv_exit ignores it, and an exit there skips them.
  # A pipeline that TERM interrupts can end the trap early under errexit.
  drv_up() {
    drv_pid=$BASHPID
    trap drv_exit EXIT
    trap 'set +e; trap - EXIT; drv_exit; exit 143' TERM
    drv_start=$(date +%s)
    bg bash -c "$load" load qemu-system-x86 $$ >"$out/host-load.txt"
    guest_load worker-a rtpengine
    guest_load worker-b rtpengine
    guest_load ua-1 'sipua|pjsua'
    guest_load ua-2 'sipua|pjsua'
    kc get endpointownerships -o json >"$out/endpointownerships.json"
    "$STAGE/bin/labcap" -state "$state" -out "$out" -relays "$out/endpointownerships.json" -ssh "$build/ssh" "${drv_labcap[@]}" 2>"$out/labcap.stderr" 3>&- &
    labcap=$!
    at_exit labcap_stop
    try_await "${LABCAP_WAIT:-120}" test -e "$out/capture/ready" || fail "labcap did not listen in time"
  }
  # labcap_stop stops labcap, unless it did already. labcap then writes
  # the captures' records; its exit status goes to labcap.exit.
  labcap_stop() {
    local rc=0
    [[ -n $labcap ]] || return 0
    # It may have failed and exited already.
    kill "$labcap" || true
    wait "$labcap" || rc=$?
    labcap=
    echo "$rc" >"$out/labcap.exit"
  }
  # capture, capture_signal and capture_kill are as on kind, with tcpdump's
  # PID file in pid_dir on the node: relays run in the host's network.
  pid_dir=/run
  capture() {
    bg node_sh "$worker" "echo \$\$ >$pid_dir/capture-${1##*/}.pid; exec tcpdump -i $2 -l -U --immediate-mode -B 16384 -s 0$(printf ' %q' "${@:3}")" \
      >"$out/$1" 2>"$out/$1.stderr"
    capture_started "$1"
  }
  capture_signal() { node_sh "$worker" "kill -$2 \$(<$pid_dir/capture-${1##*/}.pid)"; }
  capture_kill() {
    node_sh "$worker" "f=$pid_dir/capture-${1##*/}.pid; [[ ! -s \$f ]] || kill -INT \$(<\$f); rm -f \$f" || true
  }
else
  DRAVOIP_DEMO_CLUSTER=${DRAVOIP_DEMO_CLUSTER:-dravoip-g1-g2-$(basename "$0" .sh)}
  # shellcheck source=test/e2e/g2/lib.sh
  source "$here/lib.sh"
  kc() { "${kubectl[@]}" "$@"; }
  kc_watch() { kc "$@"; }
  await() { wait_for "$@"; }
  try_await() {
    local end=$((SECONDS + $1))
    until "${@:2}" >/dev/null 2>&1; do
      ((SECONDS < end)) || return 1
      sleep 2
    done
  }
  node_sh() { "$runtime" exec "$1" bash -c "$2"; }
  node_put() { "$runtime" cp "$2" "$1:$3"; }
  # The lab's node_log: dra-voip-node's log on node $1, with kubectl logs
  # arguments.
  node_log() {
    kc logs -n dra-voip-system "$(kc get pod -n dra-voip-system -l app.kubernetes.io/name=dra-voip-node \
      --field-selector "spec.nodeName=$1" -o name)" "${@:2}"
  }
  # capture NAME IFACE FILTER... runs tcpdump in node $worker's network
  # namespace, writing OUT_DIR/NAME, and waits until it listens. With -A in
  # FILTER it writes the packets as text, a line each. tcpdump runs below
  # podman unshare's own process, which the exit's stop does not reach, so
  # the exit stops it by its PID file. -B is in KiB: tcpdump's default of
  # 2 MiB has room for only eight packets on any.
  capture() {
    # shellcheck disable=SC2016 # expanded by sh
    bg podman unshare sh -c 'echo $$ >"$1"; p=$2 i=$3; shift 3; exec nsenter -t "$p" -n tcpdump -i "$i" -l -U --immediate-mode -B 16384 -s 0 "$@"' _ \
      "$out/$1.pid" "$("$runtime" inspect --format '{{.State.Pid}}' "$worker")" "$2" "${@:3}" >"$out/$1" 2>"$out/$1.stderr"
    capture_started "$1"
  }

  # capture_signal NAME SIGNAL signals capture NAME's tcpdump.
  capture_signal() { kill "-$2" "$(<"$out/$1.pid")"; }

  # capture_kill NAME sends capture NAME's tcpdump SIGINT, which it answers
  # with its counts, and forgets its PID; podman unshare's own kill would be
  # refused.
  capture_kill() {
    [[ -s $out/$1.pid ]] || return 0
    kill -INT "$(<"$out/$1.pid")" 2>/dev/null || true
    rm "$out/$1.pid"
  }
  # The chart gets the driver's drv_chart values too.
  # drv_uas UAs go on Kamailio's address list, 2 unless set.
  drv_up() {
    g2_up "${drv_uas:-2}" "${drv_chart[@]}"
    # demo.sh's finish ends the run on kind and reads the status from $?,
    # which drv_exit returns; the if keeps set -e from stopping the trap.
    trap 'if drv_exit; then finish; else finish; fi' EXIT
  }
fi

drv_pid=$BASHPID drv_pids=() drv_exits=() drv_chart=() drv_labcap=()
declare -A drv_watches=()

# at_exit CMD runs the command line CMD when the driver exits, the last
# one given first.
at_exit() { drv_exits=("$1" "${drv_exits[@]}"); }

# bg COMMAND... runs COMMAND in the background and keeps its PID, which
# the exit stops. COMMAND must not hold the lab lock, the runner's fd 3,
# after a driver that was killed.
bg() {
  "$@" 3<&- &
  drv_pids+=("$!")
}

# stop PID... stops each PID and the processes it started: a shell
# function in the background runs in a subshell, which waits on its
# command instead of becoming it.
stop() {
  local p
  for p in "$@"; do
    pkill -P "$p" 2>/dev/null || true
    kill "$p" 2>/dev/null || true
  done
}

# drv_exit runs the exit commands, stops the background PIDs and, on the
# lab, keeps the logs; it returns the status it was called with. A
# TERM does not cut it short on the lab, where a subshell that still has the
# driver's traps, forked as a TERM arrived, runs nothing.
drv_exit() {
  local rc=$? c
  if [[ -n ${STAGE:-} ]]; then
    [[ $BASHPID == "$drv_pid" ]] || return "$rc"
    trap '' TERM
  fi
  for c in "${drv_exits[@]}"; do eval "$c" || true; done
  stop "${drv_pids[@]}"
  [[ -z ${STAGE:-} ]] || lab_logs || true
  return "$rc"
}

# capture_started NAME has the exit stop capture NAME, waits until its
# tcpdump listens, and has it print its counts: the packets that it
# received before its filter was set.
capture_started() {
  at_exit "capture_kill $1"
  await 10 "capture $1" grep -q "listening on" "$out/$1.stderr"
  capture_signal "$1" USR1
  await 10 "the first counts of capture $1" grep -q "^tcpdump: .* captured, " "$out/$1.stderr"
}

# capture_stop NAME stops capture NAME and waits for its counts.
capture_stop() {
  capture_kill "$1"
  await 10 "the end of capture $1" grep -Eq "^[0-9]+ packets? captured" "$out/$1.stderr"
}

# watch_to FILE ARG... keeps in FILE the watch events of kubectl get ARGs.
watch_to() {
  bg kc_watch get "${@:2}" --watch --output-watch-events -o json >"$out/$1"
  drv_watches[$1]=$!
}

# end_watches stops the watches, and for each still running writes
# FILE.whole beside its FILE.json: it saw everything until now.
end_watches() {
  local f
  for f in "${!drv_watches[@]}"; do
    if kill -0 "${drv_watches[$f]}" 2>/dev/null; then : >"$out/${f%.json}.whole"; fi
    stop "${drv_watches[$f]}"
  done
  drv_watches=()
}

# node_mark NODE FILE keeps the last event of dra-voip-node on NODE.
node_mark() {
  node_log "$1" | sed -n 's/^dravoip-event //p' | tail -n 1 >"$out/$2"
}

# The node's shell function procs SANDBOX prints, for the running relay
# container of pod sandbox SANDBOX, every process in its PID namespace,
# also one that an exec started beside its first process, a line each:
# PID, start time in clock ticks after boot, and comm. It leaves out an
# rtpengine --version, which voip-relay runs before it binds gateIngress.
# An rtpengine without an argv, such as one that ended and is not reaped,
# may be that or a relay's: its comm is "rtpengine?" and its state, or
# "gone". A failing crictl is its status.
# shellcheck disable=SC2016 # the node's shell expands it
procs='procs() {
  local c p q st f comm args
  c=$(crictl ps --pod "$1" --name relay --state running -q | head -n 1) || return
  [[ -n $c ]] || return 0
  p=$(crictl inspect -o go-template --template "{{.info.pid}}" "$c") || return
  [[ -e /proc/$p/ns/pid ]] || return 0
  # Builtins only: the loop runs over every process of the node.
  for q in /proc/[0-9]*; do
    [[ $q/ns/pid -ef /proc/$p/ns/pid ]] || continue
    { read -r st <"$q/stat" && read -r comm <"$q/comm"; } 2>/dev/null || continue
    read -ra f <<<"${st##*) }"
    if [[ $comm == rtpengine ]]; then
      args=()
      { mapfile -d "" -t args <"$q/cmdline"; } 2>/dev/null || true
      [[ " ${args[*]} " != *" --version "* ]] || continue
      if ((${#args[@]} == 0)); then
        { read -r st <"$q/stat"; } 2>/dev/null || st=") gone"
        st=${st##*) }
        comm="rtpengine?${st%% *}"
      fi
    fi
    echo "${q#/proc/} ${f[19]} $comm"
  done
}'

# samples NODE SANDBOX SECONDS FILE samples the processes of the relay
# container of SANDBOX on NODE every 0.2 s for at most SECONDS, each line
# of FILE the time in ns and what procs prints, and after each pass the
# line "# at TIME rc STATUS", the status of procs and sed under pipefail:
# a pass with no running container lists nothing and has status 0. The
# first line has the node's PID and start ticks of the loop, which the
# exit stops: stopping ssh or the runtime's exec here does not stop it
# there. A closed output ends the loop early.
# shellcheck disable=SC2016 # the node's shell expands it
samples() {
  bg node_sh "$1" "$procs"'
    set -o pipefail
    read -r st <"/proc/$$/stat"
    read -ra f <<<"${st##*) }"
    echo "# pid $$ ${f[19]}"
    end=$((SECONDS + '"$3"'))
    while ((SECONDS < end)); do
      now=$(date +%s%N)
      procs '"$2"' | sed "s/^/$now /"
      rc=$?
      if ((rc == 141)) || ! echo "# at $now rc $rc"; then exit 0; fi
      sleep 0.2
    done' >"$out/$4"
  at_exit "samples_stop $1 $4"
}

# The script load COMM [PID] prints, about once a second, the cpu line of
# /proc/stat, the pressure, and the state, schedstat and name of each
# thread of the processes named COMM, each line after the time. They tell
# a machine that stood still from a process that did. It ends when process
# PID is gone.
# shellcheck disable=SC2016 # its own shell expands it
load='read -r st <"/proc/$$/stat"
read -ra f <<<"${st##*) }"
echo "# pid $$ ${f[19]}"
while [[ -z ${2:-} || -e /proc/$2 ]] && now=$EPOCHREALTIME && read -r l </proc/stat; do
  echo "$now $l" || exit 0
  for p in cpu io memory; do
    while read -r l; do echo "$now $p $l"; done <"/proc/pressure/$p"
  done
  for t in $(pgrep -x "$1" | sed "s|.*|/proc/&/task/*|"); do
    { read -r st <"$t/stat" && read -r l <"$t/schedstat"; } 2>/dev/null || continue
    p=${st#*(} st=${st##*) }
    echo "$now ${t#/proc/} ${st%% *} $l ${p%)*}"
  done
  sleep 1
done'

# guest_load NODE COMM keeps in OUT_DIR/guest-NODE.txt what load COMM
# prints on NODE, until the exit.
guest_load() {
  bg node_sh "$1" "set -- '$2'
$load" >"$out/guest-$1.txt"
  at_exit "samples_stop $1 guest-$1.txt"
}

# keep_log FILE COMMAND... keeps in FILE of OUT_DIR what COMMAND prints. If
# it fails or prints nothing, missing-logs.txt gets FILE, the exit status
# and the errors: journalctl can exit 0 when the user may not read the
# journal.
keep_log() {
  local err rc=0 none=
  err=$("${@:2}" 2>&1 >"$out/$1") || rc=$?
  grep -qvx -e "-- No entries --" "$out/$1" || none=", no content"
  [[ $rc$none == 0 ]] || echo "$1: exit $rc$none: ${err//$'\n'/ }" >>"$out/missing-logs.txt"
}

# lab_logs keeps the kernel messages of the lab host, of each worker and
# of each UA's VM, and the kubelet and containerd journal of each worker,
# all since drv_up. It also keeps the list of the qemu processes of the
# host and, of each worker, the logs of the relay containers that are
# still there, in which rtpengine writes too. The journal has the wall
# clock when it got each message; dmesg computes it from the time since
# boot, which can be far off.
lab_logs() {
  local n since="--since @$drv_start --no-pager -o short-iso-precise"
  # shellcheck disable=SC2086 # options
  keep_log kernel-host.txt timeout -k 5 20 journalctl -k $since
  keep_log qemu.txt ps -ww -o pid,lstart,args -C qemu-system-x86
  for n in worker-a worker-b ua-1 ua-2; do
    keep_log "kernel-$n.txt" node_sh "$n" "timeout 20 journalctl -k $since"
    [[ $n == worker-* ]] || continue
    keep_log "units-$n.txt" node_sh "$n" "timeout 20 journalctl -u kubelet -u containerd $since"
    keep_log "relay-logs-$n.txt" node_sh "$n" 'timeout 20 tail -v -n +1 /var/log/pods/*/relay/*.log'
  done
}

# kill_listed NODE FILE COMM JSON kills with SIGKILL the first process
# named COMM to start of those in FILE, a listing of procs in OUT_DIR,
# only while its PID still has the start ticks listed, and keeps in JSON
# the kill, the node's time of it and its clock ticks after boot, read
# just before it. A voip-relay that started later may be a readiness probe.
kill_listed() {
  local pid ticks alive at now
  read -r pid ticks <<<"$(awk -v c="$3" '$3 == c && (!pid || $2 < ticks) {pid = $1; ticks = $2} END {print pid, ticks}' "$out/$2")"
  read -r alive at now <<<"$(node_sh "$1" "read -r up _ </proc/uptime
read -r st </proc/$pid/stat && f=(\${st##*) }) && [[ \${f[19]} == $ticks ]] && kill -9 $pid && a=true || a=false
echo \$a \$(date +%s%N) \$((10#\${up/./} * \$(getconf CLK_TCK) / 100))")"
  jq -n --argjson pid "$pid" --argjson ticks "$ticks" --arg comm "$3" --argjson alive "$alive" --argjson at "$at" --argjson now "$now" \
    '{pid: $pid, startTicks: $ticks, comm: $comm, alive: $alive, at: $at, atTicks: $now}' >"$out/$4"
}

# The perl script hold runs: a TCP socket on 127.0.0.1, port $ARGV[1],
# bound with SO_REUSEADDR and listening unless $ARGV[0] is bound, which
# sends back what it reads if $ARGV[0] is echo.
# shellcheck disable=SC2016 # perl's own
holder='($m, $p) = @ARGV;
socket(S, PF_INET, SOCK_STREAM, 0) or die "socket: $!";
setsockopt(S, SOL_SOCKET, SO_REUSEADDR, 1) or die "setsockopt: $!";
bind(S, pack_sockaddr_in($p, inet_aton("127.0.0.1"))) or die "bind: $!";
if ($m eq "connected") {
  socket(L, PF_INET, SOCK_STREAM, 0) or die "socket: $!";
  bind(L, pack_sockaddr_in(0, inet_aton("127.0.0.1"))) or die "bind: $!";
  listen(L, 1) or die "listen: $!";
  connect(S, getsockname(L)) or die "connect: $!";
  accept(C, L) or die "accept: $!";
}
$m =~ /^(bound|connected)$/ or listen(S, 16) or die "listen: $!";
$| = 1;
$SIG{TERM} = sub { exit 0 };
print "$m $$\n";
if ($m eq "bound" || $m eq "connected") { sleep while 1 }
while (my $a = accept(C, S)) {
  my ($pp, $pa) = unpack_sockaddr_in($a);
  my ($n, $r, $b) = (0, "", "");
  vec($r, fileno(C), 1) = 1;
  while (select(my $w = $r, undef, undef, 1) > 0) {
    my $k = sysread(C, $b, 65536);
    last unless $k;
    $n += $k;
    syswrite(C, $b) if $m eq "echo";
  }
  printf "accept %d %s:%d %d\n", time, inet_ntoa($pa), $pp, $n;
  close C;
}'

# hold NODE MODE PORT FILE [USER] holds 127.0.0.1:PORT on NODE as USER
# or root, with a socket that listens if MODE is listen or echo, is only
# bound if it is bound, and is connected to a listener of its own on
# another port if it is connected, until the exit stops it. FILE gets the line "# pid PID TICKS" of the
# holder, then "MODE PID" once the socket is ready, and for each
# connection accepted "accept TIME PEER BYTES": the node's time in
# seconds and the bytes read from it within a second of quiet.
# shellcheck disable=SC2016 # the node's shell expands it
hold() {
  bg node_sh "$1" 'read -r st <"/proc/$$/stat"
read -ra f <<<"${st##*) }"
echo "# pid $$ ${f[19]}"
exec '"${5:+setpriv --reuid $5 --regid $5 --clear-groups }"'perl -MSocket -e '"'$holder'"' '"$2 $3" >"$out/$4"
  at_exit "samples_stop $1 $4"
}

# samples_stop NODE FILE stops the loop that samples or hold writes to
# FILE, only while its PID still has the start ticks it wrote.
samples_stop() {
  local pid ticks
  read -r pid ticks < <(sed -n '1s/^# pid //p' "$out/$2")
  [[ -n $pid && -n $ticks ]] || return 0
  node_sh "$1" "read -r st </proc/$pid/stat && f=(\${st##*) }) && [[ \${f[19]} == $ticks ]] && kill $pid" || true
}

# dialogs [SECONDS] samples Kamailio's dialogs into dialogs.log each second
# for SECONDS, 900 unless given: "at" with the time, dlg.list, and "end"
# once kamcmd exited 0 within 15 s: Kamailio answers none while it pings a
# relay, 5 s for one that does not reply, and two pings can come in a row.
# It runs on Kamailio's node, as the image's date has no nanoseconds. A
# TERM ends it after the sample in progress.
# shellcheck disable=SC2016,SC2120 # the node's shell expands it; SECONDS may be left out
dialogs() {
  knode=$(kc get pods -n kamailio -l app.kubernetes.io/name=kamailio -o jsonpath='{.items[0].spec.nodeName}')
  bg node_sh "$knode" 'end=$((SECONDS + '"${1:-900}"')); trap "end=0" TERM
read -r st <"/proc/$$/stat"
read -ra f <<<"${st##*) }"
echo "# pid $$ ${f[19]}" >&2
c=$(crictl ps --name "^kamailio$" --state running -q | head -n 1)
while ((SECONDS < end)); do
  echo "at $(date +%s%N)" || exit
  timeout 15 crictl exec "$c" kamcmd dlg.list </dev/null && echo end
  sleep 1
done' >"$out/dialogs.log" 2>"$out/dialogs.stderr"
  dialogs_pid=$!
  at_exit "samples_stop $knode dialogs.stderr"
  await 10 "a sample of Kamailio's dialogs" grep -qx end "$out/dialogs.log"
}

# dialogs_stop ends the samples and waits for the last one.
dialogs_stop() {
  samples_stop "$knode" dialogs.stderr
  wait "$dialogs_pid" || true
}

probe_pids=()
# probes_start [VM...] probes the clocks of the UAs' VMs, and of VMs, into
# OUT_DIR/clock until probes_stop or the exit. The judges allow for these
# clocks as far as the probes find them apart.
probes_start() {
  local vm
  mkdir -p "$out/clock"
  at_exit probes_stop
  for vm in "$@" ua-1 ua-2; do
    # They must not hold the lab lock, the runner's fd 3, after a killed driver.
    "$STAGE/bin/probe" "$(node_ip "$vm")" 9500 2000 "$out/clock/probe-$vm.txt" 2>"$out/clock/probe-$vm.stderr" 3<&- &
    probe_pids+=("$!")
  done
}

# probes_stop ends them and waits until their records are whole.
probes_stop() {
  local p
  ((${#probe_pids[@]})) || return 0
  kill "${probe_pids[@]}" || true
  for p in "${probe_pids[@]}"; do wait "$p" || step "a clock probe failed"; done
  probe_pids=()
}

# The node's shell function connect PORT [USER] connects as USER, or as
# root, to 127.0.0.1:PORT, sends an NG ping and prints how it ended:
# "connected" and the reply, if one came within 2 s; "refused";
# "timeout" when the connection took over 3 s; or "error RC".
# shellcheck disable=SC2016,SC2034 # the node's shell expands it; m18.sh uses it
connect='connect() {
  local as=() err got rc=0
  [[ -z ${2:-} ]] || as=(setpriv --reuid "$2" --regid "$2" --clear-groups)
  err=$(mktemp)
  got=$("${as[@]}" timeout 3 bash -c "exec 3<>/dev/tcp/127.0.0.1/$1 || exit 7; echo connected; echo c1 d7:command4:pinge >&3; read -r -t 2 l <&3; [[ -z \$l ]] || echo \$l" 2>"$err") || rc=$?
  if [[ $got == connected* ]]; then
    paste -sd " " <<<"$got"
  elif grep -q "Connection refused" "$err"; then
    echo refused
  elif ((rc == 124)); then
    echo timeout
  else
    echo "error $rc"
  fi
  rm -f "$err"
}'

# ng_ping NODE SRC IP PORT FILE sends from NODE, with a UDP socket bound
# to SRC, one NG ping to IP:PORT and keeps in FILE the reply, or
# "timeout" when none came within 3 s.
# shellcheck disable=SC2016 # perl's own
ng_ping() {
  node_sh "$1" "perl -MSocket -e '"'
socket(S, PF_INET, SOCK_DGRAM, 0) or die "socket: $!";
bind(S, pack_sockaddr_in(0, inet_aton($ARGV[0]))) or die "bind: $!";
send(S, "c$$ d7:command4:pinge", 0, pack_sockaddr_in($ARGV[2], inet_aton($ARGV[1]))) or die "send: $!";
my $r = "";
vec($r, fileno(S), 1) = 1;
if (select(my $w = $r, undef, undef, 3) > 0) { recv(S, my $b, 65536, 0); print "$b\n" } else { print "timeout\n" }'"' $2 $3 $4" >"$out/$5"
}

# send FILE [CALL-ID [NAME]] sends the NG requests of FILE in OUT_DIR to
# the gate $gate:$gport with ngsend from Kamailio's node $knode, for claim
# $uid at $epoch, CALL-ID known to ngsend's guard, into NAME.jsonl, or
# ngsend.jsonl; unsent says why it did not send them all.
# shellcheck disable=SC2034,SC2154 # the driver sets knode, gate, gport, uid and epoch, and reads unsent
send() {
  local sender=$out/ngsend name=${3:-ngsend}
  unsent=
  rm -f "$out/$name.jsonl" # of an earlier run
  if [[ -n ${STAGE:-} ]]; then
    sender=$STAGE/bin/ngsend
  else
    (cd "$here/../../.." && CGO_ENABLED=0 go build -o "$sender" ./test/media/cmd/ngsend)
  fi
  if [[ ! -x $sender ]]; then
    unsent="no ngsend in the stage"
    return
  fi
  node_put "$knode" "$sender" /tmp/ngsend
  node_put "$knode" "$out/$1" "/tmp/$1"
  node_sh "$knode" "/tmp/ngsend -ng $gate:$gport -requests /tmp/$1 -claim $uid -epoch $epoch${2:+ -known $2}" \
    >"$out/$name.jsonl" 2>"$out/$name.err" || unsent="ngsend exited $?: $(tail -n 1 "$out/$name.err")"
}

# reply NAME COMMAND... runs COMMAND and keeps in replies/NAME.txt what
# it printed: the object admitted, or the error.
reply() {
  mkdir -p "$out/replies"
  if ! "${@:2}" >"$out/replies/$1.txt" 2>"$out/replies/$1.err"; then
    mv "$out/replies/$1.err" "$out/replies/$1.txt"
  fi
}

# copy POD NAME EDIT [JQ_ARG...] prints the Pod in OUT_DIR/POD.json as a
# client sends it, named NAME and changed by the jq filter EDIT.
copy() {
  jq "${@:4}" --arg name "$2" '{apiVersion, kind, metadata: {name: $name, namespace: .metadata.namespace},
    spec: (.spec | del(.nodeName, .priority, .preemptionPolicy))} | '"$3" "$out/$1.json"
}

# dry NAME AS sends the object on stdin as a server dry run of a create,
# as user AS unless it is empty, and keeps it in requests/NAME.json.
dry() {
  local as=()
  [[ -z $2 ]] || as=(--as "$2")
  mkdir -p "$out/requests"
  cat >"$out/requests/$1.json"
  reply "$1" kc create --dry-run=server -o json -f "$out/requests/$1.json" "${as[@]}"
}

# dry_patch NAME AS NS POD PATCH sends the JSON patch PATCH of Pod POD in
# NS as a server dry run, as dry does.
dry_patch() {
  local as=()
  [[ -z $2 ]] || as=(--as "$2")
  mkdir -p "$out/requests"
  echo "$5" >"$out/requests/$1.json"
  reply "$1" kc patch --dry-run=server -o json -n "$3" pod "$4" --type=json -p "$5" "${as[@]}"
}
