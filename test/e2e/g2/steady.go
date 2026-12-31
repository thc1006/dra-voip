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

package g2

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/pjlog"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// around is how much of a call must lie on each side of its relay's
// drain, in the recordings and in the counts.
const around = 5 * time.Second

// maxQuiet is 300 ms of frames, the gap G0's oracle allows at most.
const maxQuiet = 15

// minRate is the packets a second of a call's two RTP streams, 50 each,
// less a quarter: a lost direction halves it.
const minRate = 75

// Steady returns an error unless each UA of call c, laid out in dir as
// Heard reads it, recorded the other's tone in every whole second but the
// first and the last, with no silence of more than 300 ms there, and the
// drain at d came at least around after the recording's start and before
// its end.
func Steady(dir string, t topology.Topology, c g0a.Call, d time.Time) error {
	return errors.Join(SteadyBy(dir, t, c.Caller, c.Callee, d, time.Time{}), SteadyBy(dir, t, c.Callee, c.Caller, d, time.Time{}))
}

// SteadyBy is Steady for the recording of ua alone, in a call with peer.
// With until it leaves out what came later, and need not go on after d.
func SteadyBy(dir string, t topology.Topology, ua, peer string, d, until time.Time) error {
	if err := steady(filepath.Join(dir, ua, "out"), t, peer, d, until); err != nil {
		return fmt.Errorf("%s does not hear %s throughout: %w", ua, peer, err)
	}
	return nil
}

// SteadyBetween is SteadyBy for what ua recorded from from to until alone.
func SteadyBetween(dir string, t topology.Topology, ua, peer string, from, until time.Time) error {
	r, err := readTrack(filepath.Join(dir, ua, "out"), t, peer, until)
	if err == nil {
		start := max(0, from.Sub(r.w0))
		a := min(len(r.s), samples(start, r.rate))
		b := min(len(r.s), max(a, samples(until.Sub(r.w0), r.rate)))
		err = unbroken(r.s[a:b], r.rate, r.hz, r.w0.Add(start))
	}
	if err != nil {
		return fmt.Errorf("%s does not hear %s throughout: %w", ua, peer, err)
	}
	return nil
}

// ErrNoStart is a pjsua log without the start of the playback, which gives
// the recording its time.
var ErrNoStart = errors.New("pjsua.log has no playback start")

// steadyUntil returns an error unless each UA of call c, laid out in dir as
// Heard reads it, recorded the other's tone as Steady asks in every whole
// second back from end but the earliest, its recording and its log go on
// past end, and the drain at d, before end, came at least around after the
// recording's start.
func steadyUntil(dir string, t topology.Topology, c g0a.Call, d, end time.Time) error {
	var errs []error
	for _, p := range [][2]string{{c.Caller, c.Callee}, {c.Callee, c.Caller}} {
		if err := trackUntil(filepath.Join(dir, p[0], "out"), t, p[1], d, end); err != nil {
			errs = append(errs, fmt.Errorf("%s does not hear %s until %s: %w", p[0], p[1], end.Format(time.TimeOnly), err))
		}
	}
	return errors.Join(errs...)
}

func trackUntil(out string, t topology.Topology, peer string, d, end time.Time) error {
	r, err := readTrack(out, t, peer, end)
	if err != nil {
		return err
	}
	switch last := r.w0.Add(time.Duration(len(r.s)) * time.Second / time.Duration(max(r.rate, 1))); {
	case d.Sub(r.w0) < around:
		return fmt.Errorf("the recording starts at %s, not %v before the drain at %s", r.w0.Format(time.TimeOnly), around, d.Format(time.TimeOnly))
	case r.logEnd.Before(end):
		return fmt.Errorf("pjsua.log ends at %s", r.logEnd.Format(time.TimeOnly))
	case last.Before(end):
		return fmt.Errorf("the recording ends at %s", last.Format(time.TimeOnly))
	}
	// The seconds count back from end. unbroken leaves out the last one it
	// gets, so a silent one ends s.
	part := end.Sub(r.w0) % time.Second
	from, to := samples(part, r.rate), samples(end.Sub(r.w0), r.rate)
	s := append(slices.Clip(r.s[from:to]), make([]int16, r.rate)...)
	return unbroken(s, r.rate, r.hz, r.w0.Add(part))
}

// samples is how many samples at rate d has.
func samples(d time.Duration, rate int) int {
	return int(d * time.Duration(rate) / time.Second)
}

// track is a UA's recording of its peer's tone hz, from w0, and the time of
// the last line of its log.
type track struct {
	w0, logEnd time.Time
	rate       int
	s          []int16
	hz         float64
}

// end is the end of the last whole second of r.
func (r track) end() time.Time {
	return r.w0.Add(time.Duration(len(r.s)/max(r.rate, 1)) * time.Second)
}

// readTrack reads the recording of peer in out, of a log written around ref.
func readTrack(out string, t topology.Topology, peer string, ref time.Time) (track, error) {
	p, err := t.UA(peer)
	w0, end, lerr := playback(out, ref)
	info, s, rerr := wav.Read(filepath.Join(out, filepath.Base(g0a.RecFile)))
	if err := errors.Join(err, lerr, rerr); err != nil {
		return track{}, err
	}
	return track{w0: w0, logEnd: end, rate: int(info.SampleRate), s: s, hz: tone.Frequencies[p.Tone]}, nil
}

// playback returns when the recording in out starts and when its log, of a
// call around ref, ends.
func playback(out string, ref time.Time) (w0, end time.Time, err error) {
	log, err := os.ReadFile(filepath.Join(out, "pjsua.log"))
	if err != nil {
		return w0, end, err
	}
	lines, err := pjlog.Parse(bytes.NewReader(log), ref.UTC())
	if err != nil {
		return w0, end, err
	}
	w0, ok := pjlog.W0(lines)
	if !ok {
		return w0, end, ErrNoStart
	}
	return w0, lines[len(lines)-1].At, nil
}

func steady(out string, t topology.Topology, peer string, d, until time.Time) error {
	r, err := readTrack(out, t, peer, d)
	if err != nil {
		return err
	}
	d = d.UTC()
	n := len(r.s) / max(r.rate, 1)
	if !until.IsZero() {
		n = max(0, min(n, int(until.Sub(r.w0)/time.Second)))
	} else if end := r.end(); d.Sub(r.w0) < around || end.Sub(d) < around {
		return fmt.Errorf("the drain at %s is not %v inside the recording from %s to %s",
			d.Format(time.TimeOnly), around, r.w0.Format(time.TimeOnly), end.Format(time.TimeOnly))
	}
	return unbroken(r.s[:n*r.rate], r.rate, r.hz, r.w0)
}

// Throughout judges the recordings of call c, laid out in dir as Heard reads
// it: heard, whether each UA recorded the other's tone in every whole second
// as Steady wants it, and own, whether echoed finds no tone of its own. A
// recording that cannot be read or lacks more than recordSlack of the call
// voids both. The times in the reasons count from the recording's start.
func Throughout(dir string, t topology.Topology, c g0a.Call) (heard, own g1.Observation) {
	_, heard, own = throughout(dir, t, c)
	return heard, own
}

// throughout is Throughout with the gaps that heard fails for, by UA.
func throughout(dir string, t topology.Topology, c g0a.Call) (gaps map[string][]gap, heard, own g1.Observation) {
	// A shorter recording has no second between its first and its last.
	const judged = 3 * time.Second
	gaps = map[string][]gap{}
	var unheard, echoes, voids []string
	for _, p := range [][2]string{{c.Caller, c.Callee}, {c.Callee, c.Caller}} {
		ua, err := t.UA(p[0])
		peer, perr := t.UA(p[1])
		info, s, rerr := wav.Read(filepath.Join(dir, p[0], "out", filepath.Base(g0a.RecFile)))
		if rerr == nil {
			rerr = wav.CheckPJMedia(info)
		}
		if err = cmp.Or(err, perr, rerr); err != nil {
			voids = append(voids, fmt.Sprintf("the recording of %s: %s", p[0], g0a.MaskText(dir, err.Error())))
			continue
		}
		rate, hz := int(info.SampleRate), tone.Frequencies[peer.Tone]
		d := time.Duration(len(s)) * time.Second / time.Duration(rate)
		if d < c.Duration-recordSlack {
			voids = append(voids, fmt.Sprintf("%s recorded %v of a %v call", p[0], d, c.Duration))
		}
		if d < judged {
			continue
		}
		found := gapsIn(s, rate, hz, time.Time{})
		if err := g0a.CheckToneFloor(s, hz, g0a.ToneAmplitude); err != nil {
			found = append(found, gap{d/2 - time.Second/2, d/2 + time.Second/2, err.Error()})
		}
		gaps[p[0]] = joined(found)
		for _, g := range gaps[p[0]] {
			unheard = append(unheard, fmt.Sprintf("%s does not hear %s throughout: %s", p[0], p[1], g.why))
		}
		if err := echoed(s, rate, hz, tone.Frequencies[ua.Tone]); err != nil {
			echoes = append(echoes, fmt.Sprintf("%s hears itself: %v", p[0], err))
		}
	}
	return gaps, g1.NewObservation("m15-heard-throughout", unheard, voids), g1.NewObservation("m15-own-tone", echoes, voids)
}

// echoed returns an error if the recorder's own tone is over a hundredth of
// the peer's in three whole seconds of s in a row, or over a tenth in one,
// but for the first and the last. A frame that the jitter buffer conceals
// can take it over a hundredth, and touches two seconds at most.
func echoed(s []int16, rate int, peer, own float64) error {
	run := 0
	for i := 1; i < len(s)/rate-1; i++ {
		leak := g0a.Leak(s[i*rate:(i+1)*rate], peer, own)
		if run++; leak <= 0.01 {
			run = 0
		}
		if run == 3 || leak > 0.1 {
			return fmt.Errorf("second %d of the recording: its own %g Hz is at %.3g of %g Hz, second %d in a row over 0.01", i, own, leak, peer, run)
		}
	}
	return nil
}

// unbroken returns an error unless s, a recording at rate that started at
// w0, has the tone hz in every whole second but the first and the last,
// with no silence of more than maxQuiet frames there.
func unbroken(s []int16, rate int, hz float64, w0 time.Time) error {
	if gs := gapsIn(s, rate, hz, w0); len(gs) > 0 {
		return errors.New(gs[0].why)
	}
	return nil
}

// gap is a part of a recording, by the time from its start, that lacks the
// peer's tone.
type gap struct {
	from, to time.Duration
	why      string
}

// joined are gs in order, with those that overlap or touch as one.
func joined(gs []gap) []gap {
	var out []gap
	for _, g := range slices.SortedStableFunc(slices.Values(gs), func(a, b gap) int { return cmp.Compare(a.from, b.from) }) {
		if n := len(out); n > 0 && g.from <= out[n-1].to {
			out[n-1].to = max(out[n-1].to, g.to)
			continue
		}
		out = append(out, g)
	}
	return out
}

// gapsIn returns the seconds of s that lack the tone, as unbroken wants
// it, and then the silences.
func gapsIn(s []int16, rate int, hz float64, w0 time.Time) []gap {
	var gs []gap
	n := len(s) / max(rate, 1)
	// G0a's CheckTone floor alone: its bound on the own tone fails on a
	// frame the jitter buffer conceals, which is no gap.
	floor := float64(g0a.ToneAmplitude) * float64(rate) / 2 / 10
	x, meter := make([]float64, rate), tone.NewMeter(rate, hz, float64(rate), tone.Rect)
	for i := 1; i < n-1; i++ {
		for k, v := range s[i*rate : (i+1)*rate] {
			x[k] = float64(v)
		}
		if m := meter.Magnitude(x); !(m >= floor) {
			at := time.Duration(i) * time.Second
			gs = append(gs, gap{at, at + time.Second, fmt.Sprintf("second %d of the recording, %s: %g Hz magnitude %.3g, under %.3g",
				i, w0.Add(at).Format(time.TimeOnly), hz, m, floor)})
		}
	}
	// A silence across two seconds can pass both: no more than maxQuiet
	// frames of 20 ms under a quarter of the tone's RMS.
	const length = 20 * time.Millisecond
	frame, quiet, run := rate/50, float64(g0a.ToneAmplitude)/math.Sqrt2/4, 0
	for k := rate; k+frame <= (n-1)*rate; k += frame {
		var sum float64
		for _, v := range s[k : k+frame] {
			sum += float64(v) * float64(v)
		}
		if run = run + 1; math.Sqrt(sum/float64(frame)) >= quiet {
			run = 0
		}
		to := time.Duration(k/frame+1) * length
		switch from := to - time.Duration(run)*length; {
		case run == maxQuiet+1:
			gs = append(gs, gap{from, to, fmt.Sprintf("more than %d frames of 20 ms under a quarter of the tone from %s", maxQuiet, w0.Add(from).Format("15:04:05.000"))})
		case run > maxQuiet:
			gs[len(gs)-1].to = to
		}
	}
	return gs
}

// Count is a reading of a block's media counter: the packets to its
// media ports by At.
type Count struct {
	At      time.Time
	Packets int64
}

// ReadCounts reads b's lines of a time in ns, the word packets and a
// count of packets. It leaves out, and names in its error, a line that it
// cannot read.
func ReadCounts(b []byte) ([]Count, error) {
	var cs []Count
	var errs []error
	sc := bufio.NewScanner(bytes.NewReader(b))
	for i := 1; sc.Scan(); i++ {
		var ns, n int64
		if _, err := fmt.Sscanf(sc.Text(), "%d packets %d", &ns, &n); err != nil {
			errs = append(errs, fmt.Errorf("count %d: %q: %w", i, sc.Text(), err))
			continue
		}
		cs = append(cs, Count{time.Unix(0, ns).UTC(), n})
	}
	return cs, errors.Join(append(errs, sc.Err())...)
}

// Counted returns an error unless counts rose by minRate a second or
// more between each two from around before the drain at d to twice
// around after it.
func Counted(counts []Count, d time.Time) error {
	return CountedIn(counts, d.Add(-around), d.Add(2*around))
}

// CountedIn returns an error unless counts rose by minRate a second or
// more between each two from from to to, and counts start by from and
// end no earlier than to.
func CountedIn(counts []Count, from, to time.Time) error {
	var before, after bool
	for i, c := range counts {
		if p := counts[max(i-1, 0)]; i > 0 && c.At.After(from) && p.At.Before(to) {
			if r := float64(c.Packets-p.Packets) / c.At.Sub(p.At).Seconds(); r < minRate {
				return fmt.Errorf("%.0f packets a second from %s to %s, want %d or more",
					r, p.At.Format(time.TimeOnly), c.At.Format(time.TimeOnly), minRate)
			}
		}
		before, after = before || !c.At.After(from), after || !c.At.Before(to)
	}
	if !before || !after {
		return fmt.Errorf("no counts from %s to %s", from.Format(time.TimeOnly), to.Format(time.TimeOnly))
	}
	return nil
}

// Settled returns the time of the first of counts with the last count:
// the last packet came no later.
func Settled(counts []Count) time.Time {
	i := len(counts) - 1
	for i > 0 && counts[i-1].Packets == counts[i].Packets {
		i--
	}
	if i < 0 {
		return time.Time{}
	}
	return counts[i].At
}
