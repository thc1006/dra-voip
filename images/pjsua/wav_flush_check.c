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
 * Usage: wav_flush_check PATH CLOSE_PATH
 *
 * Writes 40 frames of 20 ms through a WAV writer created as pjsua creates
 * its recorder with --clock-rate=8000, and fails unless the size of PATH
 * after each frame is 0 before the first batch and 44 + 3840 bytes per
 * batch after it, that is, unless every batch reaches the kernel in the
 * put_frame call that writes it. Each 3840-byte batch is the 12 frames
 * that fit in the default 4000-byte buffer.
 *
 * Then writes 12, 24 and 25 frames to CLOSE_PATH, each time with a new
 * writer that it closes, and fails unless the size before the close is as
 * above and the closed file holds every frame: 44 + 320 bytes per frame,
 * RIFF and data lengths to match, 160 samples per frame, and every sample
 * as written. Samples count up from 1, so a lost, zeroed or reordered
 * frame shows even where the size is right. The close
 * writes what is left in the buffer, a full batch when the frame count is
 * a multiple of 12, so the last size change a reader polls can be the close
 * and not a batch.
 *
 * Exits 1 when a check fails, with "close" in the message for the second
 * part, and 2 on any other error.
 */

#include <pjlib.h>
#include <pjmedia.h>

#include <fcntl.h>
#include <stdio.h>
#include <sys/stat.h>
#include <unistd.h>

#define FRAMES 40
#define SAMPLES 160 /* 20 ms at 8 kHz */
#define FRAME_BYTES (SAMPLES * 2)
#define FRAMES_PER_BATCH 12
#define HEADER_BYTES 44
#define BATCH_BYTES (FRAMES_PER_BATCH * FRAME_BYTES)
#define MAX_CLOSE_FRAMES 25

static pj_int16_t samples[SAMPLES];
static long written; /* samples put since the writer was created */

/* sample is the value of the nth sample put to a writer: nonzero and
 * distinct for the first 32767. */
static long sample(long n)
{
    return n % 32767 + 1;
}

/* open_size is the size of the file after frames frames while it is open. */
static long open_size(int frames)
{
    long batches = (frames - 1) / FRAMES_PER_BATCH;

    return batches ? HEADER_BYTES + BATCH_BYTES * batches : 0;
}

static pjmedia_port *create(pj_pool_t *pool, const char *path)
{
    pjmedia_port *port;

    written = 0;
    /* 0 selects the default buffer, as in pjsua_aud.c. */
    if (pjmedia_wav_writer_port_create(pool, path, 8000, 1, SAMPLES, 16,
                                       0, 0, &port) != PJ_SUCCESS)
        return NULL;
    return port;
}

/* put writes one frame and returns the size of path after it, or -1. */
static long put(pjmedia_port *port, const char *path)
{
    pjmedia_frame f = {0};
    struct stat st;
    int i;

    for (i = 0; i < SAMPLES; i++)
        samples[i] = (pj_int16_t)sample(written++);
    f.type = PJMEDIA_FRAME_TYPE_AUDIO;
    f.buf = samples;
    f.size = sizeof(samples);
    if (pjmedia_port_put_frame(port, &f) != PJ_SUCCESS ||
        stat(path, &st) != 0)
        return -1;
    return (long)st.st_size;
}

/* le reads the n-byte little-endian field at p. */
static long le(const unsigned char *p, int n)
{
    long v = 0;

    while (n--)
        v = v << 8 | p[n];
    return v;
}

/* destroy closes port and reports whether the close succeeded. */
static int destroy(pjmedia_port *port, int frames)
{
    pj_status_t status = pjmedia_port_destroy(port);

    if (status != PJ_SUCCESS)
        fprintf(stderr, "close after %d frames: pjmedia_port_destroy "
                "returned %d\n", frames, status);
    return status == PJ_SUCCESS;
}

static int want(int frames, const char *what, long got, long w)
{
    if (got == w)
        return 0;
    fprintf(stderr, "close after %d frames: %s %ld, want %ld\n", frames,
            what, got, w);
    return 1;
}

/* check_close writes frames frames to path, closes the writer and reads the
 * file back. It returns 1 if a check fails and 2 on any other error. */
static int check_close(pj_pool_t *pool, const char *path, int frames)
{
    pjmedia_port *port;
    unsigned char h[HEADER_BYTES], d[MAX_CLOSE_FRAMES * FRAME_BYTES];
    long before = 0, size, align, got;
    ssize_t n, nd;
    struct stat st;
    int i, fd, bad = 0;

    /* d holds the data of at most MAX_CLOSE_FRAMES frames. */
    if (frames < 1 || frames > MAX_CLOSE_FRAMES) {
        fprintf(stderr, "close after %d frames: not 1 to %d\n", frames,
                MAX_CLOSE_FRAMES);
        return 2;
    }
    if ((port = create(pool, path)) == NULL)
        return 2;
    for (i = 0; i < frames; i++) {
        if ((before = put(port, path)) < 0) {
            pjmedia_port_destroy(port);
            return 2;
        }
    }
    bad |= want(frames, "size before close", before, open_size(frames));
    if (!destroy(port, frames))
        return 2;
    if (stat(path, &st) != 0 || (fd = open(path, O_RDONLY)) < 0)
        return 2;
    n = pread(fd, h, sizeof(h), 0);
    nd = pread(fd, d, FRAME_BYTES * frames, HEADER_BYTES);
    close(fd);
    if (n != (ssize_t)sizeof(h) || nd < 0)
        return 2;
    size = (long)st.st_size;
    align = le(h + 32, 2);
    bad |= want(frames, "size", size, HEADER_BYTES + FRAME_BYTES * frames);
    bad |= want(frames, "RIFF length", le(h + 4, 4),
                HEADER_BYTES - 8 + FRAME_BYTES * frames);
    bad |= want(frames, "data length", le(h + 40, 4), FRAME_BYTES * frames);
    bad |= want(frames, "block align", align, 2);
    if (align > 0)
        bad |= want(frames, "samples", le(h + 40, 4) / align,
                    SAMPLES * frames);
    bad |= want(frames, "data bytes read", nd, FRAME_BYTES * frames);
    for (i = 0; i < nd / 2; i++) {
        got = (pj_int16_t)le(d + 2 * i, 2);
        if (got != sample(i)) {
            fprintf(stderr, "close after %d frames: sample %d is %ld, "
                    "want %ld\n", frames, i, got, sample(i));
            bad = 1;
            break;
        }
    }
    if (!bad)
        printf("wav_flush_check: the close after %d frames wrote %ld bytes "
               "for %ld in all\n", frames, size - before, size);
    return bad;
}

int main(int argc, char *argv[])
{
    static const int closes[] = {12, 24, 25};
    pj_caching_pool cp;
    pj_pool_t *pool;
    pjmedia_port *port;
    long size;
    int i, rc, bad = 0;

    if (argc != 3) {
        fprintf(stderr, "usage: wav_flush_check PATH CLOSE_PATH\n");
        return 2;
    }
    pj_log_set_level(1);
    if (pj_init() != PJ_SUCCESS)
        return 2;
    pj_caching_pool_init(&cp, NULL, 0);
    pool = pj_pool_create(&cp.factory, "check", 4096, 4096, NULL);
    if ((port = create(pool, argv[1])) == NULL)
        return 2;

    for (i = 1; i <= FRAMES; i++) {
        if ((size = put(port, argv[1])) < 0) {
            pjmedia_port_destroy(port);
            return 2;
        }
        if (size != open_size(i)) {
            fprintf(stderr, "frame %d: size %ld, want %ld\n", i, size,
                    open_size(i));
            bad = 1;
        }
    }
    if (!destroy(port, FRAMES))
        return 2;
    for (i = 0; i < (int)PJ_ARRAY_SIZE(closes); i++) {
        if ((rc = check_close(pool, argv[2], closes[i])) == 2)
            return 2;
        bad |= rc;
    }
    pj_pool_release(pool);
    pj_caching_pool_destroy(&cp);
    pj_shutdown();
    if (bad)
        return 1;
    printf("wav_flush_check: every batch reached the kernel when written\n");
    return 0;
}
