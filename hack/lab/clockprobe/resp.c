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
 * prints how many bad datagrams it dropped. STEPS in an answer is resp's
 * clock set count (timerfd.h). Exits 1 when the timer or the socket fails,
 * and 2 on a usage error.
 */

#define _GNU_SOURCE

#include <errno.h>
#include <netinet/in.h>
#include <poll.h>
#include <signal.h>
#include <stdlib.h>
#include <sys/socket.h>

#include "proto.h"
#include "timerfd.h"

#ifndef RESP_UNIT
static volatile sig_atomic_t stop;

static void on_signal(int sig)
{
    (void)sig;
    stop = 1;
}

int main(int argc, char **argv)
{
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
    if ((tfd = arm_timer()) < 0) {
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
