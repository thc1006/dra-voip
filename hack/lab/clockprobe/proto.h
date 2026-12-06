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
 * The clock probe protocol: one UDP datagram of PROTO_LEN bytes, little-endian:
 * magic, version, type and a zero pad as u32, the int64 fields in enum order
 * from byte 16, the 16-byte boot ID from byte 72, zeros. The host sends
 * PROTO_PROBE with SEQ and T1, and PROTO_FINAL after the last probe. The VM
 * answers each with the same type, SEQ and T1, its STEPS and its identity:
 * PID, START (field 22 of /proc/self/stat) and the boot ID. The answer to a
 * probe also carries the VM's T2 and T3.
 */

#ifndef CLOCKPROBE_PROTO_H
#define CLOCKPROBE_PROTO_H

#include <endian.h>
#include <inttypes.h>
#include <stdio.h>
#include <string.h>
#include <time.h>
#include <unistd.h>

#define PROTO_MAGIC 0x44524150u
#define PROTO_VERSION 1u
#define PROTO_PROBE 1u
#define PROTO_FINAL 2u
#define PROTO_LEN 96

enum { SEQ, T1, T2, T3, STEPS, PID, START, NFIELDS };

struct msg {
    uint32_t type;
    int64_t f[NFIELDS];
    uint8_t boot_id[16];
};

static inline void encode(const struct msg *m, uint8_t b[PROTO_LEN])
{
    uint32_t h[4] = {htole32(PROTO_MAGIC), htole32(PROTO_VERSION), htole32(m->type), 0};
    uint64_t v;
    int i;

    memset(b, 0, PROTO_LEN);
    memcpy(b, h, sizeof(h));
    for (i = 0; i < NFIELDS; i++) {
        v = htole64((uint64_t)m->f[i]);
        memcpy(b + 16 + 8 * i, &v, sizeof(v));
    }
    memcpy(b + 72, m->boot_id, sizeof(m->boot_id));
}

/* decode returns -1 for a datagram of the wrong length, magic, version or type. */
static inline int decode(const uint8_t *b, size_t n, struct msg *m)
{
    uint32_t h[4];
    uint64_t v;
    int i;

    if (n != PROTO_LEN)
        return -1;
    memcpy(h, b, sizeof(h));
    m->type = le32toh(h[2]);
    if (le32toh(h[0]) != PROTO_MAGIC || le32toh(h[1]) != PROTO_VERSION ||
        (m->type != PROTO_PROBE && m->type != PROTO_FINAL))
        return -1;
    for (i = 0; i < NFIELDS; i++) {
        memcpy(&v, b + 16 + 8 * i, sizeof(v));
        m->f[i] = (int64_t)le64toh(v);
    }
    memcpy(m->boot_id, b + 72, sizeof(m->boot_id));
    return 0;
}

/* now reads CLOCK_REALTIME in ns. */
static inline int64_t now(void)
{
    struct timespec ts;

    clock_gettime(CLOCK_REALTIME, &ts);
    return (int64_t)ts.tv_sec * 1000000000 + ts.tv_nsec;
}

/* format_boot_id writes id as the UUID that boot_id holds. */
static inline void format_boot_id(const uint8_t id[16], char out[37])
{
    char *p = out;
    int i;

    for (i = 0; i < 16; i++)
        p += sprintf(p, "%s%02x", i == 4 || i == 6 || i == 8 || i == 10 ? "-" : "", id[i]);
}

/* read_identity sets m's PID, START and boot ID to this process's. */
static inline int read_identity(struct msg *m)
{
    char buf[1024], *p = buf;
    FILE *f = fopen("/proc/sys/kernel/random/boot_id", "r");
    size_t n = f ? fread(buf, 1, sizeof(buf) - 1, f) : 0;
    int i;

    if (f)
        fclose(f);
    buf[n] = '\0';
    if (n != 37)
        return -1;
    for (i = 0; i < 16; i++, p += 2) {
        if (*p == '-')
            p++;
        if (sscanf(p, "%2hhx", &m->boot_id[i]) != 1)
            return -1;
    }

    m->f[PID] = getpid();
    f = fopen("/proc/self/stat", "r");
    n = f ? fread(buf, 1, sizeof(buf) - 1, f) : 0;
    if (f)
        fclose(f);
    buf[n] = '\0';
    /* The command name can hold spaces; field 3 starts after its ')'. */
    p = strrchr(buf, ')');
    for (i = 3; p != NULL && i <= 22; i++)
        p = strchr(p + 1, ' ');
    return p != NULL && sscanf(p, "%" SCNd64, &m->f[START]) == 1 ? 0 : -1;
}

#endif
