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
 * The clock set watch of the clock probe programs: a CLOCK_REALTIME timerfd
 * armed once with TFD_TIMER_CANCEL_ON_SET, whose reads give ECANCELED after
 * the clock is set. Its count says whether the clock was set, not how often.
 */

#ifndef CLOCKPROBE_TIMERFD_H
#define CLOCKPROBE_TIMERFD_H

#include <errno.h>
#include <stdint.h>
#include <stdio.h>
#include <sys/timerfd.h>
#include <time.h>
#include <unistd.h>

/*
 * count_cancel handles a timerfd read that returned n with errno err:
 * ECANCELED counts one clock set, and the timer stays armed. Re-arming it
 * would let timerfd_settime return ECANCELED too, which would also have to
 * count; the programs never re-arm it. Returns -1 for any other error.
 */
static inline int count_cancel(ssize_t n, int err, int64_t *steps)
{
    if (n >= 0 || err == EAGAIN)
        return 0;
    if (err == ECANCELED) {
        (*steps)++;
        return 0;
    }
    return -1;
}

/* arm_timer returns the armed nonblocking timerfd, or -1. */
static inline int arm_timer(void)
{
    /* Far in the future: only the cancel matters. */
    struct itimerspec far = {.it_value = {.tv_sec = (time_t)1 << 33}};
    int tfd = timerfd_create(CLOCK_REALTIME, TFD_NONBLOCK);

    if (tfd < 0 ||
        timerfd_settime(tfd, TFD_TIMER_ABSTIME | TFD_TIMER_CANCEL_ON_SET, &far, NULL) != 0)
        return -1;
    return tfd;
}

/* read_timer reads tfd once without waiting and counts a clock set. */
static inline int read_timer(int tfd, int64_t *steps)
{
    uint64_t expirations;
    ssize_t n = read(tfd, &expirations, sizeof(expirations));

    if (count_cancel(n, errno, steps) == 0)
        return 0;
    perror("timerfd read");
    return -1;
}

#endif
