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
 * Usage: probe ADDR PORT PERIOD_US OUT
 *
 * Sends a clock probe (proto.h) to resp at ADDR:PORT every PERIOD_US, 1 to
 * 1000000, of CLOCK_MONOTONIC and writes OUT: first "host BOOT_ID PID
 * START", then for each probe "SEQ T1 T2 T3 T4 STEPS_HOST STEPS_VM
 * VM_BOOT_ID VM_PID VM_START", or "lost SEQ T1 STEPS_HOST" without an answer
 * in 100 ms. On SIGTERM or SIGINT it finishes the probe, sends a final
 * message up to 3 times, writes "final STEPS_HOST STEPS_VM VM_BOOT_ID VM_PID
 * VM_START" or "final-missing STEPS_HOST", and exits. The step counts are
 * clock set counts (timerfd.h). Answers that are malformed or not for the
 * probe waited on are dropped and counted on stderr. Exits 1 when the timer,
 * the socket or OUT fails, and 2 on a usage error.
 */

#define _GNU_SOURCE

#include <arpa/inet.h>
#include <poll.h>
#include <signal.h>
#include <stdlib.h>
#include <sys/socket.h>

#include "proto.h"
#include "timerfd.h"

#define WAIT_NS 100000000L

static volatile sig_atomic_t stop;
static int sock, tfd;
static int64_t steps;
static long dropped;

static void on_signal(int sig)
{
    (void)sig;
    stop = 1;
}

static int64_t mono(void)
{
    struct timespec ts;

    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (int64_t)ts.tv_sec * 1000000000 + ts.tv_nsec;
}

/*
 * ask sends a message of type and seq at *t1 and waits up to 100 ms for its
 * answer in *m, received at *t4. Returns 1 with an answer, 0 without, and -1
 * on an error.
 */
static int ask(uint32_t type, int64_t seq, struct msg *m, int64_t *t1, int64_t *t4)
{
    struct msg q = {.type = type, .f = {[SEQ] = seq}};
    struct pollfd pfd = {.fd = sock, .events = POLLIN};
    uint8_t buf[PROTO_LEN];
    int64_t end = mono() + WAIT_NS, left;
    ssize_t n;

    q.f[T1] = *t1 = now();
    encode(&q, buf);
    if (send(sock, buf, PROTO_LEN, 0) < 0 && errno != ECONNREFUSED)
        return -1;
    while ((left = end - mono()) > 0) {
        if (poll(&pfd, 1, (int)((left + 999999) / 1000000)) < 0 && errno != EINTR)
            return -1;
        n = recv(sock, buf, sizeof(buf), MSG_TRUNC | MSG_DONTWAIT);
        if (n < 0) {
            if (errno == EAGAIN || errno == ECONNREFUSED || errno == EINTR)
                continue;
            return -1;
        }
        *t4 = now();
        if (decode(buf, (size_t)n, m) != 0 || m->type != type || m->f[SEQ] != seq) {
            dropped++;
            continue;
        }
        return 1;
    }
    return 0;
}

int main(int argc, char **argv)
{
    struct sockaddr_in addr = {.sin_family = AF_INET};
    struct sigaction sa = {.sa_handler = on_signal};
    struct timespec next;
    struct msg self, m;
    int64_t seq, t1, t4, period, at;
    char boot[37];
    long port, us;
    char *end;
    FILE *out;
    int i, got = 0, err;

    if (argc != 5 || inet_pton(AF_INET, argv[1], &addr.sin_addr) != 1 ||
        (port = strtol(argv[2], &end, 10)) < 1 || port > 65535 || *end ||
        (us = strtol(argv[3], &end, 10)) < 1 || us > 1000000 || *end) {
        fprintf(stderr, "usage: probe ADDR PORT PERIOD_US OUT\n");
        return 2;
    }
    addr.sin_port = htons((uint16_t)port);
    period = (int64_t)us * 1000;
    if (read_identity(&self) != 0 || (tfd = arm_timer()) < 0 ||
        (sock = socket(AF_INET, SOCK_DGRAM, 0)) < 0 ||
        connect(sock, (struct sockaddr *)&addr, sizeof(addr)) != 0 ||
        (out = fopen(argv[4], "w")) == NULL ||
        /* Whole lines as they come, for a reader of the running record. */
        setvbuf(out, NULL, _IOLBF, 0) != 0) {
        perror("probe: setup");
        return 1;
    }
    sigaction(SIGTERM, &sa, NULL);
    sigaction(SIGINT, &sa, NULL);
    format_boot_id(self.boot_id, boot);
    fprintf(out, "host %s %" PRId64 " %" PRId64 "\n", boot, self.f[PID], self.f[START]);

    at = mono();
    for (seq = 0; !stop; seq++) {
        if ((got = ask(PROTO_PROBE, seq, &m, &t1, &t4)) < 0 || read_timer(tfd, &steps) != 0)
            goto fail;
        if (got) {
            format_boot_id(m.boot_id, boot);
            fprintf(out, "%" PRId64 " %" PRId64 " %" PRId64 " %" PRId64 " %" PRId64
                    " %" PRId64 " %" PRId64 " %s %" PRId64 " %" PRId64 "\n",
                    seq, t1, m.f[T2], m.f[T3], t4, steps, m.f[STEPS], boot,
                    m.f[PID], m.f[START]);
        } else {
            fprintf(out, "lost %" PRId64 " %" PRId64 " %" PRId64 "\n", seq, t1, steps);
        }
        /* A late tick skips the ticks missed instead of probing them late. */
        for (at += period; at <= mono(); at += period)
            ;
        next = (struct timespec){.tv_sec = at / 1000000000, .tv_nsec = at % 1000000000};
        while (!stop && clock_nanosleep(CLOCK_MONOTONIC, TIMER_ABSTIME, &next, NULL) == EINTR)
            ;
    }

    for (i = 0, got = 0; got == 0 && i < 3; i++)
        if ((got = ask(PROTO_FINAL, seq, &m, &t1, &t4)) < 0)
            goto fail;
    if (read_timer(tfd, &steps) != 0)
        goto fail;
    if (got) {
        format_boot_id(m.boot_id, boot);
        fprintf(out, "final %" PRId64 " %" PRId64 " %s %" PRId64 " %" PRId64 "\n", steps,
                m.f[STEPS], boot, m.f[PID], m.f[START]);
    } else {
        fprintf(out, "final-missing %" PRId64 "\n", steps);
    }
    err = ferror(out);
    if (fclose(out) != 0 || err) {
        perror("probe: write");
        return 1;
    }
    fprintf(stderr, "probe: dropped %ld answers\n", dropped);
    return 0;

fail:
    perror("probe");
    fclose(out);
    return 1;
}
