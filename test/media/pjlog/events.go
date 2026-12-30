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

package pjlog

import (
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// playbackStart is what a stream logs when the bridge first takes a frame
// from it (stream.c L342 to L343).
const playbackStart = "Resetting jitter buffer in stream playback start"

// W0 returns the time of WAV sample 0: 20 ms after the first playbackStart.
func W0(lines []Line) (time.Time, bool) {
	for _, l := range lines {
		if l.Text == playbackStart {
			return l.At.Add(20 * time.Millisecond), true
		}
	}
	return time.Time{}, false
}

// Disconnect returns the time of the last line in which the bridge stops a
// port transmitting to the port named recFile (conf_thread.c L2059 to
// L2060).
func Disconnect(lines []Line, recFile string) (time.Time, bool) {
	re := regexp.MustCompile(`^Port \d+ \(.*\) stop transmitting to port \d+ \(` + regexp.QuoteMeta(recFile) + `\)$`)
	var at time.Time
	ok := false
	for _, l := range lines {
		if re.MatchString(l.Text) {
			at, ok = l.At, true
		}
	}
	return at, ok
}

// Destroy returns the time of the last line in which pjsua destroys the
// stream W0 reads (stream.c L2628).
func Destroy(lines []Line) (time.Time, bool) {
	start := slices.IndexFunc(lines, func(l Line) bool { return l.Text == playbackStart })
	if start < 0 {
		return time.Time{}, false
	}
	for _, l := range slices.Backward(lines[start:]) {
		if l.Sender == lines[start].Sender && l.Text == "Stream destroying" {
			return l.At, true
		}
	}
	return time.Time{}, false
}

// JBEvents returns the times of the level 5 lines in which a stream plays
// an empty jitter buffer, conceals a lost frame, or prefetches again after
// it played normal frames since its playback start (stream.c L417 to L419,
// L459 to L463, L497 to L498, L823 to L826). The prefetch that opens
// playback is not an event.
func JBEvents(lines []Line) []time.Time {
	var out []time.Time
	played := map[string]bool{}
	for _, l := range lines {
		switch {
		case l.Text == playbackStart:
			played[l.Sender] = false
		case strings.HasPrefix(l.Text, "Jitter buffer starts returning normal frames"):
			played[l.Sender] = true
		case strings.HasPrefix(l.Text, "Jitter buffer empty"), strings.HasPrefix(l.Text, "Frame lost"),
			played[l.Sender] && strings.HasPrefix(l.Text, "Jitter buffer is bufferring"):
			out = append(out, l.At)
		}
	}
	return out
}

// JBRestarts returns the times at which a stream reset its jitter buffer
// for a restarted RTP session: the buffer's own reset line (jbuf.c L761)
// and then the stream's (stream.c L1648 to L1651), both from the stream.
// Other resets, as at playback start, log only the buffer's line.
func JBRestarts(lines []Line) []time.Time {
	const reset = "Jitter buffer reset"
	var out []time.Time
	// The stream's last line not yet paired with a reset.
	last := map[string]string{}
	for _, l := range lines {
		switch {
		case l.Text == reset && last[l.Sender] == reset:
			out = append(out, l.At)
			last[l.Sender] = ""
		case l.Text == reset && last[l.Sender] == playbackStart:
			last[l.Sender] = ""
		default:
			last[l.Sender] = l.Text
		}
	}
	return out
}

// jbDiscard is the discard count of a jitter buffer's summary (jbuf.c L769 to L782).
var jbDiscard = regexp.MustCompile(`^JB summary:\n(?:.*\n)*  lost=\d+ discard=(\d+) empty=\d+$`)

// JBDiscards returns how many 10 ms frames the jitter buffer of the stream
// W0 reads discarded, by its first summary, or 0 without one.
func JBDiscards(lines []Line) int {
	start := slices.IndexFunc(lines, func(l Line) bool { return l.Text == playbackStart })
	if start < 0 {
		return 0
	}
	for _, l := range lines[start:] {
		if m := jbDiscard.FindStringSubmatch(l.Text); m != nil && l.Sender == lines[start].Sender {
			n, _ := strconv.Atoi(m[1])
			return n
		}
	}
	return 0
}

// FrameLost returns the first line in which a stream conceals a lost
// frame, or a zero Line.
func FrameLost(lines []Line) Line {
	for _, l := range lines {
		if strings.HasPrefix(l.Text, "Frame lost") {
			return l
		}
	}
	return Line{}
}

// getFrameLines start the lines a stream logs from its get_frame, which the
// bridge calls once a tick (stream.c L342 to L343, L418, L460 to L462, L497
// to L498, L581 to L584).
var getFrameLines = []string{playbackStart, "Frame lost", "Jitter buffer empty",
	"Jitter buffer is bufferring", "Jitter buffer starts returning normal frames"}

// Ticks returns the lines the first stream to start playback logged from
// its get_frame, from that start on: each has the time of a bridge tick.
func Ticks(lines []Line) []Line {
	var out []Line
	for _, l := range lines {
		if len(out) == 0 && l.Text != playbackStart || len(out) > 0 && l.Sender != out[0].Sender {
			continue
		}
		if slices.ContainsFunc(getFrameLines, func(p string) bool { return strings.HasPrefix(l.Text, p) }) {
			out = append(out, l)
		}
	}
	return out
}

// SIP is a SIP message pjsua logged (pjsua_core.c L495 to L507, L524 to
// L536): one it sends before it sends it, one it receives after.
type SIP struct {
	At   time.Time
	Sent bool
	// Text is the message, with "\n" where the datagram has "\r\n".
	Text string
}

// SIPMessages returns the SIP messages in lines.
func SIPMessages(lines []Line) []SIP {
	var out []SIP
	for _, l := range lines {
		head, msg, ok := strings.Cut(l.Text, "\n")
		msg, end := strings.CutSuffix(msg, "\n--end msg--")
		dir, _, _ := strings.Cut(head, " ")
		if l.Sender != "pjsua_core.c" || !ok || !end || dir != "TX" && dir != "RX" {
			continue
		}
		out = append(out, SIP{At: l.At, Sent: dir == "TX", Text: msg})
	}
	return out
}

// SendErrors returns the times of the "Error sending RTP" lines of
// stdout (stream.c L1327 to L1335), which must all come from one stream:
// the call's. The SDP says where that stream sends; the call dump cannot,
// as its peer is where RTP came from, "-" when none did (pjsua_dump.c
// L289 to L300).
func SendErrors(stdout []Line) ([]time.Time, error) {
	var (
		out    []time.Time
		stream string
	)
	for _, l := range stdout {
		if l.Text != "Error sending RTP" && !strings.HasPrefix(l.Text, "Error sending RTP: ") {
			continue
		}
		if stream != "" && l.Sender != stream {
			return nil, errors.New("send errors from streams " + stream + " and " + l.Sender)
		}
		stream = l.Sender
		out = append(out, l.At)
	}
	return out, nil
}
