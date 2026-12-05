/*
Copyright The DRA VoIP Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

/*
 * Usage: resp PORT
 *
 * Answers clock probes (proto.h) on UDP PORT until SIGTERM or SIGINT, then
 * prints how many bad datagrams it dropped. STEPS counts the ECANCELED reads
 * of a CLOCK_REALTIME timerfd armed with TFD_TIMER_CANCEL_ON_SET: whether the
 * clock was set, not how often. Exits 1 when the timer or the socket fails,
 * and 2 on a usage error.
 */

#define _GNU_SOURCE

#include <errno.h>
#include <netinet/in.h>
#include <poll.h>
#include <signal.h>
#include <stdlib.h>
#include <sys/socket.h>
#include <sys/timerfd.h>
#include <time.h>

#include "proto.h"

/*
 * count_cancel handles a timerfd read that returned n with errno err:
 * ECANCELED counts one clock set, and the timer stays armed. Re-arming it
 * would let timerfd_settime return ECANCELED too, which would also have to
 * count; resp never re-arms it. Returns -1 for any other error.
 */
static int count_cancel(ssize_t n, int err, int64_t *steps)
{
    if (n >= 0 || err == EAGAIN)
        return 0;
    if (err == ECANCELED) {
        (*steps)++;
        return 0;
    }
    return -1;
}

#ifndef RESP_UNIT
static volatile sig_atomic_t stop;

static void on_signal(int sig)
{
    (void)sig;
    stop = 1;
}

static int64_t now(void)
{
    struct timespec ts;

    clock_gettime(CLOCK_REALTIME, &ts);
    return (int64_t)ts.tv_sec * 1000000000 + ts.tv_nsec;
}

static int read_timer(int tfd, int64_t *steps)
{
    uint64_t expirations;
    ssize_t n = read(tfd, &expirations, sizeof(expirations));

    if (count_cancel(n, errno, steps) == 0)
        return 0;
    perror("resp: timerfd read");
    return -1;
}

int main(int argc, char **argv)
{
    /* Far in the future: only the cancel matters. */
    struct itimerspec far = {.it_value = {.tv_sec = (time_t)1 << 33}};
    struct sockaddr_in addr = {.sin_family = AF_INET}, from;
    socklen_t fromlen;
    struct sigaction sa = {.sa_handler = on_signal};
    sigset_t block, orig;
    struct pollfd fds[2];
    uint8_t buf[PROTO_LEN];
    struct msg self, m;
    int64_t steps = 0;
    long port, dropped = 0;
    char *end;
    ssize_t n;
    int tfd, sock;

    if (argc != 2 || (port = strtol(argv[1], &end, 10)) < 1 || port > 65535 || *end) {
        fprintf(stderr, "usage: resp PORT\n");
        return 2;
    }
    if (read_identity(&self) != 0) {
        fprintf(stderr, "resp: cannot read the boot ID or process start\n");
        return 1;
    }
    tfd = timerfd_create(CLOCK_REALTIME, TFD_NONBLOCK);
    if (tfd < 0 ||
        timerfd_settime(tfd, TFD_TIMER_ABSTIME | TFD_TIMER_CANCEL_ON_SET, &far, NULL) != 0) {
        perror("resp: timerfd");
        return 1;
    }
    addr.sin_port = htons((uint16_t)port);
    sock = socket(AF_INET, SOCK_DGRAM, 0);
    if (sock < 0 || bind(sock, (struct sockaddr *)&addr, sizeof(addr)) != 0) {
        perror("resp: socket");
        return 1;
    }

    /* Unblocked only inside ppoll, so a signal cannot slip in before it. */
    sigaction(SIGTERM, &sa, NULL);
    sigaction(SIGINT, &sa, NULL);
    sigemptyset(&block);
    sigaddset(&block, SIGTERM);
    sigaddset(&block, SIGINT);
    sigprocmask(SIG_BLOCK, &block, &orig);
    fds[0] = (struct pollfd){.fd = sock, .events = POLLIN};
    fds[1] = (struct pollfd){.fd = tfd, .events = POLLIN};
    while (!stop) {
        if (ppoll(fds, 2, NULL, &orig) < 0) {
            if (errno == EINTR)
                continue;
            perror("resp: ppoll");
            return 1;
        }
        if ((fds[1].revents & POLLIN) && read_timer(tfd, &steps) != 0)
            return 1;
        if (!(fds[0].revents & POLLIN))
            continue;
        fromlen = sizeof(from);
        n = recvfrom(sock, buf, sizeof(buf), MSG_TRUNC | MSG_DONTWAIT,
                     (struct sockaddr *)&from, &fromlen);
        if (n < 0 && errno == EAGAIN)
            continue;
        if (n < 0) {
            perror("resp: recvfrom");
            return 1;
        }
        if (decode(buf, (size_t)n, &m) != 0) {
            dropped++;
            continue;
        }
        if (m.type == PROTO_PROBE)
            m.f[T2] = now();
        /* A clock set not yet polled still counts in this answer. */
        if (read_timer(tfd, &steps) != 0)
            return 1;
        m.f[STEPS] = steps;
        m.f[PID] = self.f[PID];
        m.f[START] = self.f[START];
        memcpy(m.boot_id, self.boot_id, sizeof(m.boot_id));
        if (m.type == PROTO_PROBE)
            m.f[T3] = now();
        encode(&m, buf);
        if (sendto(sock, buf, PROTO_LEN, 0, (struct sockaddr *)&from, fromlen) < 0)
            perror("resp: sendto");
    }
    fprintf(stderr, "resp: dropped %ld bad datagrams\n", dropped);
    return 0;
}
#endif
