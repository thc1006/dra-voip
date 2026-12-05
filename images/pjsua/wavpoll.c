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
 * Usage: wavpoll WAV OUT
 *
 * Every 5 ms of CLOCK_MONOTONIC, stats WAV and writes "START END SIZE" to
 * OUT: the CLOCK_REALTIME ns before and after the stat and the size in
 * bytes, -1 while WAV does not exist. A late read does not shift or add
 * reads. Runs until SIGTERM or SIGINT, then exits 0 after the line in
 * progress. Exits 1 when OUT cannot be written or stat fails otherwise,
 * and 2 on a usage error.
 */

#define _POSIX_C_SOURCE 200809L

#include <errno.h>
#include <inttypes.h>
#include <signal.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>
#include <sys/stat.h>
#include <time.h>

#define PERIOD_NS 5000000L

static volatile sig_atomic_t stop;

static void on_signal(int sig)
{
    (void)sig;
    stop = 1;
}

static int64_t ns(clockid_t clock)
{
    struct timespec ts;

    clock_gettime(clock, &ts);
    return (int64_t)ts.tv_sec * 1000000000 + ts.tv_nsec;
}

static void add_period(struct timespec *ts)
{
    ts->tv_nsec += PERIOD_NS;
    if (ts->tv_nsec >= 1000000000L) {
        ts->tv_nsec -= 1000000000L;
        ts->tv_sec++;
    }
}

static int before(const struct timespec *a, const struct timespec *b)
{
    return a->tv_sec < b->tv_sec ||
           (a->tv_sec == b->tv_sec && a->tv_nsec < b->tv_nsec);
}

int main(int argc, char **argv)
{
    struct sigaction sa;
    struct timespec next, now;
    struct stat st;
    int64_t start, end, size;
    FILE *out;
    int err;

    if (argc != 3) {
        fprintf(stderr, "usage: wavpoll WAV OUT\n");
        return 2;
    }

    /* First, so a signal during startup still closes OUT. A handled signal
     * ends clock_nanosleep with EINTR. */
    memset(&sa, 0, sizeof(sa));
    sa.sa_handler = on_signal;
    sigemptyset(&sa.sa_mask);
    sigaction(SIGTERM, &sa, NULL);
    sigaction(SIGINT, &sa, NULL);

    out = fopen(argv[2], "w");
    if (out == NULL) {
        fprintf(stderr, "wavpoll: %s: %s\n", argv[2], strerror(errno));
        return 1;
    }

    clock_gettime(CLOCK_MONOTONIC, &next);
    while (!stop) {
        start = ns(CLOCK_REALTIME);
        if (stat(argv[1], &st) == 0) {
            size = st.st_size;
        } else if (errno == ENOENT) {
            size = -1;
        } else {
            fprintf(stderr, "wavpoll: %s: %s\n", argv[1], strerror(errno));
            return 1;
        }
        end = ns(CLOCK_REALTIME);
        fprintf(out, "%" PRId64 " %" PRId64 " %" PRId64 "\n", start, end, size);

        /* Skip the ticks already missed instead of reading them late. */
        add_period(&next);
        clock_gettime(CLOCK_MONOTONIC, &now);
        while (!before(&now, &next))
            add_period(&next);
        while (!stop && clock_nanosleep(CLOCK_MONOTONIC, TIMER_ABSTIME, &next,
                                        NULL) == EINTR)
            ;
    }

    /* A failed buffered write sets the error flag but may not fail fclose. */
    err = ferror(out);
    if (fclose(out) != 0 || err) {
        fprintf(stderr, "wavpoll: %s: write failed\n", argv[2]);
        return 1;
    }
    return 0;
}
