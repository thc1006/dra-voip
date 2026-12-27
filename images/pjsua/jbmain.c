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
 * The main of the image's pjsua, linked with pjsua's other objects in place
 * of its main.o, so that pjproject's source stays unmodified. It adds the
 * jitter buffer options --jb-init, --jb-min-pre, --jb-max-pre and
 * --jb-discard, and --srtp-suite, the one SDES suite pjsua offers: it takes
 * them out of the arguments, gives pjsua the rest, and sets them in the
 * config just before pjsua_init, through pjsua's on_config_init hook.
 */
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "pjsua_app.h"

/* The options' values; -1 when not given. */
struct jb_args {
    int init, min_pre, max_pre, discard, suite;
};

#define JB_ARGS_NONE { -1, -1, -1, -1, -1 }
#define SRTP_SUITE "AES_CM_128_HMAC_SHA1_80"

/* A time in msec: decimal digits only, at most 10000. */
static pj_bool_t parse_msec(const char *arg, int *msec)
{
    const char *p;

    if (*arg == '\0' || strlen(arg) > 5)
        return PJ_FALSE;
    for (p = arg; *p; ++p) {
        if (*p < '0' || *p > '9')
            return PJ_FALSE;
    }
    *msec = atoi(arg);
    return *msec <= 10000;
}

/* A discard algorithm: 0 none, 1 static, 2 progressive. */
static pj_bool_t parse_discard(const char *arg, int *algo)
{
    if (arg[0] < '0' || arg[0] > '2' || arg[1] != '\0')
        return PJ_FALSE;
    *algo = arg[0] - '0';
    return PJ_TRUE;
}

/* The suite that G2's profile takes; no test needs another. */
static pj_bool_t parse_suite(const char *arg, int *suite)
{
    *suite = 1;
    return strcmp(arg, SRTP_SUITE) == 0;
}

/*
 * Moves the options out of argv into jb, shortening argc. Fails, printing
 * why, on a value that is not decimal digits up to 10000 ms, not 0 to 2 for
 * --jb-discard, or not SRTP_SUITE for --srtp-suite.
 */
static pj_bool_t jb_take_args(int *argc, char *argv[], struct jb_args *jb)
{
    struct {
        const char *name;
        pj_bool_t (*parse)(const char *arg, int *val);
        int *val;
    } opts[] = {
        { "--jb-init", parse_msec, &jb->init },
        { "--jb-min-pre", parse_msec, &jb->min_pre },
        { "--jb-max-pre", parse_msec, &jb->max_pre },
        { "--jb-discard", parse_discard, &jb->discard },
        { "--srtp-suite", parse_suite, &jb->suite },
    };
    int i, k, n = 1;

    for (i = 1; i < *argc; ++i) {
        const char *arg = argv[i], *val = NULL;
        size_t len = 0, name;

        /* pjsua takes no option after "--". */
        if (strcmp(arg, "--") == 0) {
            while (i < *argc)
                argv[n++] = argv[i++];
            break;
        }
        for (k = 0; k < (int)PJ_ARRAY_SIZE(opts); ++k) {
            len = strlen(opts[k].name);
            if (strncmp(arg, opts[k].name, len) == 0 &&
                (arg[len] == '=' || arg[len] == '\0'))
                break;
            /*
             * pjsua takes a long option by a unique prefix, so --jb-max
             * would reach it as --jb-max-size. Refuse prefixes of ours.
             */
            name = strcspn(arg, "=");
            if (name > 2 && name < len && strncmp(arg, opts[k].name, name) == 0) {
                fprintf(stderr, "Error: invalid %.*s option\n", (int)name, arg);
                return PJ_FALSE;
            }
        }
        if (k == (int)PJ_ARRAY_SIZE(opts)) {
            argv[n++] = argv[i];
            continue;
        }
        if (arg[len] == '=')
            val = arg + len + 1;
        else if (i + 1 < *argc)
            val = argv[++i];
        if (!val || !opts[k].parse(val, opts[k].val)) {
            fprintf(stderr, "Error: invalid %s option\n", opts[k].name);
            return PJ_FALSE;
        }
    }
    /* pjsua's CLI restart passes a full array: end it only where it shrank. */
    if (n < *argc)
        argv[n] = NULL;
    *argc = n;
    return PJ_TRUE;
}

static struct jb_args jb = JB_ARGS_NONE;

static void offer_one_suite(pjsua_srtp_opt *opt)
{
    opt->crypto_count = 1;
    pj_bzero(&opt->crypto[0], sizeof(opt->crypto[0]));
    opt->crypto[0].name = pj_str(SRTP_SUITE);
}

/*
 * pjsua's on_config_init hook, which settings_dump.c calls too: sets the
 * options in jb in the config. Exits 1, printing why, when a prefetch
 * is over the maximum prefetch or the maximum prefetch over the buffer's
 * size.
 */
static void jb_config_init(pjsua_app_config *cfg)
{
    pjsua_media_config *m = &cfg->media_cfg;
    int i, max, max_pre;

    if (jb.init != -1)
        m->jb_init = jb.init;
    if (jb.min_pre != -1)
        m->jb_min_pre = jb.min_pre;
    if (jb.max_pre != -1)
        m->jb_max_pre = jb.max_pre;
    if (jb.discard != -1)
        m->jb_discard_algo = (pjmedia_jb_discard_algo)jb.discard;
    /* pjsua's local account copies cfg's; one of --id has its own. */
    if (jb.suite != -1) {
        offer_one_suite(&cfg->cfg.srtp_opt);
        for (i = 0; i < (int)cfg->acc_cnt; ++i)
            offer_one_suite(&cfg->acc_cfg[i].srtp_opt);
    }

    /*
     * With 0 or -1 for the default, as stream.c applies them:
     * pjmedia_jbuf_set_adaptive() refuses a prefetch over the maximum
     * prefetch, or a maximum prefetch over the buffer's size, and stream.c
     * ignores the error.
     */
    max = m->jb_max > 0 ? m->jb_max : 500;
    max_pre = m->jb_max_pre > 0 ? m->jb_max_pre : max * 4 / 5;
    if (m->jb_init <= max_pre && m->jb_min_pre <= max_pre && max_pre <= max)
        return;
    fprintf(stderr, "Error: jitter buffer prefetch over its maximum "
                    "prefetch or size\n");
    exit(1);
}

/* settings_dump.c includes this file without its main. */
#ifndef JBMAIN_NO_MAIN

static pjsua_app_cfg_t app;
static pj_bool_t running = PJ_TRUE;
static int exit_status;

static void on_started(pj_status_t status, const char *msg)
{
    pj_perror(3, "jbmain.c", status, "%s", msg ? msg : "");
}

/* A restart from pjsua's CLI may bring new arguments. */
static void on_stopped(pj_bool_t restart, int argc, char **argv)
{
    running = restart;
    if (argv) {
        jb = (struct jb_args)JB_ARGS_NONE;
        app.argc = argc;
        app.argv = argv;
        if (!jb_take_args(&app.argc, app.argv, &jb)) {
            running = PJ_FALSE;
            exit_status = 1;
        }
    }
}

static int main_func(int argc, char *argv[])
{
    int i;

    /* Quiet until pjsua applies --log-level. */
    pj_log_set_level(1);
    for (i = 1; i < argc; ++i) {
        if (strcmp(argv[i], "--help") == 0) {
            puts("Options of this image's pjsua:\n"
                 "  --jb-init=N         Initial prefetch, in msec (default=-1)\n"
                 "  --jb-min-pre=N      Minimum prefetch, in msec (default=-1)\n"
                 "  --jb-max-pre=N      Maximum prefetch, in msec (default=-1)\n"
                 "  --jb-discard=N      Discard algorithm: 0=none, 1=static,\n"
                 "                      2=progressive (default=2)\n"
                 "  --srtp-suite=N      The one SDES suite to offer:\n"
                 "                      " SRTP_SUITE "\n");
            break;
        }
    }
    jb = (struct jb_args)JB_ARGS_NONE;
    if (!jb_take_args(&argc, argv, &jb))
        return 1;
    app.argc = argc;
    app.argv = argv;
    app.on_started = &on_started;
    app.on_stopped = &on_stopped;
    app.on_config_init = &jb_config_init;
    signal(SIGPIPE, SIG_IGN);

    while (running) {
        if (pjsua_app_init(&app) == PJ_SUCCESS)
            pjsua_app_run(PJ_TRUE);
        else
            running = PJ_FALSE;
        /* Twice, as pjsua's own main does. */
        pjsua_app_destroy();
        pjsua_app_destroy();
    }
    return exit_status;
}

int main(int argc, char *argv[])
{
    return pj_run_app(main_func, argc, argv, 0);
}

#endif
