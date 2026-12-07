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
# datagram one byte short, answers a probe and a final message with its own
# PID and the host's boot ID and t2 no later than t3, and reports the drop on
# SIGTERM; that it reads its timer when a clock set wakes it and counts the
# set in its next answer; and that probe refuses bad arguments. A real clock
# set needs CAP_SYS_TIME and moves the clock of the whole host, so a build
# linked with fake.c acts as after a set, a build with -DRESP_UNIT calls
# count_cancel directly, and the programs must arm the timer in one place,
# timerfd.h.

set -o errexit -o nounset -o pipefail

dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
pid=
# A resp that ignores SIGTERM must not outlive the test.
cleanup() {
  if [[ -n $pid ]]; then
    kill -KILL "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  rm -rf "$tmp"
}
trap cleanup EXIT
fails=0

fail() {
  echo "FAIL: $*" >&2
  fails=$((fails + 1))
}

cc -O2 -static -Wall -Wextra -Werror -o "$tmp/resp" "$dir/resp.c"

# le N V prints V as N little-endian bytes in printf escapes.
le() {
  local i s=
  for ((i = 0; i < $1; i++)); do s+=$(printf '\\x%02x' $((($2 >> (8 * i)) & 255))); done
  printf '%s' "$s"
}

# msg FILE TYPE SEQ T1 LEN writes the first LEN bytes of a message to FILE,
# so that one write sends it as one datagram.
msg() {
  {
    # shellcheck disable=SC2059 # the format is built from escapes
    printf "$(le 4 0x44524150)$(le 4 1)$(le 4 "$2")$(le 4 0)$(le 8 "$3")$(le 8 "$4")"
    head -c 64 /dev/zero
  } | head -c "$5" >"$1"
}

# ask FILE: sends FILE and waits up to 1 s for an answer in $tmp/answer.
ask() {
  cat "$1" >&4
  timeout 1 head -c 96 <&4 >"$tmp/answer" 2>/dev/null || true
}

# field TYPE SKIP: the integer at byte SKIP of the answer, as od -t TYPE reads
# it, or nothing if the answer is shorter; TYPE is u4 or d8.
field() {
  od -An -v --endian=little -t "$1" -j "$2" -N "${1:1}" "$tmp/answer" 2>/dev/null | tr -d ' ' || true
}

# start_resp BIN starts BIN on a random port, on another one while it exits
# at once, as on a port in use, and waits until it answers a final message.
msg "$tmp/ready" 2 0 0 96
start_resp() {
  local try i ready=
  for ((try = 0; try < 5 && !ready; try++)); do
    port=$((20000 + RANDOM % 20000))
    "$1" "$port" 2>"$tmp/stderr" &
    pid=$!
    exec 4<>"/dev/udp/127.0.0.1/$port"
    for ((i = 0; i < 20; i++)); do
      ask "$tmp/ready"
      if [[ -s $tmp/answer ]]; then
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

# stop_resp sends resp SIGTERM and gives it 5 s to exit 0, then SIGKILL.
stop_resp() {
  local i rc=0
  kill -TERM "$pid"
  for ((i = 0; i < 50; i++)); do
    kill -0 "$pid" 2>/dev/null || break
    sleep 0.1
  done
  if kill -0 "$pid" 2>/dev/null; then
    kill -KILL "$pid"
    fail "resp did not exit within 5 s of SIGTERM"
  fi
  wait "$pid" || rc=$?
  pid=
  [[ $rc == 0 ]] || fail "resp exited $rc after SIGTERM"
}

start_resp "$tmp/resp"

msg "$tmp/short" 1 1 100 95
ask "$tmp/short"
[[ ! -s $tmp/answer ]] || fail "answered a datagram one byte short"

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

stop_resp
grep -qxF 'resp: dropped 1 bad datagrams' "$tmp/stderr" || fail "stderr: $(<"$tmp/stderr")"

# A clock set, through a seam: fake.c wraps the timerfd calls. The first read
# of the timer after the file $FAKE_CLOCK_SET or $FAKE_CLOCK_WAKE appears
# fails with ECANCELED, as the kernel's would, if the timer was armed to
# cancel on a set. $FAKE_CLOCK_WAKE also makes the timer readable in ppoll,
# as a set does; $FAKE_CLOCK_SET stands for a set after the last ppoll.
cat >"$tmp/fake.c" <<'FAKE'
#define _GNU_SOURCE
#include <errno.h>
#include <poll.h>
#include <signal.h>
#include <stdlib.h>
#include <sys/timerfd.h>
#include <unistd.h>

int __real_timerfd_create(int clockid, int flags);
int __real_timerfd_settime(int fd, int flags, const struct itimerspec *v, struct itimerspec *old);
ssize_t __real_read(int fd, void *buf, size_t n);
int __real_ppoll(struct pollfd *fds, nfds_t n, const struct timespec *t, const sigset_t *mask);
int __wrap_timerfd_create(int clockid, int flags);
int __wrap_timerfd_settime(int fd, int flags, const struct itimerspec *v, struct itimerspec *old);
ssize_t __wrap_read(int fd, void *buf, size_t n);
int __wrap_ppoll(struct pollfd *fds, nfds_t n, const struct timespec *t, const sigset_t *mask);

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

ssize_t __wrap_read(int fd, void *buf, size_t n)
{
    if (fd == tfd && cancels &&
        ((getenv("FAKE_CLOCK_SET") && unlink(getenv("FAKE_CLOCK_SET")) == 0) ||
         (getenv("FAKE_CLOCK_WAKE") && unlink(getenv("FAKE_CLOCK_WAKE")) == 0))) {
        errno = ECANCELED;
        return -1;
    }
    return __real_read(fd, buf, n);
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
FAKE
wrap=-Wl,--wrap=timerfd_create,--wrap=timerfd_settime,--wrap=read,--wrap=ppoll
cc -O2 -static -Wall -Wextra -Werror -o "$tmp/resp-fake" "$dir/resp.c" "$tmp/fake.c" "$wrap"
export FAKE_CLOCK_SET=$tmp/set FAKE_CLOCK_WAKE=$tmp/wake
start_resp "$tmp/resp-fake"

# steps SEQ sends a probe with SEQ and prints the STEPS of resp's answer to
# it, or nothing. Answers to earlier probes are skipped; a probe without an
# answer within 1 s is sent again, for up to 10 s in all.
steps() {
  local i
  msg "$tmp/q" 1 "$1" 0 96
  cat "$tmp/q" >&4
  for ((i = 0; i < 10; i++)); do
    timeout 1 head -c 96 <&4 >"$tmp/answer" 2>/dev/null || true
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
stop_resp

# probe takes no argument with trailing characters or out of range.
cc -O2 -static -Wall -Wextra -Werror -o "$tmp/probe" "$dir/probe.c"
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
