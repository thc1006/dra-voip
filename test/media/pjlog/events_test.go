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

package pjlog_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/pjlog"
)

func parse(t *testing.T, in string) []pjlog.Line {
	t.Helper()
	lines, err := pjlog.Parse(strings.NewReader(in), utc("2026-12-05T12:00:30Z"))
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

const strm = "strm0x7f5710023bb8"

func TestW0(t *testing.T) {
	lines := parse(t, line("12:00:01.200", strm, ' ', 7, "Jitter buffer reset")+
		line("12:00:01.234", strm, '!', 0, "Resetting jitter buffer in stream playback start")+
		line("12:00:01.234", strm, ' ', 0, "Jitter buffer reset")+
		line("12:00:05.000", strm, '!', 0, "Resetting jitter buffer in stream playback start"))
	got, ok := pjlog.W0(lines)
	// WAV sample 0 is 20 ms after the first such line.
	if want := utc("2026-12-05T12:00:01.254Z"); !ok || !got.Equal(want) {
		t.Errorf("W0 = %v, %v, want %v", got, ok, want)
	}
}

func TestW0Missing(t *testing.T) {
	lines := parse(t, line("12:00:01.200", strm, ' ', 7, "Jitter buffer reset")+
		line("12:00:01.300", strm, ' ', 0, "Resetting jitter buffer"))
	if got, ok := pjlog.W0(lines); ok {
		t.Errorf("W0 = %v, want none", got)
	}
}

func TestDisconnectRecorder(t *testing.T) {
	const rec = "/run/pjsua/rec.wav"
	lines := parse(t, line("12:00:01.000", "conf_thread.c", ' ', 1, "Port 5 (sip:ua-a@10.77.10.21) transmitting to port 2 ("+rec+")")+
		line("12:00:21.000", "conf_thread.c", ' ', 1, "Port 1 (/in/tone.wav) stop transmitting to port 5 (sip:ua-a@10.77.10.21)")+
		line("12:00:21.001", "conf_thread.c", ' ', 1, "Port 5 (sip:ua-a@10.77.10.21) stop transmitting to port 2 ("+rec+")")+
		line("12:00:21.002", "conf_thread.c", ' ', 1, "Port 6 (sip:ua-c@10.77.10.23) stop transmitting to port 3 ("+rec+".old)")+
		line("12:00:25.436", "conf_thread.c", ' ', 3, "Stop any transmission from port 2 ("+rec+")"))
	got, ok := pjlog.Disconnect(lines, rec)
	if want := utc("2026-12-05T12:00:21.001Z"); !ok || !got.Equal(want) {
		t.Errorf("Disconnect = %v, %v, want %v", got, ok, want)
	}

	// The recorder stops recording at the last disconnect.
	again := parse(t, line("12:00:21.001", "conf_thread.c", ' ', 1, "Port 5 (sip:ua-a@10.77.10.21) stop transmitting to port 2 ("+rec+")")+
		line("12:00:22.500", "conf_thread.c", ' ', 1, "Port 7 (sip:ua-c@10.77.10.23) stop transmitting to port 2 ("+rec+")"))
	if got, ok := pjlog.Disconnect(again, rec); !ok || !got.Equal(utc("2026-12-05T12:00:22.500Z")) {
		t.Errorf("Disconnect after two = %v, %v, want the second", got, ok)
	}
	if got, ok := pjlog.Disconnect(lines[:2], rec); ok {
		t.Errorf("Disconnect without the line = %v, want none", got)
	}
}

func TestDestroy(t *testing.T) {
	const other = "strm0x7f5710099bb8"
	start := line("12:00:01.234", strm, '!', 0, "Resetting jitter buffer in stream playback start")
	destroy := func(at, sender string) string { return line(at, sender, ' ', 8, "Stream destroying") }
	for _, tc := range []struct{ name, log, want string }{
		{"its last line", start + destroy("12:00:05.000", strm) + destroy("12:00:21.001", strm), "2026-12-05T12:00:21.001Z"},
		{"another stream's after it", start + destroy("12:00:21.001", strm) + destroy("12:00:21.003", other), "2026-12-05T12:00:21.001Z"},
		{"only another stream's", start + destroy("12:00:21.001", other), ""},
		{"no playback start", destroy("12:00:21.001", strm), ""},
	} {
		var want time.Time
		if tc.want != "" {
			want = utc(tc.want)
		}
		if got, ok := pjlog.Destroy(parse(t, tc.log)); ok != (tc.want != "") || !got.Equal(want) {
			t.Errorf("%s: Destroy = %v, %v, want %v", tc.name, got, ok, want)
		}
	}
}

func TestJBEvents(t *testing.T) {
	lines := parse(t, line("12:00:02.000", strm, ' ', 0, "Jitter buffer empty (prefetch=0), plc invoked")+
		line("12:00:02.100", strm, ' ', 0, "Jitter buffer is bufferring (prefetch=0)")+
		line("12:00:03.000", strm, ' ', 0, "Frame lost, recovered!")+
		line("12:00:04.000", strm, ' ', 0, "Frame lost!"))
	got := pjlog.JBEvents(lines)
	want := []time.Time{utc("2026-12-05T12:00:02Z"), utc("2026-12-05T12:00:03Z"), utc("2026-12-05T12:00:04Z")}
	if !slices.EqualFunc(got, want, time.Time.Equal) {
		t.Errorf("JBEvents = %v, want %v", got, want)
	}
}

// TestJBEventsPrefetch counts a prefetch after normal frames, not the one
// that opens playback, as pjsua logs them with --jb-init=40.
func TestJBEventsPrefetch(t *testing.T) {
	lines := parse(t, line("12:00:01.234", strm, '!', 0, "Resetting jitter buffer in stream playback start")+
		line("12:00:01.254", strm, '!', 0, "Jitter buffer is bufferring (prefetch=4), plc invoked")+
		line("12:00:01.294", strm, '!', 0, "Jitter buffer starts returning normal frames (after 2 empty/lost)")+
		line("12:00:02.000", strm, '!', 0, "Jitter buffer empty (prefetch=4), plc invoked")+
		line("12:00:02.020", strm, ' ', 0, "Jitter buffer is bufferring (prefetch=4), plc invoked")+
		line("12:00:02.060", strm, ' ', 0, "Jitter buffer starts returning normal frames (after 3 empty/lost)")+
		line("12:00:05.000", strm, ' ', 0, "Jitter buffer is bufferring (prefetch=4), plc invoked"))
	got := pjlog.JBEvents(lines)
	want := []time.Time{utc("2026-12-05T12:00:02Z"), utc("2026-12-05T12:00:02.020Z"), utc("2026-12-05T12:00:05Z")}
	if !slices.EqualFunc(got, want, time.Time.Equal) {
		t.Errorf("JBEvents = %v, want %v", got, want)
	}
}

// TestJBRestarts reads a restart reset among the resets every stream logs
// at its creation and playback start, and the one of a paused decoder.
func TestJBRestarts(t *testing.T) {
	const other = "strm0x7f697c023bb8"
	lines := parse(t, line("12:00:01.068", strm, ' ', 7, "Jitter buffer reset")+
		line("12:00:01.098", strm, ' ', 0, "Resetting jitter buffer in stream playback start")+
		line("12:00:01.099", strm, ' ', 0, "Jitter buffer reset")+
		line("12:00:01.099", other, ' ', 0, "Jitter buffer reset")+
		line("12:00:04.000", strm, ' ', 0, "Jitter buffer reset")+
		line("12:00:04.000", other, ' ', 0, "Frame lost, recovered!")+
		line("12:00:04.001", strm, ' ', 0, "Jitter buffer reset")+
		line("12:00:09.000", strm, ' ', 0, "Jitter buffer reset")+
		line("12:00:09.000", strm, ' ', 0, "Decoder stream paused"))
	got := pjlog.JBRestarts(lines)
	want := []time.Time{utc("2026-12-05T12:00:04.001Z")}
	if !slices.EqualFunc(got, want, time.Time.Equal) {
		t.Errorf("JBRestarts = %v, want %v", got, want)
	}
}

func TestJBDiscards(t *testing.T) {
	const other = "strm0x7f5710099bb8"
	start := line("12:00:01.234", strm, '!', 0, "Resetting jitter buffer in stream playback start")
	summary := func(sender string, discard int) string {
		return line("12:00:21.001", sender, ' ', 1, "JB summary:") +
			"  size=44/eff=44 prefetch=16 level=10\n  delay (min/max/avg/dev)=380/500/453/25 ms\n" +
			"  burst (min/max/avg/dev)=2/14/3/2 frames\n" + fmt.Sprintf("  lost=38 discard=%d empty=31\n", discard)
	}
	for _, tc := range []struct {
		name, log string
		want      int
	}{
		{"its summary", start + summary(strm, 6), 6},
		{"after another stream's", start + summary(other, 9) + summary(strm, 6), 6},
		{"a later stream at its address", start + summary(strm, 6) + summary(strm, 9), 6},
		{"only another stream's", start + summary(other, 9), 0},
		{"before its playback start", summary(strm, 6) + start, 0},
		{"no playback start", summary(strm, 6), 0},
		{"no summary", start, 0},
	} {
		if got := pjlog.JBDiscards(parse(t, tc.log)); got != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestFrameLost(t *testing.T) {
	lines := parse(t, line("12:00:02.000", strm, ' ', 0, "Jitter buffer empty (prefetch=0), plc invoked")+
		line("12:00:03.000", strm, ' ', 0, "Frame lost, recovered!")+
		line("12:00:04.000", strm, ' ', 0, "Frame lost!"))
	if got := pjlog.FrameLost(lines); got.Text != "Frame lost, recovered!" || !got.At.Equal(utc("2026-12-05T12:00:03Z")) {
		t.Errorf("FrameLost = %+v, want the line at 12:00:03", got)
	}
	if got := pjlog.FrameLost(lines[:1]); got != (pjlog.Line{}) {
		t.Errorf("FrameLost of an empty buffer alone = %+v, want none", got)
	}
}

func TestSendErrors(t *testing.T) {
	// A call to an address it cannot reach, whose dump names no peer as
	// no RTP came.
	stdout := line("12:00:01.000", strm, '!', 0, "Error sending RTP: Network is unreachable (PJ_STATUS_FROM_OS(101)) [status=120101]") +
		line("12:00:01.500", strm, ' ', 0, "Error sending RTP/DTMF end packet: Network is unreachable") +
		line("12:00:02.020", strm, ' ', 0, "Error sending RTP: Network is unreachable (PJ_STATUS_FROM_OS(101)) [status=120101]") +
		line("12:00:21.000", "pjsua_media.c", ' ', 7, "  [CONFIRMED] To: <sip:ua-b@10.77.10.22>") +
		"    #0 audio PCMU @8kHz, sendrecv, peer=-\n"
	lines := parse(t, stdout)
	got, err := pjlog.SendErrors(lines)
	want := []time.Time{utc("2026-12-05T12:00:01Z"), utc("2026-12-05T12:00:02.020Z")}
	if err != nil || !slices.EqualFunc(got, want, time.Time.Equal) {
		t.Errorf("SendErrors = %v, %v, want %v", got, err, want)
	}

	two := parse(t, stdout+line("12:00:22.000", "strm0x7f5710099990", ' ', 0, "Error sending RTP: Network is unreachable"))
	if got, err := pjlog.SendErrors(two); err == nil {
		t.Errorf("two streams: got %v, want an error", got)
	}
	if got, err := pjlog.SendErrors(lines[3:]); err != nil || len(got) != 0 {
		t.Errorf("no errors: got %v, %v", got, err)
	}
}

func TestTicks(t *testing.T) {
	const other = "strm0x7f5710099990"
	lines := parse(t, line("12:00:01.200", strm, ' ', 0, "Jitter buffer empty (prefetch=0), plc invoked")+
		line("12:00:01.234", strm, '!', 0, "Resetting jitter buffer in stream playback start")+
		line("12:00:01.234", strm, ' ', 0, "Jitter buffer reset")+
		line("12:00:01.254", strm, '!', 0, "Starting talksprut..")+
		line("12:00:01.260", strm, '!', 0, "RTP status: badpt=0, badssrc=0, dup=0, outorder=0, probation=-1, restart=0")+
		line("12:00:01.274", other, '!', 0, "Jitter buffer empty (prefetch=0), plc invoked")+
		line("12:00:02.034", strm, '!', 0, "Jitter buffer empty (prefetch=0), plc invoked")+
		line("12:00:02.054", strm, ' ', 0, "Jitter buffer is bufferring (prefetch=0)")+
		line("12:00:02.634", strm, ' ', 0, "Jitter buffer starts returning normal frames (after 30 empty/lost)")+
		line("12:00:03.014", strm, ' ', 0, "Frame lost, recovered!"))
	var got []string
	for _, l := range pjlog.Ticks(lines) {
		got = append(got, l.At.Format("05.000"))
	}
	// From the playback start on, the stream's get_frame lines only.
	if want := []string{"01.234", "02.034", "02.054", "02.634", "03.014"}; !slices.Equal(got, want) {
		t.Errorf("Ticks at %v, want %v", got, want)
	}
}

func TestTicksNoPlayback(t *testing.T) {
	lines := parse(t, line("12:00:02.034", strm, '!', 0, "Jitter buffer empty (prefetch=0), plc invoked"))
	if got := pjlog.Ticks(lines); len(got) != 0 {
		t.Errorf("Ticks = %v, want none before a playback start", got)
	}
}

func TestSIPMessages(t *testing.T) {
	lines := parse(t, line("12:00:01.525", "pjsua_core.c", ' ', 1, "RX 52 bytes Request msg ACK/cseq=7 (rdata0x1) from UDP 10.77.10.5:5060:")+
		"ACK sip:ua-b@10.77.10.22:5060 SIP/2.0\r\nCSeq: 7 ACK\r\n\r\n\n--end msg--\n"+
		line("12:00:01.526", "pjsua_core.c", ' ', 6, "TX 27 bytes Response msg 200/BYE/cseq=8 (tdta0x2) to UDP 10.77.10.5:5060:")+
		"SIP/2.0 200 OK\r\nCSeq: 8 BYE\r\n\n--end msg--\n"+
		line("12:00:01.527", "pjsua_core.c", ' ', 0, "TX 3 bytes cut short")+
		"no end\n"+
		line("12:00:01.528", "sip_endpoint.c", ' ', 0, "RX 3 bytes not from the logger:")+
		"x\n--end msg--\n")
	got := pjlog.SIPMessages(lines)
	want := []pjlog.SIP{
		{At: utc("2026-12-05T12:00:01.525Z"), Text: "ACK sip:ua-b@10.77.10.22:5060 SIP/2.0\nCSeq: 7 ACK\n\n"},
		{At: utc("2026-12-05T12:00:01.526Z"), Sent: true, Text: "SIP/2.0 200 OK\nCSeq: 8 BYE\n"},
	}
	if !slices.EqualFunc(got, want, func(a, b pjlog.SIP) bool { return a.At.Equal(b.At) && a.Sent == b.Sent && a.Text == b.Text }) {
		t.Errorf("SIPMessages = %+v, want %+v", got, want)
	}
}
