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

# Usage: hack/lab/clockprobe/resp_test.sh
#
# Builds resp, runs it on a UDP port of this host and checks that it drops a
# datagram one byte short or long, answers a probe and a final message with
# its own PID and the host's boot ID and t2 no later than t3, and reports the
# drops on SIGTERM; that it reads its timer when a clock set wakes it and
# counts the set in its next answer; that probe counts a set in its next line
# and in its final one, drops a late answer and skips the ticks a stall made
# it miss; and that resp and probe refuse bad arguments. A real clock set
# needs CAP_SYS_TIME and moves the clock of the whole host, so builds linked
# with fake.c act as after a set, a build with -DRESP_UNIT calls count_cancel
# directly, and the programs must arm the timer in one place, timerfd.h. A
# run that load leaves without a result is repeated, up to 3 times; a wrong
# count or order fails, and so do 3 runs without a result.

set -o errexit -o nounset -o pipefail

dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
pid=
probe=
# A resp or probe that ignores SIGTERM must not outlive the test.
cleanup() {
  local p
  for p in $pid $probe; do
    kill -KILL "$p" 2>/dev/null || true
    wait "$p" 2>/dev/null || true
  done
  rm -rf "$tmp"
}
trap cleanup EXIT

# shellcheck source=hack/lib/selftest.sh
source "$dir/../../lib/selftest.sh"

cc -O2 -static -Wall -Wextra -Werror -o "$tmp/resp" "$dir/resp.c"

# le N V prints V as N little-endian bytes in printf escapes.
le() {
  local i s=
  for ((i = 0; i < $1; i++)); do s+=$(printf '\\x%02x' $((($2 >> (8 * i)) & 255))); done
  printf '%s' "$s"
}

# msg FILE TYPE SEQ T1 LEN writes to FILE the first LEN bytes, up to 97, of a
# message and one more zero byte, so that one write sends it as one datagram.
msg() {
  {
    # shellcheck disable=SC2059 # the format is built from escapes
    printf "$(le 4 0x44524150)$(le 4 1)$(le 4 "$2")$(le 4 0)$(le 8 "$3")$(le 8 "$4")"
    head -c 65 /dev/zero
  } | head -c "$5" >"$1"
}

# ask FILE: sends FILE and waits up to 1 s for an answer in $tmp/answer.
ask() {
  cat "$1" >&4
  timeout -k 5 1 head -c 96 <&4 >"$tmp/answer" 2>/dev/null || true
}

# field TYPE SKIP: the integer at byte SKIP of the answer, as od -t TYPE reads
# it, or nothing if the answer is shorter; TYPE is u4 or d8.
field() {
  od -An -v --endian=little -t "$1" -j "$2" -N "${1:1}" "$tmp/answer" 2>/dev/null | tr -d ' ' || true
}

# start_resp BIN starts BIN on a random port, on another one while it exits
# at once, as on a port in use, and waits until it answers a final message.
# The port is above the host's range for outgoing connections, or below it
# when the range ends at 65535, so that no connection gets it.
msg "$tmp/ready" 2 0 0 96
read -r lo hi </proc/sys/net/ipv4/ip_local_port_range
if ((hi < 65535)); then first=$((hi + 1)) span=$((65535 - hi)); else first=1024 span=$((lo - 1024)); fi
((span > 0)) || { echo "FAIL: no port outside the range $lo to $hi" >&2; exit 1; }
start_resp() {
  local try i ready=
  for ((try = 0; try < 5 && !ready; try++)); do
    port=$((first + RANDOM % span))
    "$1" "$port" 2>"$tmp/stderr" &
    pid=$!
    exec 4<>"/dev/udp/127.0.0.1/$port"
    for ((i = 0; i < 20; i++)); do
      ask "$tmp/ready"
      # Not an echo: the kernel can bind fd 4 to the port itself.
      if [[ $(field d8 56) == "$pid" ]]; then
        ready=1
        break
      fi
      kill -0 "$pid" 2>/dev/null || break
      sleep 0.1
    done
    if [[ -z $ready ]]; then
      kill -KILL "$pid" 2>/dev/null || true
      wait "$pid" || true
      pid=
    fi
  done
  if [[ -z $ready ]]; then
    cat "$tmp/stderr" >&2
    echo "FAIL: resp did not answer" >&2
    exit 1
  fi
}

# stop NAME PID sends PID SIGTERM and gives it 5 s to exit 0, then SIGKILL.
stop() {
  local i rc=0
  kill -TERM "$2"
  for ((i = 0; i < 50; i++)); do
    kill -0 "$2" 2>/dev/null || break
    sleep 0.1
  done
  if kill -0 "$2" 2>/dev/null; then
    kill -KILL "$2"
    fail "$1 did not exit within 5 s of SIGTERM"
  fi
  wait "$2" || rc=$?
  [[ $rc == 0 ]] || fail "$1 exited $rc after SIGTERM"
}

stop_resp() {
  stop resp "$pid"
  pid=
}

# grows FILE N WHAT waits up to 30 s for FILE to hold N bytes, one per WHAT.
grows() {
  local i
  for ((i = 0; i < 300; i++)); do
    if (($(stat -c %s "$1") >= $2)); then return; fi
    sleep 0.1
  done
  fail "no $3 $2 within 30 s"
}

start_resp "$tmp/resp"

for len in 95 97; do
  msg "$tmp/bad" 1 1 100 "$len"
  ask "$tmp/bad"
  [[ ! -s $tmp/answer ]] || fail "answered a datagram of $len bytes"
done

boot=$(tr -d -- '-\n' </proc/sys/kernel/random/boot_id)
for type in 1 2; do
  msg "$tmp/msg" "$type" 7 123456789 96
  ask "$tmp/msg"
  if [[ $(stat -c %s "$tmp/answer") != 96 ]]; then
    fail "type $type: no 96-byte answer"
    continue
  fi
  [[ $(field u4 0) == 1146241360 && $(field u4 4) == 1 && $(field u4 8) == "$type" ]] ||
    fail "type $type: header $(od -An -tx1 -N 16 "$tmp/answer")"
  [[ $(field d8 16) == 7 && $(field d8 24) == 123456789 ]] || fail "type $type: seq or t1 not echoed"
  [[ $(field d8 56) == "$pid" ]] || fail "type $type: pid $(field d8 56), want $pid"
  # Field 22 of /proc/PID/stat is the 20th after the command name's ')'.
  start=$(awk '{sub(/.*\) /, ""); print $20}' "/proc/$pid/stat")
  [[ $(field d8 64) == "$start" ]] || fail "type $type: start $(field d8 64), want $start"
  [[ $(od -An -v -t x1 -j 72 -N 16 "$tmp/answer" | tr -d ' \n') == "$boot" ]] ||
    fail "type $type: boot ID is not the host's"
  if ((type == 1)); then
    t2=$(field d8 32) t3=$(field d8 40)
    ((t2 > 0 && t2 <= t3)) || fail "t2 $t2, t3 $t3"
  fi
done

# A running probe's record ends in a whole line, and its last probe is
# recent: the pre-run check reads the record while probe runs. It is read
# with probe stopped, since a line that crosses a page shows in part while
# it is written.
cc -O2 -static -Wall -Wextra -Werror -o "$tmp/probe" "$dir/probe.c"
"$tmp/probe" 127.0.0.1 "$port" 2000 "$tmp/live" 2>/dev/null &
probe=$!
sleep 1
for i in 1 2 3; do
  sleep 0.2
  if ! kill -STOP "$probe" 2>/dev/null; then
    fail "check $i: probe is gone"
    break
  fi
  for ((j = 0; j < 100; j++)); do
    [[ $(awk '{sub(/.*\) /, ""); print $1}' "/proc/$probe/stat") == T ]] && break
    sleep 0.01
  done
  ((j < 100)) || fail "check $i: probe did not stop within 1 s"
  now=$(date +%s%N)
  last=$(tail -c 1 "$tmp/live" | od -An -tx1 | tr -d ' ')
  read -r -a f < <(tail -n 1 "$tmp/live") || true # no newline at the end: fails below
  kill -CONT "$probe"
  t1=${f[1]:-0}
  [[ ${f[0]:-} == lost ]] && t1=${f[2]:-0}
  [[ $last == 0a ]] || fail "check $i: the running record ends in a part line"
  if [[ ! $t1 =~ ^[0-9]+$ ]] || ((now - t1 >= 1000000000)); then
    fail "check $i: last t1 $t1 is not within 1 s of $now"
  fi
done
kill -INT "$probe" 2>/dev/null || true
wait "$probe" || fail "probe exited $? after SIGINT"
probe=

stop_resp
grep -qxF 'resp: dropped 2 bad datagrams' "$tmp/stderr" || fail "stderr: $(<"$tmp/stderr")"

# A clock set, through a seam: fake.c wraps the timerfd calls. The first read
# of the timer after the file $FAKE_CLOCK_SET or $FAKE_CLOCK_WAKE appears
# fails with ECANCELED, as the kernel's would, if the timer was armed to
# cancel on a set. $FAKE_CLOCK_WAKE also makes the timer readable in ppoll,
# as a set does; $FAKE_CLOCK_SET stands for a set after the last ppoll. Each
# read of the timer adds a byte to $FAKE_READS after it, and the reads
# $FAKE_SET_READS numbers, from 1, fail as after a set too. resp's first
# sendto after $FAKE_SLOW_ANSWER appears waits 0.3 s.
cat >"$tmp/fake.c" <<'FAKE'
#define _GNU_SOURCE
#include <errno.h>
#include <fcntl.h>
#include <poll.h>
#include <signal.h>
#include <stdlib.h>
#include <sys/socket.h>
#include <sys/timerfd.h>
#include <time.h>
#include <unistd.h>

int __real_timerfd_create(int clockid, int flags);
int __real_timerfd_settime(int fd, int flags, const struct itimerspec *v, struct itimerspec *old);
ssize_t __real_read(int fd, void *buf, size_t n);
int __real_ppoll(struct pollfd *fds, nfds_t n, const struct timespec *t, const sigset_t *mask);
int __wrap_timerfd_create(int clockid, int flags);
int __wrap_timerfd_settime(int fd, int flags, const struct itimerspec *v, struct itimerspec *old);
ssize_t __wrap_read(int fd, void *buf, size_t n);
int __wrap_ppoll(struct pollfd *fds, nfds_t n, const struct timespec *t, const sigset_t *mask);
ssize_t __real_sendto(int fd, const void *buf, size_t n, int flags, const struct sockaddr *to, socklen_t len);
ssize_t __wrap_sendto(int fd, const void *buf, size_t n, int flags, const struct sockaddr *to, socklen_t len);

static int tfd = -1, cancels;

static int exists(const char *env)
{
    const char *path = getenv(env);

    return cancels && path != NULL && access(path, F_OK) == 0;
}

int __wrap_timerfd_create(int clockid, int flags)
{
    int fd = __real_timerfd_create(clockid, flags);

    if (clockid == CLOCK_REALTIME)
        tfd = fd;
    return fd;
}

int __wrap_timerfd_settime(int fd, int flags, const struct itimerspec *v, struct itimerspec *old)
{
    int both = TFD_TIMER_ABSTIME | TFD_TIMER_CANCEL_ON_SET;

    if (fd == tfd)
        cancels = (flags & both) == both;
    return __real_timerfd_settime(fd, flags, v, old);
}

/* tally adds a byte to the file named by env, if any, and keeps errno. */
static void tally(const char *env)
{
    const char *path = getenv(env);
    int err = errno, f;

    if (path != NULL && *path != '\0' && (f = open(path, O_WRONLY | O_APPEND)) >= 0) {
        if (write(f, "a", 1) != 1)
            abort();
        close(f);
    }
    errno = err;
}

/* setread reports whether $FAKE_SET_READS lists the nth read of the timer. */
static int setread(long nth)
{
    const char *p = getenv("FAKE_SET_READS");
    char *end;

    for (; p != NULL && *p != '\0'; p = end) {
        long v = strtol(p, &end, 10);

        if (end == p)
            break;
        if (v == nth)
            return 1;
    }
    return 0;
}

ssize_t __wrap_read(int fd, void *buf, size_t n)
{
    static long reads;
    ssize_t r;

    if (fd != tfd)
        return __real_read(fd, buf, n);
    if (cancels && (setread(++reads) ||
                    (getenv("FAKE_CLOCK_SET") && unlink(getenv("FAKE_CLOCK_SET")) == 0) ||
                    (getenv("FAKE_CLOCK_WAKE") && unlink(getenv("FAKE_CLOCK_WAKE")) == 0))) {
        errno = ECANCELED;
        r = -1;
    } else {
        r = __real_read(fd, buf, n);
    }
    tally("FAKE_READS");
    return r;
}

/* Without a time limit, waits in 10 ms steps so that a set can end it. */
int __wrap_ppoll(struct pollfd *fds, nfds_t n, const struct timespec *t, const sigset_t *mask)
{
    struct timespec step = {.tv_nsec = 10000000};
    nfds_t i;
    int r;

    for (;;) {
        for (i = 0; i < n && exists("FAKE_CLOCK_WAKE"); i++)
            if (fds[i].fd == tfd && (fds[i].events & POLLIN)) {
                for (nfds_t j = 0; j < n; j++)
                    fds[j].revents = j == i ? POLLIN : 0;
                return 1;
            }
        if (t != NULL || (r = __real_ppoll(fds, n, &step, mask)) != 0)
            return t != NULL ? __real_ppoll(fds, n, t, mask) : r;
    }
}

ssize_t __wrap_sendto(int fd, const void *buf, size_t n, int flags, const struct sockaddr *to, socklen_t len)
{
    const char *slow = getenv("FAKE_SLOW_ANSWER");
    struct timespec wait = {.tv_nsec = 300000000};

    if (slow != NULL && unlink(slow) == 0)
        nanosleep(&wait, NULL);
    return __real_sendto(fd, buf, n, flags, to, len);
}
FAKE
wrap=-Wl,--wrap=timerfd_create,--wrap=timerfd_settime,--wrap=read,--wrap=ppoll,--wrap=sendto
cc -O2 -static -Wall -Wextra -Werror -o "$tmp/resp-fake" "$dir/resp.c" "$tmp/fake.c" "$wrap"
export FAKE_CLOCK_SET=$tmp/set FAKE_CLOCK_WAKE=$tmp/wake FAKE_SLOW_ANSWER=$tmp/slow
start_resp "$tmp/resp-fake"

# steps SEQ sends a probe with SEQ and prints the STEPS of resp's answer to
# it, or nothing. Answers to earlier probes are skipped; a probe without an
# answer within 1 s is sent again, for up to 10 s in all.
steps() {
  local i
  msg "$tmp/q" 1 "$1" 0 96
  cat "$tmp/q" >&4
  for ((i = 0; i < 10; i++)); do
    timeout -k 5 1 head -c 96 <&4 >"$tmp/answer" 2>/dev/null || true
    if [[ $(field d8 16) == "$1" ]]; then
      field d8 48
      return
    fi
    [[ -s $tmp/answer ]] || cat "$tmp/q" >&4
  done
}

# A set after resp's last ppoll counts in its next answer.
got=()
for set in 0 1 0; do
  if ((set)); then : >"$FAKE_CLOCK_SET"; fi
  got+=("$(steps $((10 + ${#got[@]})))")
done
[[ ${got[*]} == "0 1 1" ]] || fail "steps ${got[*]} around a clock set, want 0 1 1"
# A set while resp waits wakes it, and it reads the timer at once.
: >"$FAKE_CLOCK_WAKE"
for ((i = 0; i < 100; i++)); do
  [[ -e $FAKE_CLOCK_WAKE ]] || break
  sleep 0.1
done
[[ ! -e $FAKE_CLOCK_WAKE ]] || fail "resp did not read its timer within 10 s of a set"
second=$(steps 20)
[[ $second == 2 ]] || fail "steps $second after a second clock set, want 2"

# probe reads its timer after each probe and before its final line. With a
# probe every second, fake.c sets its host's clock at its second and third
# reads, and the test sets resp's after probe's second read and stops probe.
# A run in which resp does not answer the test, probe gets to a third probe
# first or gets no answer to its final message shows nothing and is
# repeated, up to 3 times; if none shows the counts, the test fails.
cc -O2 -static -Wall -Wextra -Werror -o "$tmp/probe-fake" "$dir/probe.c" "$tmp/fake.c" "$wrap"
shown=
for ((try = 0; try < 3; try++)); do
  vm=$(steps $((30 + try)))
  if [[ -z $vm ]]; then
    echo "resp_test: probe's clock set counts: run $((try + 1)) shows nothing" >&2
    continue
  fi
  vm=$((vm + 1))
  : >"$tmp/reads"
  FAKE_CLOCK_SET='' FAKE_CLOCK_WAKE='' FAKE_READS=$tmp/reads FAKE_SET_READS="2 3" \
    "$tmp/probe-fake" 127.0.0.1 "$port" 1000000 "$tmp/probes" 2>/dev/null &
  probe=$!
  grows "$tmp/reads" 2 "timer read by probe"
  : >"$FAKE_CLOCK_SET"
  stop probe "$probe"
  probe=
  # A lost probe has its host count in field 4.
  host=$(awk '$1 ~ /^[0-9]+$/ { printf "%s ", $6 } $1 == "lost" { printf "%s ", $4 }' "$tmp/probes")
  final=$(tail -n 1 "$tmp/probes" | cut -d ' ' -f 1-3)
  if [[ $host == "0 1 2 "* || $final == final-missing* ]]; then
    echo "resp_test: probe's clock set counts: run $((try + 1)) shows nothing" >&2
    continue
  fi
  shown=1
  [[ $host == "0 1 " ]] || fail "probe lines count host sets ${host}want 0 1"
  [[ $final == "final 2 $vm" ]] || fail "probe's last line starts \"$final\", want \"final 2 $vm\""
  break
done
[[ -n $shown ]] || fail "no run of 3 showed probe's clock set counts"

# An answer that comes after probe's 100 ms wait is dropped, not taken for a
# later probe's: then t1 to t4 of every answered probe are in order. resp
# holds an answer once probe has read its timer after probe 0. A run without
# a lost probe or a dropped answer shows nothing and is repeated, up to 3
# times; if none shows both, the test fails.
shown=
for ((try = 0; try < 3; try++)); do
  rm -f "$FAKE_SLOW_ANSWER"
  : >"$tmp/reads"
  FAKE_CLOCK_SET='' FAKE_CLOCK_WAKE='' FAKE_READS=$tmp/reads \
    "$tmp/probe-fake" 127.0.0.1 "$port" 20000 "$tmp/late" 2>"$tmp/late-stderr" &
  probe=$!
  grows "$tmp/reads" 1 "timer read by probe"
  : >"$FAKE_SLOW_ANSWER"
  sleep 0.6
  stop probe "$probe"
  probe=
  while read -r seq t1 t2 t3 t4 _; do
    if [[ $seq =~ ^[0-9]+$ ]] && ! ((t1 <= t2 && t2 <= t3 && t3 <= t4)); then
      fail "probe $seq: t1 $t1, t2 $t2, t3 $t3, t4 $t4 out of order"
    fi
  done <"$tmp/late"
  if grep -q '^lost ' "$tmp/late" && grep -q '^probe: dropped [1-9][0-9]* answers$' "$tmp/late-stderr"; then
    shown=1
    break
  fi
  echo "resp_test: late answers: run $((try + 1)) shows nothing" >&2
done
[[ -n $shown ]] || fail "no run of 3 had a lost probe and a dropped answer"

# After a stall, probe skips the ticks it missed instead of sending them
# back to back: stopped for 0.3 s with a probe every 20 ms, it would send
# about 15 at once. A run shows something only if probe sent at least 5
# probes after the stall; load can bunch a few, so a run with more than 5
# sent within half a period of the one before is repeated too. The test
# fails if no run of 3 shows 5 probes after the stall with at most 5 so
# close.
shown='' close=''
for ((try = 0; try < 3; try++)); do
  : >"$tmp/reads"
  FAKE_CLOCK_SET='' FAKE_CLOCK_WAKE='' FAKE_READS=$tmp/reads \
    "$tmp/probe-fake" 127.0.0.1 "$port" 20000 "$tmp/stall" 2>/dev/null &
  probe=$!
  grows "$tmp/reads" 1 "timer read by probe"
  kill -STOP "$probe"
  sleep 0.3
  cont=$(date +%s%N)
  kill -CONT "$probe"
  sleep 0.2
  stop probe "$probe"
  probe=
  after=0 near=0 prev=
  while read -r a b c _; do
    case $a in
      host | final | final-missing) continue ;;
      lost) t1=$c ;;
      *) t1=$b ;;
    esac
    if ((t1 >= cont)); then after=$((after + 1)); fi
    if [[ -n $prev ]] && ((t1 - prev < 10000000)); then near=$((near + 1)); fi
    prev=$t1
  done <"$tmp/stall"
  if ((after < 5)); then
    echo "resp_test: stall: run $((try + 1)) shows nothing" >&2
    continue
  fi
  close=$near
  if ((close <= 5)); then
    shown=1
    break
  fi
done
if [[ -z $close ]]; then
  fail "no run of 3 had 5 probes after a stall"
elif [[ -z $shown ]]; then
  fail "$close probes sent within 10 ms of the one before after a stall"
fi
stop_resp

# resp and probe take no argument with trailing characters or out of range.
for args in "" "9000 1" "9000x" "0" "65536"; do
  rc=0
  # shellcheck disable=SC2086 # one argument per word
  timeout -k 1 5 "$tmp/resp" $args 2>/dev/null || rc=$?
  [[ $rc == 2 ]] || fail "resp $args: exit $rc, want 2"
done
for args in "127.0.0.1 9 2x" "127.0.0.1 9x 2000" "127.0.0.1 0 2000" "127.0.0.1 9 0" \
  "127.0.0.1 9 1000001" "127.0.0.1 9 9223372036854775807" "127.0.0.1x 9 2000"; do
  rc=0
  # shellcheck disable=SC2086 # one argument per word
  timeout -k 1 5 "$tmp/probe" $args "$tmp/probes" 2>/dev/null || rc=$?
  [[ $rc == 2 ]] || fail "probe $args: exit $rc, want 2"
done

cat >"$tmp/unit.c" <<'UNIT'
#include "resp.c"

int main(void)
{
    int64_t steps = 3;

    if (count_cancel(-1, ECANCELED, &steps) != 0 || steps != 4)
        return 1;
    if (count_cancel(-1, EAGAIN, &steps) != 0 || steps != 4)
        return 2;
    if (count_cancel(-1, EBADF, &steps) != -1 || steps != 4)
        return 3;
    return 0;
}
UNIT
cc -DRESP_UNIT -Wall -Wextra -Werror -I"$dir" -o "$tmp/unit" "$tmp/unit.c"
"$tmp/unit" || fail "count_cancel: unit check $? failed"

n=$(cat "$dir/resp.c" "$dir/probe.c" "$dir/timerfd.h" | grep -c 'timerfd_settime(') || true
[[ $n == 1 ]] || fail "timerfd_settime is called $n times, want 1"

if ((fails)); then
  echo "resp_test: $fails checks failed" >&2
  exit 1
fi
echo "resp_test: passed"
