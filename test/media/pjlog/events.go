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
	"fmt"
	"net/netip"
	"regexp"
	"slices"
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

// JBEvents returns the times of the level 5 lines in which a stream plays
// an empty jitter buffer or conceals a lost frame (stream.c L417 to L419,
// L459 to L463, L823 to L826).
func JBEvents(lines []Line) []time.Time {
	var out []time.Time
	for _, l := range lines {
		if strings.HasPrefix(l.Text, "Jitter buffer empty") || strings.HasPrefix(l.Text, "Frame lost") {
			out = append(out, l.At)
		}
	}
	return out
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

var peerRE = regexp.MustCompile(`, peer=(\S+)$`)

// SendErrors returns the times of the "Error sending RTP" lines of the
// stream that sent to remote (stream.c L1327 to L1335). Those lines name
// the stream only by its address in memory, so stdout must hold the call
// dump pjsua writes at the end of the call, with remote as the audio peer,
// and all the lines must come from one stream.
func SendErrors(stdout []Line, remote netip.AddrPort) ([]time.Time, error) {
	peer := false
	for _, l := range stdout {
		for s := range strings.SplitSeq(l.Text, "\n") {
			if m := peerRE.FindStringSubmatch(s); m != nil && m[1] == remote.String() {
				peer = true
			}
		}
	}
	if !peer {
		return nil, fmt.Errorf("no call dump with peer %v", remote)
	}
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
