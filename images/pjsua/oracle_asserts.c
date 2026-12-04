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
 * Fails the image build if a pjproject constant the G0 oracle depends on is
 * not the value the oracle assumes. Each #error names its macro first, so
 * the Containerfile's self-test can tell the checks apart.
 *
 * MAX_JUMP_MSEC (clock_thread.c) and SEND_ERR_COUNT_TO_REPORT (stream.c)
 * are private to .c files and cannot be checked here; the pinned pjproject
 * commit fixes them.
 */

#include <pjmedia/config.h>
#include <pjsua-lib/pjsua.h>

/* !defined() first: an undefined macro would compare as 0 in #if. */

#if !defined(PJMEDIA_MAX_PLC_DURATION_MSEC) || PJMEDIA_MAX_PLC_DURATION_MSEC != 240
#error "PJMEDIA_MAX_PLC_DURATION_MSEC must be 240"
#endif

#if !defined(PJMEDIA_JBUF_DISC_MIN_GAP) || PJMEDIA_JBUF_DISC_MIN_GAP != 200
#error "PJMEDIA_JBUF_DISC_MIN_GAP must be 200"
#endif

#if !defined(PJMEDIA_RTP_NAT_PROBATION_CNT) || PJMEDIA_RTP_NAT_PROBATION_CNT != 10
#error "PJMEDIA_RTP_NAT_PROBATION_CNT must be 10"
#endif

#if !defined(PJMEDIA_TRANSPORT_SWITCH_REMOTE_ADDR) || PJMEDIA_TRANSPORT_SWITCH_REMOTE_ADDR != 1
#error "PJMEDIA_TRANSPORT_SWITCH_REMOTE_ADDR must be 1"
#endif

#if !defined(PJMEDIA_STREAM_SOFT_START) || PJMEDIA_STREAM_SOFT_START != 1
#error "PJMEDIA_STREAM_SOFT_START must be 1"
#endif

#if !defined(PJMEDIA_HAS_ALAW_ULAW_TABLE) || PJMEDIA_HAS_ALAW_ULAW_TABLE != 1
#error "PJMEDIA_HAS_ALAW_ULAW_TABLE must be 1"
#endif

#if !defined(PJMEDIA_FILE_PORT_BUFSIZE) || PJMEDIA_FILE_PORT_BUFSIZE != 4000
#error "PJMEDIA_FILE_PORT_BUFSIZE must be 4000"
#endif

#if !defined(PJSUA_DEFAULT_AUDIO_FRAME_PTIME) || PJSUA_DEFAULT_AUDIO_FRAME_PTIME != 20
#error "PJSUA_DEFAULT_AUDIO_FRAME_PTIME must be 20"
#endif

#if !defined(PJMEDIA_WSOLA_DELAY_MSEC) || PJMEDIA_WSOLA_DELAY_MSEC != 5
#error "PJMEDIA_WSOLA_DELAY_MSEC must be 5"
#endif

#if !defined(PJMEDIA_WSOLA_MAX_EXPAND_MSEC) || PJMEDIA_WSOLA_MAX_EXPAND_MSEC != 80
#error "PJMEDIA_WSOLA_MAX_EXPAND_MSEC must be 80"
#endif

/* The cap needs PLC fading; the delay buffer's WSOLA never fades, so it has no cap. */
#if !defined(PJMEDIA_WSOLA_PLC_NO_FADING) || PJMEDIA_WSOLA_PLC_NO_FADING != 0
#error "PJMEDIA_WSOLA_PLC_NO_FADING must be 0"
#endif

#if !defined(PJMEDIA_CONF_PARALLEL_BRIDGE_BACKEND) || PJMEDIA_CONF_PARALLEL_BRIDGE_BACKEND != 2
#error "PJMEDIA_CONF_PARALLEL_BRIDGE_BACKEND must be 2"
#endif

#if !defined(PJMEDIA_CONF_BACKEND) || PJMEDIA_CONF_BACKEND != PJMEDIA_CONF_PARALLEL_BRIDGE_BACKEND
#error "PJMEDIA_CONF_BACKEND must be PJMEDIA_CONF_PARALLEL_BRIDGE_BACKEND"
#endif
