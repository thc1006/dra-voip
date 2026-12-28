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

package g3

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
	"github.com/thc1006/dra-voip/test/media/inject"
)

// probeCaller and probeCallee are the UAs of a probe call.
const probeCaller, probeCallee = "ua-c", "ua-d"

// probeFrames is the media each UA of a probe must get from the other
// for the call to pass: one second of 20 ms frames.
const probeFrames = 50

// maxSkew is how far the clocks of two hosts may be apart.
const maxSkew = 100 * time.Millisecond

// Probe is a short call that a run placed while a relay was added. Passed
// is when both UAs had begun to hear each other, zero for a call that did
// not pass, and To is where the caller and the callee sent their media.
// Unread is a call that could not be judged, with only its Name and Start.
type Probe struct {
	Name   string            `json:"name"`
	Start  time.Time         `json:"start"`
	Passed time.Time         `json:"passed,omitzero"`
	To     [2]netip.AddrPort `json:"to,omitzero"`
	Unread bool              `json:"unread,omitempty"`
}

// errList is an error of ReadProbes: a call may be missing in its list.
var errList = errors.New("the list of probe calls is not whole")

// ReadProbes returns the calls that dir/probes.tsv lists by name and
// start, in its order, each judged from what its UAs wrote in
// dir/probes/NAME. The error names each call that could not be judged. A
// list without a call is an error too.
func ReadProbes(dir string) ([]Probe, error) {
	file := filepath.Join(dir, "probes.tsv")
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var ps []Probe
	var errs []error
	for line := range strings.Lines(string(b)) {
		name, start, _ := strings.Cut(line, "\t")
		start, whole := strings.CutSuffix(start, "\n")
		at, err := time.Parse(time.RFC3339Nano, start)
		if err != nil || !whole {
			errs = append(errs, fmt.Errorf("%w: %s: line %q is not a name and a time", errList, file, line))
			continue
		}
		p, err := readProbe(filepath.Join(dir, "probes", name))
		if err == nil && !p.Passed.IsZero() && p.Passed.Before(at.Add(-maxSkew)) {
			err = fmt.Errorf("it passed at %s, before it was placed", p.Passed.Format(time.RFC3339Nano))
		}
		if err != nil {
			p = Probe{Unread: true}
			errs = append(errs, fmt.Errorf("probe %s: %w", name, err))
		}
		p.Name, p.Start = name, at
		ps = append(ps, p)
	}
	if len(ps) == 0 {
		errs = append(errs, fmt.Errorf("%s lists no call", file))
	}
	return ps, errors.Join(errs...)
}

// wholeLogs fails unless the UA that wrote dir left whole logs: sipua
// writes exit-status last, 0 or 1 when no log lacks a line.
func wholeLogs(dir string) error {
	b, err := os.ReadFile(filepath.Join(dir, "exit-status"))
	if s := string(b); err == nil && s != "0\n" && s != "1\n" {
		err = fmt.Errorf("%s: exit-status %q: the logs may lack lines", dir, s)
	}
	return err
}

// readUA returns the packets in file of ua in dir.
func readUA(dir, ua, file string) ([]sip.Packet, error) {
	d := filepath.Join(dir, ua, "out")
	if err := wholeLogs(d); err != nil {
		return nil, err
	}
	return sip.ReadPackets(filepath.Join(d, file))
}

// readProbe judges the call in dir.
func readProbe(dir string) (Probe, error) {
	var in, out [2][]sip.Packet
	for i, ua := range []string{probeCaller, probeCallee} {
		var ierr, oerr error
		in[i], ierr = readUA(dir, ua, "rtp-in.tsv")
		out[i], oerr = readUA(dir, ua, "rtp-out.tsv")
		if err := errors.Join(ierr, oerr); err != nil {
			return Probe{}, err
		}
	}
	if err := errors.Join(clocks(out[0], in[1]), clocks(out[1], in[0])); err != nil {
		return Probe{}, err
	}
	var p Probe
	atCallee, atCaller := matched(out[0], in[1]), matched(out[1], in[0])
	if len(atCallee) >= probeFrames && len(atCaller) >= probeFrames {
		p.Passed = atCallee[0].At
		if atCaller[0].At.After(p.Passed) {
			p.Passed = atCaller[0].At
		}
	}
	for i := range out {
		if len(out[i]) > 0 {
			p.To[i] = out[i][len(out[i])-1].To
		}
	}
	return p, nil
}

// clocks fails when a packet of out arrived before it was sent.
func clocks(out, in []sip.Packet) error {
	if err := sip.Transit(out, in, time.Hour, maxSkew); err != nil && !errors.Is(err, sip.ErrUnpaired) {
		return fmt.Errorf("the UAs' clocks do not agree: %w", err)
	}
	return nil
}

// frame tells a packet of a call's media from the others.
type frame struct {
	seq uint16
	sum string
}

// matched returns the packets of in that are of out, each once.
func matched(out, in []sip.Packet) []sip.Packet {
	sent := map[frame]bool{}
	for _, p := range out {
		sent[frame{p.Seq, p.Sum}] = true
	}
	var ps []sip.Packet
	for _, p := range in {
		f := frame{p.Seq, p.Sum}
		if sent[f] {
			delete(sent, f) // a duplicate counts once
			ps = append(ps, p)
		}
	}
	return ps
}

// Gap is the longest time in which a UA of a call got none of the media
// that the other UA, From, sent.
type Gap struct {
	From  string    `json:"from"`
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

// CallGaps returns the Gap of each direction of the call between ua-a and
// ua-b in dir, from since until the time in dir/until, when the run was
// about to end the call. The media of a call that ended before that is
// missing for the rest. Without until, the time counts until one of the
// UAs sent its last packet. The error says so, and names each direction
// left out: one whose logs are not whole, or without media before since.
// It also names one whose media had stopped before since: a gap from then
// on is not counted, only later ones.
func CallGaps(dir string, since time.Time) ([]Gap, error) {
	ways, err := callGaps(dir, since)
	var gs []Gap
	for _, way := range ways {
		gs = append(gs, slices.MaxFunc(way, func(a, b gap) int { return cmp.Compare(a.End.Sub(a.Start), b.End.Sub(b.Start)) }).Gap)
	}
	return gs, err
}

// gap is a time between two packets of one direction of a call.
type gap struct {
	Gap
	next int           // of the packets that arrived, the one that ended it
	idle time.Duration // how much of a gap over idleAfter a stop of the UA by made
	by   string
	lost time.Duration // the media lost in a row, a part of it in such a gap
}

// callGaps returns every gap of each direction that CallGaps judges, with
// its error.
func callGaps(dir string, since time.Time) ([][]gap, error) {
	b, err := os.ReadFile(filepath.Join(dir, "until"))
	var until time.Time
	if err == nil {
		until, err = time.Parse(time.RFC3339Nano+"\n", string(b))
	}
	if err == nil && !until.After(since) {
		err = fmt.Errorf("%s: the call was to end at %s, not after %s", dir, until, since)
	}
	errs := []error{err}
	var all [][]gap
	ways := [][2]string{{"ua-a", "ua-b"}, {"ua-b", "ua-a"}}
	for _, way := range ways {
		sent, serr := readUA(dir, way[0], "rtp-out.tsv")
		got, gerr := readUA(dir, way[1], "rtp-in.tsv")
		if errors.Join(serr, gerr) != nil {
			continue // named below
		}
		if err := clocks(sent, got); err != nil {
			return nil, fmt.Errorf("%s: %w", dir, err)
		}
	}
	for _, way := range ways {
		sent, serr := readUA(dir, way[0], "rtp-out.tsv")
		got, gerr := readUA(dir, way[1], "rtp-in.tsv")
		err := errors.Join(serr, gerr)
		ps := matched(sent, got)
		if err == nil && (len(ps) == 0 || ps[0].At.After(since)) {
			err = fmt.Errorf("none had arrived at %s", since.Format(time.RFC3339Nano))
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: the media from %s: %w", dir, way[0], err))
			continue
		}
		back, berr := readUA(dir, way[1], "rtp-out.tsv")
		if berr != nil {
			back = nil // the other direction names it
		}
		end := until
		if end.IsZero() {
			end = sent[len(sent)-1].At
			// A UA hears nothing more once it has ended.
			if len(back) > 0 && back[len(back)-1].At.Before(end) {
				end = back[len(back)-1].At
			}
		}
		from := since
		next := slices.IndexFunc(ps, func(p sip.Packet) bool { return p.At.After(since) })
		if next < 0 {
			next = len(ps)
		}
		if last := ps[next-1].At; since.Sub(last) > sip.MaxGap {
			errs = append(errs, fmt.Errorf("%s: the media from %s had stopped at %s, before %s",
				dir, way[0], last.Format(time.RFC3339Nano), since.Format(time.RFC3339Nano)))
			if next == len(ps) {
				continue
			}
			from = ps[next].At
		}
		gs := gapsOf(ps, from, end)
		for i := range gs {
			g := &gs[i]
			g.From = way[0]
			if g.End.Sub(g.Start) > idleAfter {
				g.idle, g.by, g.lost = stopped(way, sent, back, ps, *g)
			}
		}
		all = append(all, gs)
	}
	return all, errors.Join(errs...)
}

// idleAfter is how long after one packet a UA sends the next when it did
// not run in between: two packets were not sent at their time.
const idleAfter = 3 * inject.PTime

// stopped returns for how long a UA's own stop made g, the time without one
// of ps that ps[g.next] ended, and the UA: that of way which sent sent, or
// the other, which sent back. It also returns the media that the network
// lost in a row meanwhile.
func stopped(way [2]string, sent, back, ps []sip.Packet, g gap) (time.Duration, string, time.Duration) {
	place := func(p sip.Packet) int {
		return slices.IndexFunc(sent, func(q sip.Packet) bool { return q.Seq == p.Seq && q.Sum == p.Sum })
	}
	first, last, open := place(ps[g.next-1]), len(sent), true
	if g.next < len(ps) {
		last, open = place(ps[g.next]), ps[g.next].At.After(g.End)
	}
	lost := lostRun(sent[first+1:], ps, g.End)
	// A stop after the packet that ended g was sent did not hold that one.
	d := idle(sent, g, func(i int) bool { return first < i && i <= last })
	// The other UA reads what waits as soon as it runs again, so its stop
	// ends with g. Without a packet that ended g it may go on.
	b := idle(back, g, func(i int) bool {
		late := back[i].At.Sub(g.End)
		return late >= -inject.PTime && (late <= inject.PTime || open)
	})
	if b > d {
		return b, way[1], lost
	}
	return d, way[0], lost
}

// idle returns how much of g the UA that sent out did not run, by its stops
// before each packet out[i] that made says count. A UA sends a packet each
// 20 ms by its clock, whatever it gets, and after a stop those it owes at
// once. A UA that sends no more shows no such stop, nor does a stream that
// begins anew, whose first packet has the marker bit.
func idle(out []sip.Packet, g gap, made func(i int) bool) time.Duration {
	var d time.Duration
	for i := 1; i < len(out); i++ {
		last, next := out[i-1].At, out[i]
		if next.Marker || next.At.Sub(last) <= idleAfter || !made(i) {
			continue
		}
		from, to := last.Add(inject.PTime), next.At
		if from.Before(g.Start) {
			from = g.Start
		}
		if to.After(g.End) {
			to = g.End
		}
		d += max(0, to.Sub(from))
	}
	return d
}

// lostRun returns the media time of the longest run of packets of sent that
// are not in ps, of those runs that began before end.
func lostRun(sent, ps []sip.Packet, end time.Time) time.Duration {
	got := map[frame]bool{}
	for _, p := range ps {
		got[frame{p.Seq, p.Sum}] = true
	}
	var longest time.Duration
	first := -1
	for i, p := range sent {
		if got[frame{p.Seq, p.Sum}] {
			first = -1
			continue
		}
		if first < 0 {
			if p.At.After(end) {
				break
			}
			first = i
		}
		// By timestamp: what a UA owes after a stop it sends all at once.
		longest = max(longest, time.Duration(p.TS-sent[first].TS)*time.Second/8000+inject.PTime)
	}
	return longest
}

// gapsOf returns the times between two of ps from since to end, after one
// of no length at since.
func gapsOf(ps []sip.Packet, since, end time.Time) []gap {
	gs := []gap{{Gap: Gap{Start: since, End: since}}}
	last := since
	for i, p := range append(ps, sip.Packet{At: end}) {
		if p.At.After(end) {
			p.At = end
		}
		if p.At.After(last) {
			gs = append(gs, gap{Gap: Gap{Start: last, End: p.At}, next: i})
			last = p.At
		}
	}
	return gs
}

// Media is the address and the ports on which a relay takes media.
type Media struct {
	IP         netip.Addr
	Start, End uint16
}

// ParseMedia parses IP:START-END.
func ParseMedia(s string) (Media, error) {
	first, last, _ := strings.Cut(s, "-")
	from, err := netip.ParseAddrPort(first)
	end, eerr := strconv.ParseUint(last, 10, 16)
	if err := errors.Join(err, eerr); err != nil {
		return Media{}, fmt.Errorf("%q is not IP:START-END: %w", s, err)
	}
	if uint64(from.Port()) > end {
		return Media{}, fmt.Errorf("%q: the range ends before it starts", s)
	}
	return Media{IP: from.Addr(), Start: from.Port(), End: uint16(end)}, nil
}

// has reports whether a is one of m's.
func (m Media) has(a netip.AddrPort) bool {
	return a.Addr() == m.IP && a.Port() >= m.Start && a.Port() <= m.End
}

// AddProbes sets e's Probe, the first of ps to pass that began after the
// request, and e's First, the first of those whose media went both ways
// through m, the added relay's. A call that could not be judged may have
// been the first, so what was not found before it stays zero.
func (e *Expansion) AddProbes(ps []Probe, m Media) {
	for _, p := range ps {
		if e.Accepted.IsZero() || p.Start.Before(e.Accepted) {
			continue
		}
		if p.Unread {
			return
		}
		if p.Passed.IsZero() {
			continue
		}
		if e.Probe.IsZero() {
			e.Probe = p.Passed
		}
		if m.has(p.To[0]) && m.has(p.To[1]) {
			e.First = p.Passed
			return
		}
	}
}
