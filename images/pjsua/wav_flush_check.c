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
 * Usage: wav_flush_check PATH
 *
 * Writes 40 frames of 20 ms through a WAV writer created as pjsua creates
 * its recorder with --clock-rate=8000, and exits 1 unless the size of PATH
 * after each frame is 0 before the first batch and 44 + 3840 bytes per
 * batch after it, that is, unless every batch reaches the kernel in the
 * put_frame call that writes it. Each 3840-byte batch is the 12 frames
 * that fit in the default 4000-byte buffer. Exits 2 on any other error.
 */

#include <pjlib.h>
#include <pjmedia.h>

#include <stdio.h>
#include <sys/stat.h>

#define FRAMES 40
#define SAMPLES 160 /* 20 ms at 8 kHz */
#define FRAMES_PER_BATCH 12
#define HEADER_BYTES 44
#define BATCH_BYTES (FRAMES_PER_BATCH * SAMPLES * 2)

int main(int argc, char *argv[])
{
    pj_caching_pool cp;
    pj_pool_t *pool;
    pjmedia_port *port;
    pj_int16_t samples[SAMPLES] = {0};
    struct stat st;
    int i, bad = 0;

    if (argc != 2) {
        fprintf(stderr, "usage: wav_flush_check PATH\n");
        return 2;
    }
    pj_log_set_level(1);
    if (pj_init() != PJ_SUCCESS)
        return 2;
    pj_caching_pool_init(&cp, NULL, 0);
    pool = pj_pool_create(&cp.factory, "check", 4096, 4096, NULL);
    /* 0 selects the default buffer, as in pjsua_aud.c. */
    if (pjmedia_wav_writer_port_create(pool, argv[1], 8000, 1, SAMPLES, 16,
                                       0, 0, &port) != PJ_SUCCESS)
        return 2;

    for (i = 1; i <= FRAMES; i++) {
        pjmedia_frame f = {0};
        long batches = (i - 1) / FRAMES_PER_BATCH;
        long want = batches ? HEADER_BYTES + BATCH_BYTES * batches : 0;

        f.type = PJMEDIA_FRAME_TYPE_AUDIO;
        f.buf = samples;
        f.size = sizeof(samples);
        if (pjmedia_port_put_frame(port, &f) != PJ_SUCCESS ||
            stat(argv[1], &st) != 0)
            return 2;
        if ((long)st.st_size != want) {
            fprintf(stderr, "frame %d: size %ld, want %ld\n", i,
                    (long)st.st_size, want);
            bad = 1;
        }
    }
    pjmedia_port_destroy(port);
    pj_pool_release(pool);
    pj_caching_pool_destroy(&cp);
    pj_shutdown();
    if (bad)
        return 1;
    printf("wav_flush_check: every batch reached the kernel when written\n");
    return 0;
}
