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

package x04

import (
	"errors"
	"fmt"
	"math"
	"net/netip"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// minTalk is the least of a UA's sending that is judged, which gives the
// oracle more than its 20 cells.
const minTalk = 3 * time.Second

// AudioPresence judges x04-audio-presence: while call b overlaps call a
// or call c, each UA of the two hears its peer whenever that sends, which
// it does not in a hold.
func AudioPresence(dir, variant string) (g1.Observation, error) {
	e := readEars(dir, variant)
	for _, other := range []string{"a", "c"} {
		if _, ok := e.sides[other]; ok {
			w := overlap(e.sides["b"], e.sides[other])
			e.hear("b", w)
			e.hear(other, w)
		}
	}
	return g1.NewObservation("x04-audio-presence", e.fails, e.voids), nil
}

// CallAudio judges x04-CALL-audio: the UAs of call hear each other as
// long as both send, whether another call is up or not.
func CallAudio(dir, variant, call string) (g1.Observation, error) {
	e := readEars(dir, variant)
	e.hear(call, overlap(e.sides[call], e.sides[call]))
	return g1.NewObservation("x04-"+call+"-audio", e.fails, e.voids), nil
}

// ears are what the UAs of a run's calls heard, with what judges it.
type ears struct {
	dir    string
	calls  map[string]placed
	sides  map[string][2]side
	bridge []capture.UDP
	holes  []string // in bridge or in the calls' blocks
	lost   []string // the holes in bridge alone
	stalls []lab.Window
	unsure bool // of the stalls
	params oracle.Params
	batch  oracle.Batch

	fails, voids []string
}

// readEars reads the calls of a run of variant in dir. What it cannot
// read is in voids, or in holes if only silent needs it.
func readEars(dir, variant string) *ears {
	e := &ears{dir: dir, calls: map[string]placed{}, sides: map[string][2]side{}}
	calls, err := placedCalls(dir, variant)
	if err != nil {
		e.holes = append(e.holes, g0a.MaskText(dir, err.Error()))
	}
	for _, c := range calls {
		e.calls[c.name], e.sides[c.name] = c, readSides(dir, c)
	}
	steps, at, errAt := stepTimes(dir)
	var st capture.Stats
	if e.bridge, st, err = capture.ReadUDP(filepath.Join(dir, "capture", "bridge.pcap")); err != nil {
		e.lost = []string{g0a.MaskText(dir, err.Error())}
	} else {
		e.lost = bridgeHoles(dir, st, steps, at)
	}
	e.holes = append(e.holes, e.lost...)
	var errS error
	// The driver may have stopped in any step, so nothing is known of the
	// time after the last beat.
	e.stalls, errS = Stalls(filepath.Join(dir, "heartbeat.txt"), time.Unix(math.MaxInt32, 0))
	e.unsure = errS != nil
	var errO error
	e.params, e.batch, errO = labOracle()
	if err := errors.Join(errAt, errS, errO); err != nil {
		e.voids = append(e.voids, fmt.Sprintf("the calls' audio is not judged: %v", g0a.MaskText(dir, err.Error())))
	}
	return e
}

// hear judges that in w both UAs of call name hear their peer whenever it
// sends for minTalk without a pause, less an edge on each side. What a UA
// does not hear in a stall of the driver, or when its stalls are unknown,
// says nothing of the relay, and neither does a recording that may lack a
// part. The time outside the stalls is judged on its own. An exit status
// of the call other than 0 is a void beside that.
func (e *ears) hear(name string, w lab.Window) {
	e.voids = append(e.voids, callExit(e.dir, name)...)
	for _, s := range e.sides[name] {
		if len(s.In) == 0 && len(s.Out) > 0 {
			e.silent(e.calls[name], s)
			continue
		}
		if len(s.holes) > 0 {
			e.voids = append(e.voids, s.holes...)
			continue
		}
		judged := false
		for _, talk := range talks(s.Out) {
			in := lab.Window{From: later(talk.From, w.From).Add(resumeEdge), To: earlier(talk.To, w.To).Add(-resumeEdge)}
			if in.To.Sub(in.From) < minTalk {
				continue
			}
			judged = true
			var steady []lab.Window
			if !e.unsure {
				steady = outside(in, e.stalls)
			}
			for _, part := range steady {
				f, v := e.heard(name, s, part)
				e.fails, e.voids = append(e.fails, f...), append(e.voids, v...)
			}
			if len(steady) != 1 || steady[0] != in {
				f, v := e.heard(name, s, in)
				e.voids = slices.Concat(e.voids, f, v)
			}
		}
		if !judged {
			e.voids = append(e.voids, fmt.Sprintf("%s did not send for %v in call %s while both calls were up", s.from, minTalk, name))
		}
	}
}

// heard judges that UA s.to of call name hears its peer in in: its
// recording has the peer's tone, if in is long enough for the oracle, and
// it waits no more than sip.MaxGap for a packet. A longer wait is void
// only when the relay is seen to have sent on time, as the UA then read
// late.
func (e *ears) heard(name string, s side, in lab.Window) (fails, voids []string) {
	when := fmt.Sprintf("in call %s from %s", name, in.From.UTC().Format(time.RFC3339))
	if in.To.Sub(in.From) >= minTalk {
		fails, voids = s.hears(when, in.From, in.To, e.params, e.batch)
	}
	err := sip.ArrivalGap(s.In, in.From, in.To)
	if err == nil {
		return fails, voids
	}
	why := fmt.Sprintf("%s %s: %v", s.to, when, err)
	c := e.calls[name]
	var relayed []sip.Packet
	for _, u := range e.bridge {
		if inMedia(c.block, u.Src) && u.Dst == c.addr(s.to) {
			relayed = append(relayed, sip.Packet{At: u.At})
		}
	}
	if sip.ArrivalGap(relayed, in.From, in.To) == nil {
		return fails, append(voids, why+", but the relay sent on time")
	}
	if len(e.holes) > 0 {
		voids = append(voids, fmt.Sprintf("the bridge capture may lack what the relay sent %s: %q", s.to, e.holes))
	}
	return append(fails, why), voids
}

// outside returns the parts of in that none of stalls, which are in
// order, touches.
func outside(in lab.Window, stalls []lab.Window) (out []lab.Window) {
	for _, s := range stalls {
		if !s.From.Before(in.To) || !s.To.After(in.From) {
			continue
		}
		if s.From.After(in.From) {
			out = append(out, lab.Window{From: in.From, To: s.From})
		}
		in.From = s.To
	}
	if in.From.Before(in.To) {
		out = append(out, in)
	}
	return out
}

// addr is where UA name of c receives the call's media.
func (c placed) addr(name string) netip.AddrPort {
	i := slices.IndexFunc(c.uas[:], func(u topology.UA) bool { return u.Name == name })
	return netip.AddrPortFrom(c.uas[i].IP, c.port)
}

// silent judges UA s.to of c, which recorded no RTP: that fails when the
// bridge capture, without a hole, has none to it either, but some from its
// peer to the relay.
func (e *ears) silent(c placed, s side) {
	to, from := c.addr(s.to), c.addr(s.from)
	sent := slices.ContainsFunc(e.bridge, func(u capture.UDP) bool { return u.Src == from && inMedia(c.block, u.Dst) })
	got := slices.ContainsFunc(e.bridge, func(u capture.UDP) bool { return inMedia(c.block, u.Src) && u.Dst == to })
	if sent && !got && len(e.holes) == 0 {
		e.fails = append(e.fails, fmt.Sprintf("the relay sent %s no RTP in call %s", s.to, c.name))
		return
	}
	e.voids = append(e.voids, fmt.Sprintf("%s recorded no RTP in call %s; the bridge capture has some to it: %t, some from %s: %t, holes: %q", s.to, c.name, got, s.from, sent, e.holes))
}

// overlap is the time in which each UA of both calls was between its
// first and its last packet.
func overlap(x, y [2]side) lab.Window {
	var w lab.Window
	for i, s := range append(x[:], y[:]...) {
		if len(s.Out) == 0 {
			return lab.Window{}
		}
		first, last := s.Out[0].At, s.Out[len(s.Out)-1].At
		if i == 0 {
			w = lab.Window{From: first, To: last}
		}
		w.From, w.To = later(w.From, first), earlier(w.To, last)
	}
	return w
}

// talks are the times in which out has no pause longer than sip.MaxGap.
func talks(out []sip.Packet) []lab.Window {
	var ws []lab.Window
	for i, p := range out {
		if i == 0 || p.At.Sub(out[i-1].At) > sip.MaxGap {
			ws = append(ws, lab.Window{From: p.At})
		}
		ws[len(ws)-1].To = p.At
	}
	return ws
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
