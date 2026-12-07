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
 * Usage: plcgen_check PLCGEN DIR
 *
 * Runs PLCGEN on a 2 s input it writes to DIR and fails unless each output
 * has pjmedia's header, its labels cover it with copy and none rows, each
 * sample labeled copy equals its source, and the rows of each operation
 * are the ones pinned here. Exits 1 when a check fails and 2 on any other
 * error.
 */

#include <math.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/wait.h>

#define N 16000 /* 2 s at 8 kHz */
#define MAX (2 * N)

static const char *gen;
static char wav[4096], out_wav[4096], tsv[4096];
static unsigned char hdr[44] = "RIFF\x24\x7d\0\0WAVEfmt \x10\0\0\0\x01\0\x01\0"
                               "\x40\x1f\0\0\x80\x3e\0\0\x02\0\x10\0data\x00\x7d\0\0";
static int16_t in[N], out[MAX];
static long n, src[MAX]; /* output samples, and each one's source or -1 */
static char rows[65536]; /* the label rows after the comment line */
static int bad;

static void fail(const char *ops, const char *what, long v)
{
    fprintf(stderr, "plcgen_check: \"%s\": %s: %ld\n", ops, what, v);
    bad = 1;
}

/* read_output reads the output and labels of ops into out, src and kind. */
static void read_output(const char *ops)
{
    char line[256], s[32], k[16];
    unsigned char h[44];
    uint32_t data, riff;
    long o, len, i, j = 0;
    size_t r = 0;
    FILE *f = fopen(out_wav, "rb");

    if (!f || fread(h, 1, 44, f) != 44)
        exit(2);
    n = (long)fread(out, 2, MAX, f);
    fclose(f);
    data = 2 * n, riff = 36 + data;
    if (memcmp(h, hdr, 4) || memcmp(h + 4, &riff, 4) || memcmp(h + 8, hdr + 8, 32) ||
        memcmp(h + 40, &data, 4))
        fail(ops, "output header is not pjmedia's for its length", n);
    if (!(f = fopen(tsv, "r")) || !fgets(line, sizeof line, f) || line[0] != '#' ||
        !fgets(line, sizeof line, f) || strcmp(line, "out\tlen\tsrc\tkind\n"))
        exit(2);
    rows[0] = 0;
    for (; fgets(line, sizeof line, f); j = o + len) {
        if (sscanf(line, "%ld\t%ld\t%31s\t%15s", &o, &len, s, k) != 4 ||
            o != j || len < 1 || o + len > n ||
            strcmp(k, strcmp(s, "-") ? "copy" : "none") || r + strlen(line) >= sizeof rows) {
            fail(ops, "bad label row at sample", j);
            break;
        }
        r += strlen(strcpy(rows + r, line));
        for (i = 0; i < len; i++)
            src[o + i] = strcmp(s, "-") ? atol(s) + i : -1;
    }
    fclose(f);
    if (j != n)
        fail(ops, "labels end at sample", j);
}

/* run runs PLCGEN with seed and ops and returns its exit status. On 0 it
 * reads and checks the output. */
static int run(const char *seed, const char *ops)
{
    char cmd[16384];
    long j;
    int rc;

    snprintf(cmd, sizeof cmd, "'%s' '%s' '%s' '%s' '%s' '%s'", gen, wav,
             out_wav, tsv, seed, ops);
    if ((rc = system(cmd)) == -1 || !WIFEXITED(rc))
        exit(2);
    if ((rc = WEXITSTATUS(rc)) != 0)
        return rc;
    read_output(ops);
    for (j = 0; j < n; j++)
        if (src[j] >= N || (src[j] >= 0 && out[j] != in[src[j]])) {
            fail(ops, "sample differs from its label", j);
            break;
        }
    return 0;
}

/* pinned fails unless running ops with seed exits 0 and writes the rows
 * want, written with spaces for tabs. */
static void pinned(const char *seed, const char *ops, const char *want)
{
    char w[4096];
    size_t i;

    for (i = 0; want[i] && i < sizeof w - 1; i++)
        w[i] = want[i] == ' ' ? '\t' : want[i];
    w[i] = 0;
    if (run(seed, ops) || strcmp(rows, w)) {
        fprintf(stderr, "plcgen_check: \"%s\": rows\n%swant\n%s", ops, rows, w);
        bad = 1;
    }
}

int main(int argc, char **argv)
{
    static const char *unfit[] = {"plc:50:25", "ins:0:25", "plc:199:2",
                                  "ins:201:1", "wsola:197:2", "wsola:r:199"};
    static const char *fit[] = {"plc:0:3", "plc:196:4", "ins:0:1", "ins:200:24",
                                "wsola:0:1", "wsola:196:2", "wsola:r:198",
                                "del:r:1,plc:r:24,ins:r:24,wsola:r:5"};
    static const char *malformed[] = {"del:1r:1", "del:rr:1", "del:r", "wsola:-1:1",
                                      "del:r:01"};
    FILE *f;
    long i;
    int rc;

    if (argc != 3) {
        fprintf(stderr, "usage: plcgen_check PLCGEN DIR\n");
        return 2;
    }
    gen = argv[1];
    snprintf(wav, sizeof wav, "%s/in.wav", argv[2]);
    snprintf(out_wav, sizeof out_wav, "%s/out.wav", argv[2]);
    snprintf(tsv, sizeof tsv, "%s/labels.tsv", argv[2]);
    /* A tone and noise, so that no two frames are alike. */
    srand(1);
    for (i = 0; i < N; i++)
        in[i] = (int16_t)(8000 * sin(i * 2 * M_PI * 440 / 8000) + rand() % 2001 - 1000);
    if (!(f = fopen(wav, "wb")) || fwrite(hdr, 1, 44, f) != 44 ||
        fwrite(in, 2, N, f) != N || fclose(f))
        return 2;

    /* Lost frames 50 to 52 have no source, nor have the 5 ms on each side
     * that the PLC crossfades: before the loss with the input a pitch period
     * earlier, after it with concealed samples. */
    pinned("1", "plc:50:3", "0 3960 0 copy\n3960 320 - none\n4280 11720 4280 copy\n");
    pinned("1", "ins:50:2", "0 3960 0 copy\n3960 240 - none\n4200 11960 4040 copy\n");

    /* WSOLA cuts the frames and up to a frame more where the two sides
     * match best, here 218 and 91 samples, and overlaps 5 ms of each. After
     * the cut the input is no longer whole frames; PLC keeps the part frame
     * at the end. */
    pinned("1", "wsola:50:2", "0 4000 0 copy\n4000 40 - none\n4040 11742 4258 copy\n");
    pinned("1", "wsola:10:1,plc:150:3",
           "0 800 0 copy\n800 40 - none\n840 11120 931 copy\n"
           "11960 320 - none\n12280 3629 12371 copy\n");

    /* Frames given as r come from SEED by splitmix64, drawn in order among
     * the frames where each operation fits: SEED 7 draws 87 then 4, SEED 8
     * draws 22 then 17, and SEED 3 draws 1, the last of 0 and 1, for
     * del:r:199. */
    pinned("7", "del:r:1,ins:r:1",
           "0 280 0 copy\n280 160 - none\n440 6600 360 copy\n7040 8960 7040 copy\n");
    pinned("8", "del:r:1,ins:r:1",
           "0 1320 0 copy\n1320 160 - none\n1480 360 1400 copy\n1840 14160 1840 copy\n");
    pinned("3", "del:r:199", "0 80 0 copy\n");
    if ((rc = run("18446744073709551616", "del:r:1")) != 2)
        fail("del:r:1", "exit status with seed 2^64", rc);
    if ((rc = run("18446744073709551615", "del:r:1")) != 0)
        fail("del:r:1", "exit status with seed 2^64-1", rc);
    for (i = 0; i < (long)(sizeof malformed / sizeof *malformed); i++)
        if ((rc = run("1", malformed[i])) != 2)
            fail(malformed[i], "exit status", rc);
    for (i = 0; i < (long)(sizeof fit / sizeof *fit); i++)
        if ((rc = run("1", fit[i])) != 0)
            fail(fit[i], "exit status", rc);
    for (i = 0; i < (long)(sizeof unfit / sizeof *unfit); i++)
        if ((rc = run("1", unfit[i])) != 1)
            fail(unfit[i], "exit status", rc);
    if (bad)
        return 1;
    printf("plcgen_check: outputs match their labels\n");
    return 0;
}
