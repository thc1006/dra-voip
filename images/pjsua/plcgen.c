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
 * Usage: plcgen IN.wav OUT.wav LABELS.tsv SEED [OPS]
 *
 * Writes to OUT.wav the samples of IN.wav after the comma-separated
 * operations in OPS, each applied to the result of the one before, and to
 * LABELS.tsv the input sample each output sample comes from. Both WAV files
 * are 8 kHz mono 16-bit PCM with the 44-byte header pjmedia writes. An
 * operation is KIND:FRAME:COUNT, FRAME and COUNT decimals without sign or
 * leading zero, in 80-sample frames, the 10 ms G.711 frame:
 *
 *   del  drops COUNT frames from FRAME on, as a jitter buffer discards them;
 *   plc  replaces COUNT frames from FRAME on with pjmedia's PLC, as for lost
 *        packets;
 *   ins  adds COUNT frames of pjmedia's PLC before FRAME, as for frames a
 *        jitter buffer finds empty;
 *   wsola  cuts COUNT frames and up to one more from FRAME on with
 *        pjmedia's WSOLA, as a delay buffer shrinks.
 *
 * FRAME r stands for a frame drawn from SEED by splitmix64 among those
 * where the operation fits, one draw per r in order.
 *
 * PLC runs as in a G.711 stream: every frame goes through pjmedia_plc,
 * whose 5 ms delay plcgen takes out, and COUNT is at most the 24 frames
 * pjmedia conceals before it plays silence.
 *
 * LABELS.tsv has a comment line, a header line and rows OUT LEN SRC KIND:
 * output samples OUT to OUT+LEN-1 are copies of input samples SRC to
 * SRC+LEN-1 if KIND is copy; if it is none, SRC is - and they have no
 * single source. plcgen fails rather than label a sample that differs from
 * its source. The comment line names the sha256 of plcgen.c, the pjproject
 * commit, SEED (an unsigned 64-bit decimal without leading zero) and OPS.
 *
 * Exits 2 on a usage error and 1 on any other error, such as operations
 * that do not fit the samples or leave none.
 */

#include <pjlib.h>
#include <pjmedia.h>

#include <errno.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define FRAME 80 /* 10 ms at 8 kHz */
#define HEADER 44
/* The PLC's delay and WSOLA's overlap, PJMEDIA_WSOLA_DELAY_MSEC at 8 kHz. */
#define DELAY (PJMEDIA_WSOLA_DELAY_MSEC * 8)
#define MAX_PLC (PJMEDIA_MAX_PLC_DURATION_MSEC / 10)

/* The pjproject commit plcgen is built from, the image's
 * dra-voip.upstream.commit, and the sha256 of this file. */
#if !defined(PLCGEN_PJ_COMMIT) || !defined(PLCGEN_SOURCE_SHA256)
#error "build with -DPLCGEN_PJ_COMMIT=\"<commit>\" -DPLCGEN_SOURCE_SHA256=\"<sum>\""
#endif

#if __BYTE_ORDER__ != __ORDER_LITTLE_ENDIAN__
#error "WAV samples are read and written in host byte order"
#endif

/* A track is samples, each with the input sample it comes from, or -1. */
typedef struct {
    pj_int16_t *s;
    int32_t *src;
    long n, cap;
} track;

static pj_int16_t *input;
static pj_caching_pool cp;
static uint64_t rng;

/* push appends n samples from s, or zeros if s is NULL, with sources from
 * src, or -1 if src is NULL. */
static void push(track *t, const pj_int16_t *s, const int32_t *src, long n)
{
    long i;

    if (t->n + n > t->cap) {
        t->cap = 2 * (t->n + n);
        t->s = realloc(t->s, t->cap * sizeof *t->s);
        t->src = realloc(t->src, t->cap * sizeof *t->src);
        if (!t->s || !t->src) {
            perror("plcgen");
            exit(1);
        }
    }
    for (i = 0; i < n; i++) {
        t->s[t->n + i] = s ? s[i] : 0;
        t->src[t->n + i] = src ? src[i] : -1;
    }
    t->n += n;
}

static void header(unsigned char *h, long samples)
{
    static const unsigned char fmt[] = {16, 0, 0, 0, 1, 0, 1, 0, 0x40, 0x1f,
                                        0, 0, 0x80, 0x3e, 0, 0, 2, 0, 16, 0};
    uint32_t data = 2 * samples, riff = 36 + data;

    memcpy(h, "RIFF", 4);
    memcpy(h + 4, &riff, 4);
    memcpy(h + 8, "WAVEfmt ", 8);
    memcpy(h + 16, fmt, sizeof fmt);
    memcpy(h + 36, "data", 4);
    memcpy(h + 40, &data, 4);
}

/* read_wav reads path into t, refusing any header but pjmedia's and a
 * length that is not whole frames. */
static int read_wav(const char *path, track *t)
{
    unsigned char h[HEADER], want[HEADER];
    FILE *f = fopen(path, "rb");
    long size, n, i;

    if (!f || fseek(f, 0, SEEK_END) || (size = ftell(f)) < HEADER ||
        fseek(f, 0, SEEK_SET) || fread(h, 1, HEADER, f) != HEADER)
        return 1;
    n = (size - HEADER) / 2;
    header(want, n);
    if (size % 2 || n == 0 || n % FRAME || n > INT32_MAX || memcmp(h, want, HEADER))
        return 1;
    input = malloc(n * sizeof *input);
    if (!input || fread(input, 2, n, f) != (size_t)n)
        return 1;
    fclose(f);
    for (i = 0; i < n; i++)
        push(t, &input[i], &(int32_t){i}, 1);
    return 0;
}

static int write_wav(const char *path, const track *t)
{
    unsigned char h[HEADER];
    FILE *f = fopen(path, "wb");

    header(h, t->n);
    return !f || fwrite(h, 1, HEADER, f) != HEADER ||
           fwrite(t->s, 2, t->n, f) != (size_t)t->n || fclose(f);
}

static int write_labels(const char *path, const track *t, const char *seed,
                        const char *ops)
{
    FILE *f = fopen(path, "w");
    long i, j;

    if (!f)
        return 1;
    fprintf(f, "# plcgen %s pjproject %s %s seed %s ops %s\nout\tlen\tsrc\tkind\n",
            PLCGEN_SOURCE_SHA256, pj_get_version(), PLCGEN_PJ_COMMIT, seed, ops);
    for (i = 0; i < t->n; i = j) {
        for (j = i + 1; j < t->n && (t->src[i] < 0 ? t->src[j] < 0
                                     : t->src[j] == t->src[i] + (j - i)); j++)
            ;
        if (t->src[i] < 0)
            fprintf(f, "%ld\t%ld\t-\tnone\n", i, j - i);
        else
            fprintf(f, "%ld\t%ld\t%ld\tcopy\n", i, j - i, (long)t->src[i]);
    }
    return fclose(f);
}

/* conceal runs in through pjmedia's PLC with gen frames concealed before
 * frame f and the skip frames from f on lost, and takes out its delay. The
 * PLC crossfades the 5 ms before the concealment with the input a pitch
 * period earlier and the 5 ms after it with concealed samples, so those
 * have no single source either. */
static int conceal(const track *in, track *out, long f, long skip, long gen)
{
    pj_pool_t *pool = pj_pool_create(&cp.factory, "plcgen", 4096, 4096, NULL);
    pjmedia_plc *plc;
    pj_int16_t s[FRAME];
    int32_t src[FRAME];
    track raw = {0};
    long k, i, m, after = 0;

    if (!pool || pjmedia_plc_create(pool, 8000, FRAME, 0, &plc) != PJ_SUCCESS)
        return 1;
    /* raw.src is where each sample would be without the delay. */
    for (k = 0; k * FRAME < in->n || k == f; k++) {
        if (k == f) {
            for (i = raw.n - DELAY; i >= 0 && i < raw.n; i++)
                raw.src[i] = -1;
            after = 1;
            for (i = 0; i < gen; i++) {
                pjmedia_plc_generate(plc, s);
                push(&raw, s, NULL, FRAME);
            }
            k += skip;
        }
        m = in->n - k * FRAME < FRAME ? in->n - k * FRAME : FRAME;
        if (m <= 0)
            break;
        memset(s, 0, sizeof s);
        memcpy(s, in->s + k * FRAME, m * sizeof *s);
        for (i = 0; i < FRAME; i++)
            src[i] = i < m && !(after && i < DELAY) ? in->src[k * FRAME + i] : -1;
        after = 0;
        pjmedia_plc_save(plc, s);
        push(&raw, s, src, FRAME);
    }
    memset(s, 0, sizeof s);
    pjmedia_plc_save(plc, s);
    push(&raw, s, NULL, FRAME);
    push(out, raw.s + DELAY, raw.src, in->n + (gen - skip) * FRAME);
    free(raw.s);
    free(raw.src);
    pj_pool_release(pool);
    return 0;
}

/* decimal parses s, a decimal of at most 9 digits without sign or
 * leading zero, into v. */
static int decimal(const char *s, long *v)
{
    size_t n = strlen(s);

    if (n == 0 || n > 9 || strspn(s, "0123456789") != n || (s[0] == '0' && n > 1))
        return 0;
    *v = atol(s);
    return 1;
}

/* discard cuts at least c frames from frame f on with pjmedia's WSOLA, as
 * a delay buffer shrinks, with the delay buffer's options but 10 ms
 * frames: pjsua's delay buffers use the bridge's 20 ms frames and search
 * up to 20 ms past the cut, this up to 10 ms. The 5 ms where the two sides
 * overlap have no source. */
static int discard(const track *in, track *out, long f, long c)
{
    pj_pool_t *pool = pj_pool_create(&cp.factory, "plcgen", 4096, 4096, NULL);
    unsigned n = (c + 2) * FRAME, d = c * FRAME;
    pj_int16_t *r = malloc(n * sizeof *r);
    pjmedia_wsola *w;
    long a;

    if (!pool || !r ||
        pjmedia_wsola_create(pool, 8000, FRAME, 1, PJMEDIA_WSOLA_NO_FADING, &w) != PJ_SUCCESS)
        return 1;
    memcpy(r, in->s + f * FRAME, n * sizeof *r);
    if (pjmedia_wsola_discard(w, r, n, NULL, 0, &d) != PJ_SUCCESS || d < c * FRAME)
        return 1;
    a = f * FRAME + n;
    push(out, in->s, in->src, f * FRAME);
    push(out, r, NULL, DELAY);
    push(out, r + DELAY, in->src + f * FRAME + DELAY + d, n - DELAY - d);
    push(out, in->s + a, in->src + a, in->n - a);
    free(r);
    pj_pool_release(pool);
    return 0;
}

/* draw returns a number from 0 to max from SEED, by splitmix64. */
static long draw(long max)
{
    uint64_t z = rng += 0x9e3779b97f4a7c15;

    z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9;
    z = (z ^ (z >> 27)) * 0x94d049bb133111eb;
    return (long)((z ^ (z >> 31)) % (uint64_t)(max + 1));
}

/* apply applies op to in into out. It returns 2 if op is malformed and 1
 * if it does not fit in. */
static int apply(const char *op, const track *in, track *out)
{
    char k[8], fs[16], cs[16];
    long f = 0, c, last, frames = in->n / FRAME;
    int end = 0;

    if (sscanf(op, "%7[a-z]:%15[0-9r]:%15[0-9]%n", k, fs, cs, &end) != 3 || op[end] ||
        (strcmp(fs, "r") && !decimal(fs, &f)) || !decimal(cs, &c) || c < 1)
        return 2;
    if (!strcmp(k, "del") || !strcmp(k, "plc"))
        last = frames - c;
    else if (!strcmp(k, "ins"))
        last = frames;
    else if (!strcmp(k, "wsola"))
        last = frames - c - 2; /* WSOLA looks up to a frame past the cut */
    else
        return 2;
    if (!strcmp(fs, "r"))
        f = last < 0 ? 0 : draw(last);
    if (f > last || ((k[0] == 'p' || k[0] == 'i') && c > MAX_PLC))
        return 1;
    if (k[0] == 'w')
        return discard(in, out, f, c);
    if (k[0] != 'd')
        return conceal(in, out, f, k[0] == 'p' ? c : 0, c);
    push(out, in->s, in->src, f * FRAME);
    push(out, in->s + (f + c) * FRAME, in->src + (f + c) * FRAME,
         in->n - (f + c) * FRAME);
    return 0;
}

int main(int argc, char **argv)
{
    char *ops, *op, *rest;
    track cur = {0}, next;
    long i;
    int rc;

    if (argc != 5 && argc != 6) {
        fprintf(stderr, "usage: plcgen IN.wav OUT.wav LABELS.tsv SEED [OPS]\n");
        return 2;
    }
    errno = 0;
    if (!*argv[4] || strspn(argv[4], "0123456789") != strlen(argv[4]) ||
        (argv[4][0] == '0' && argv[4][1]) || (strtoull(argv[4], NULL, 10) && errno)) {
        fprintf(stderr, "plcgen: SEED %s is not an unsigned 64-bit decimal\n", argv[4]);
        return 2;
    }
    rng = strtoull(argv[4], NULL, 10);
    pj_log_set_level(1);
    if (pj_init() != PJ_SUCCESS)
        return 1;
    pj_caching_pool_init(&cp, NULL, 0);
    if (read_wav(argv[1], &cur)) {
        fprintf(stderr, "plcgen: %s is not whole 10 ms frames of 8 kHz mono "
                "16-bit PCM with pjmedia's header\n", argv[1]);
        return 1;
    }
    ops = argc == 6 ? argv[5] : "";
    for (rest = *ops ? strdup(ops) : NULL; (op = strsep(&rest, ","));) {
        next = (track){0};
        if ((rc = apply(op, &cur, &next)) != 0 || next.n == 0) {
            fprintf(stderr, "plcgen: operation %s %s\n", op,
                    rc == 2 ? "is malformed" : rc ? "does not fit the samples"
                                             : "leaves no samples");
            return rc ? rc : 1;
        }
        free(cur.s);
        free(cur.src);
        cur = next;
    }
    for (i = 0; i < cur.n; i++)
        if (cur.src[i] >= 0 && cur.s[i] != input[cur.src[i]]) {
            fprintf(stderr, "plcgen: output sample %ld differs from its source %ld\n",
                    i, (long)cur.src[i]);
            return 1;
        }
    if (write_wav(argv[2], &cur) ||
        write_labels(argv[3], &cur, argv[4], ops)) {
        fprintf(stderr, "plcgen: cannot write %s or %s\n", argv[2], argv[3]);
        return 1;
    }
    pj_caching_pool_destroy(&cp);
    pj_shutdown();
    return 0;
}
