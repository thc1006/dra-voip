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

package g0a

import (
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/anchors"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/pjlog"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// at is s seconds after 03:39 on the day of a T2 run.
func at(s string) time.Time {
	sec, err := strconv.ParseFloat(s, 64)
	if err != nil {
		panic(err)
	}
	return time.Date(2026, 12, 9, 3, 39, 0, 0, time.UTC).Add(time.Duration(math.Round(sec*1e6)) * time.Microsecond)
}

func TestLogClock(t *testing.T) {
	b, k := netip.MustParseAddrPort("10.77.10.22:5060"), netip.MustParseAddrPort("10.77.10.5:5060")
	other := netip.MustParseAddrPort("10.77.10.23:5060")
	msgs := []pjlog.SIP{
		{At: at("57.526"), Sent: true, Text: "SIP/2.0 200 OK\nCSeq: 1 INVITE\n\n"},
		{At: at("57.531"), Text: "ACK sip:ua-b SIP/2.0\nCSeq: 1 ACK\n\n"},
		// Captured twice: it does not count.
		{At: at("57.600"), Sent: true, Text: "SIP/2.0 200 OK\nCSeq: 2 BYE\n\n"},
		// Captured only to another UA.
		{At: at("57.700"), Text: "BYE sip:ua-b SIP/2.0\nCSeq: 2 BYE\n\n"},
	}
	udps := []capture.UDP{
		{At: at("57.526293"), Src: b, Dst: k, Payload: []byte("SIP/2.0 200 OK\r\nCSeq: 1 INVITE\r\n\r\n")},
		{At: at("57.531558"), Src: k, Dst: b, Payload: []byte("ACK sip:ua-b SIP/2.0\r\nCSeq: 1 ACK\r\n\r\n")},
		{At: at("57.500000"), Src: b, Dst: k, Payload: []byte("SIP/2.0 200 OK\r\nCSeq: 2 BYE\r\n\r\n")},
		{At: at("57.700000"), Src: b, Dst: k, Payload: []byte("SIP/2.0 200 OK\r\nCSeq: 2 BYE\r\n\r\n")},
		{At: at("57.650000"), Src: k, Dst: other, Payload: []byte("BYE sip:ua-b SIP/2.0\r\nCSeq: 2 BYE\r\n\r\n")},
	}
	lo, hi, err := logClock(msgs, udps, b)
	if err != nil || lo != -293*time.Microsecond || hi != 442*time.Microsecond {
		t.Errorf("logClock = %v, %v, %v, want -293us, 442us", lo, hi, err)
	}
	if _, _, err := logClock(msgs[:1], udps, b); err == nil {
		t.Error("logClock with no received message: no error")
	}
}

// ticks are ua-b's get_frame lines in a T2 run: the playback start, the
// buffer emptied by the pause and refilled, three frames lost and the
// buffer emptied by the stop.
func ticks(empty string) []pjlog.Line {
	var out []pjlog.Line
	for _, l := range []struct{ at, text string }{
		{"57.566", "Resetting jitter buffer in stream playback start"},
		{"64.166", "Jitter buffer empty (prefetch=0), plc invoked"},
		{"64.785", "Jitter buffer starts returning normal frames (after 31 empty/lost)"},
		{"65.746", "Frame lost, recovered!"},
		{"65.925", "Frame lost, recovered!"},
		{"65.946", "Jitter buffer starts returning normal frames (after 1 empty/lost)"},
		{"66.126", "Frame lost, recovered!"},
		{empty, "Jitter buffer empty (prefetch=0), plc invoked"},
	} {
		out = append(out, pjlog.Line{At: at(l.at), Sender: "strm0x7f54a8023bb8", Text: l.text})
	}
	return out
}

func TestJBBounds(t *testing.T) {
	for _, tc := range []struct {
		name, empty            string
		arrival                string
		lateness, lower, upper float64
	}{
		// The phases are 0 and 19 ms: the 19 is a cut ms, so 0 is 1 ms late.
		{"on time", "66.166", "65.7005", 2, 443.5, 466.5},
		{"7 ms late", "66.173", "65.7005", 9, 443.5, 473.5},
	} {
		d := runjson.JBDelay{Arrival: new(at(tc.arrival))}
		err := jbBounds(&d, ticks(tc.empty))
		if err != nil || !d.Empty.Equal(at(tc.empty)) || *d.LatenessMs != tc.lateness || *d.LowerMs != tc.lower || *d.UpperMs != tc.upper {
			t.Errorf("%s: jbBounds = %v, empty %v, lateness %v, [%v, %v]; want %s, %v, [%v, %v]", tc.name, err, d.Empty,
				*d.LatenessMs, *d.LowerMs, *d.UpperMs, tc.empty, tc.lateness, tc.lower, tc.upper)
		}
	}
}

func TestJBBoundsRefused(t *testing.T) {
	for _, tc := range []struct{ name, empty, arrival string }{
		{"no empty after the arrival", "66.166", "66.200"},
		{"spread over half a tick", "66.176", "65.7005"},
	} {
		d := runjson.JBDelay{Arrival: new(at(tc.arrival))}
		if err := jbBounds(&d, ticks(tc.empty)); err == nil || d.LowerMs != nil {
			t.Errorf("%s: jbBounds = %v, lower %v; want an error and no bound", tc.name, err, d.LowerMs)
		}
	}
}

func TestDecide(t *testing.T) {
	for _, tc := range []struct {
		lower, upper float64
		want         runjson.JBOutcome
	}{
		{443.5, 466.5, "pass"},
		{400, 423, "pass"},
		{380, 399.9, "fail"},
		{390, 400, "undetermined"},
		// Anchor bounds 280 ms wide, as a paused run had them.
		{355, 635, "undetermined"},
	} {
		d := runjson.JBDelay{LowerMs: &tc.lower, UpperMs: &tc.upper}
		if decide(&d); d.Outcome != tc.want || d.Reason == "" {
			t.Errorf("decide [%v, %v] = %q, %q, want %q", tc.lower, tc.upper, d.Outcome, d.Reason, tc.want)
		}
	}
}

func TestCrossCheck(t *testing.T) {
	for _, tc := range []struct {
		name            string
		least, most     int64 // frames
		want            runjson.JBOutcome
		leastMs, mostMs float64
	}{
		{"inside", 3000, 5240, "pass", 375, 655},
		{"at the least", 3548, 5240, "pass", 443.5, 655},
		{"below the least", 3560, 5800, "invalid", 445, 725},
		{"above the most", 1000, 3540, "invalid", 125, 442.5},
	} {
		d := runjson.JBDelay{LowerMs: new(443.5), UpperMs: new(466.5)}
		decide(&d)
		crossCheck(&d, judge.Delay{Least: tc.least, Most: tc.most})
		if d.Outcome != tc.want || *d.AnchorLeastMs != tc.leastMs || *d.AnchorMostMs != tc.mostMs {
			t.Errorf("%s: crossCheck = %q, [%v, %v] (%s), want %q, [%v, %v]", tc.name, d.Outcome, *d.AnchorLeastMs, *d.AnchorMostMs,
				d.Reason, tc.want, tc.leastMs, tc.mostMs)
		}
	}
}

// TestLastPlaced skips the packets the jitter buffer discarded at the end,
// as ua-b's did on docker with up to the last two packets of 400, but no
// packet before from.
func TestLastPlaced(t *testing.T) {
	frames := func(lo ...int64) []align.Placed {
		var ps []align.Placed
		for i, l := range lo {
			ps = append(ps, align.Placed{Pkt: i / 2, Frame: i % 2, Lo: l})
		}
		return ps
	}
	for _, tc := range []struct {
		name   string
		placed []align.Placed
		from   int
		want   int
	}{
		{"all placed", frames(0, 80, 160, 240), 0, 2},
		{"the last discarded", frames(0, 80, 160, -1, -1, -1), 0, 2},
		{"only a second frame after", frames(0, 80, -1, 240), 0, 0},
		{"none placed", frames(-1, -1), 0, -1},
		{"placed at from", frames(0, 80, 160, -1, -1, -1), 1, 2},
		{"placed only before from", frames(0, 80, 160, -1, -1, -1), 2, -1},
	} {
		if got := lastPlaced(tc.placed, tc.from); got != tc.want {
			t.Errorf("%s: lastPlaced(from %d) = %d, want %d", tc.name, tc.from, got, tc.want)
		}
	}
}

func TestMeasureJBDelayRefused(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "capture"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := newPcapFileAt(t, filepath.Join(dir, "capture/bridge.pcap"))
	relay, b := netip.MustParseAddrPort("10.77.10.11:20040"), netip.MustParseAddrPort("10.77.10.22:4000")
	pkt := []byte{0x80, 0, 0x01, 0xf3, 0, 0x01, 0x37, 0xe0, 0, 0, 0x12, 0x34, 0xff, 0xff}
	p.udp(relay, b, pkt)
	stop := p.at.Add(10 * time.Millisecond)
	p.udp(relay, b, pkt)
	stopped := []runjson.Injection{{ID: "stop", Kind: "stop-relay", Observed: true, EMin: &stop}}
	for _, tc := range []struct {
		name       string
		injections []runjson.Injection
		want       string
	}{
		{"no stop", nil, "no observed stop of relay-1"},
		{"a packet after the stop", stopped, "1 packets from relay-1 reached 10.77.10.22:4000 after the stop began"},
	} {
		d := MeasureJBDelay(dir, m01, tc.injections, 0, DefaultTone)
		if d.Outcome != "invalid" || d.Reason != tc.want || d.Arrival != nil || d.LowerMs != nil {
			t.Errorf("%s: MeasureJBDelay = %+v, want invalid, %q and nothing measured", tc.name, d, tc.want)
		}
	}
}

// TestLateTicks keeps a passing lower bound unless the anchors after the
// empty tick show its callback may have run a period or more late, which
// jbBounds would take for a tick on time.
func TestLateTicks(t *testing.T) {
	t0 := at("60.000")
	// Anchors every 240 ms; the empty tick at 66.166 falls between the
	// ones at 66.100 and 66.340. Those from from to to run late.
	anchorsAt := func(late time.Duration, from, to string) anchors.Result {
		var r anchors.Result
		for k := range 40 {
			w := t0.Add(100*time.Millisecond + time.Duration(k)*240*time.Millisecond)
			frames := w.Sub(t0).Nanoseconds() / 125000
			if !w.Before(at(from)) && w.Before(at(to)) {
				w = w.Add(late)
			}
			r.Ordinary = append(r.Ordinary, anchors.Anchor{Index: k + 1, Frames: frames,
				Prev: anchors.Read{Start: w.UnixNano() - 5e6, End: w.UnixNano() - 5e6 + 1e5}, At: anchors.Read{Start: w.UnixNano(), End: w.UnixNano() + 1e5}})
		}
		return r
	}
	for _, tc := range []struct {
		name     string
		late     time.Duration
		from, to string
		want     runjson.JBOutcome
	}{
		{"callbacks on time", 0, "60.000", "99.000", "pass"},
		{"callbacks a period late from the empty tick on", 25 * time.Millisecond, "66.166", "99.000", "undetermined"},
		{"callback a period late at the anchor before the empty tick", 25 * time.Millisecond, "66.100", "66.166", "undetermined"},
		{"callbacks late well before the empty tick", 25 * time.Millisecond, "60.000", "65.000", "pass"},
	} {
		d := runjson.JBDelay{Arrival: new(at("65.7005"))}
		if err := jbBounds(&d, ticks("66.166")); err != nil {
			t.Fatal(err)
		}
		decide(&d)
		lateTicks(&d, anchorsAt(tc.late, tc.from, tc.to), 1_000_000)
		if d.Outcome != tc.want {
			t.Errorf("%s: %q (%s), want %q", tc.name, d.Outcome, d.Reason, tc.want)
		}
	}
}
