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

package sip

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// UA is what a scripted UA wrote of a call: its sip.log, rtp-out.tsv,
// rtp-in.tsv and recv.wav, and the play file it sent.
type UA struct {
	Name    string
	SIP     []SIPLine
	Out, In []Packet
	WAV     []int16
	Play    playfile.Spec
	Exit    string // sipua's exit status
	// Stopped is when the driver stopped the UA, by the clock of the bridge
	// capture, or zero if it did not or that could not be read.
	Stopped time.Time
}

// Run is the evidence of a call that scripted UA A places to B.
type Run struct {
	// Unread says why files of the evidence could not be read, by their
	// path in the run directory. They void only the checks that read
	// them. Nothing in the capture is judged without topology.json.
	Unread map[string]string

	Topology topology.Topology
	A, B     UA
	// Bridge is what the bridge capture saw, BridgeStats what reading it
	// counted, and BridgeStderr what its tcpdump printed on stderr.
	Bridge       []capture.UDP
	BridgeStats  capture.Stats
	BridgeStderr string
	// OnRelay is what a capture on the relay's own interface saw, if the
	// run has one.
	OnRelay []capture.UDP
	// Journals are the relays' journals by relay name. Epochs and
	// Quarantines are the RelayEpochs and BlockQuarantines at the end.
	Journals    map[string][]journal.Record
	Epochs      []v1alpha1.RelayEpoch
	Quarantines []v1alpha1.BlockQuarantine
	// Params and Batch are the approved oracle's. Clock is how far the
	// UAs' clocks may be apart. If Unread has one of clockRecords, it may
	// be too much to compare them, or anyClock.
	Params oracle.Params
	Batch  oracle.Batch
	Clock  time.Duration
	// Stopped says that the driver stopped a UA before the call's planned
	// end, or is "". Stop is when r ends for that, by the capture's clock, or
	// zero if that is not known.
	Stopped string
	Stop    time.Time
}

// call is what the bridge capture shows of a run's call.
type call struct {
	ID       string
	Relay    topology.Relay
	Keys     map[string]string // of its first offer to Relay
	Legs     judge.Legs
	Captured []judge.Judgment
	// Lacks says why the relay or the legs are not known. Lost says why
	// the capture may have lost a packet of the call. Both are "" if not.
	Lacks, Lost string
	// Holds are the CSeqs of ua-a's INVITEs by which the case plans a hold.
	// In a hold, an INVITE that would end it but that the proxy refuses
	// counts as a lost resume.
	Holds []uint32
	// Refused says how ua-a's INVITE was refused, or is "".
	Refused string
	// Early says how the capture shows the call ending too early or
	// otherwise than with ua-a's BYE, if ua-a's sip.log is not whole, or
	// is "".
	Early string
	// Slack is how much later than t0 ua-a may have got its 200. It is 0
	// if ua-a's sip.log or the capture has that, and the length of the
	// call if ua-b's sip.log has no ACK either.
	Slack time.Duration
}

// open finds r's call, planned to last length, in the bridge capture.
// With an error the call holds what was found of it.
func (r Run) open(length time.Duration) (call, error) {
	id := r.callID()
	if id == "" {
		return call{}, fmt.Errorf("no INVITE of %s that starts a call", r.A.Name)
	}
	relay, keys, err := g0a.ChosenRelay(r.Bridge, r.Topology, g0a.Call{Caller: r.A.Name, Callee: r.B.Name, Duration: length})
	if err != nil {
		return call{ID: id}, err
	}
	c := call{ID: keys["call-id"], Relay: relay, Keys: keys}
	d := judge.Direction{CallID: c.ID, From: r.A.Name, To: r.B.Name}
	c.Captured, c.Legs, err = CaptureJudges(r.Bridge, "bridge", r.Topology, d, length, relay)
	return c, err
}

// silent reports whether ua-b got the first INVITE of the call and no final
// response of it to that is known.
func (r Run) silent() bool {
	e, whole := BesideCall{ID: r.callID(), A: r.A, B: r.B}, r.bridgeLost() == ""
	kam, b := r.kamailio(e.B.Name)
	_, invited := firstSIP(r.Bridge, kam, b, e.ID, requestOf("INVITE"))
	return (invited || r.calleeWrong(e, 1, 200, 200, whole) != "") && !r.calleeSent(e, 1, whole, func(s int) bool { return s >= 200 })
}

// untilStop returns r without what the sip.logs and the bridge capture have
// from after the driver first stopped a UA of the call, planned to last
// length: the UA's BYE or CANCEL, and what followed from it. It sets Stopped
// and Stop if that was before the planned end. If the UAs' clocks have no
// bound, each sip.log ends before the first BYE or CANCEL of a UA that was
// stopped, and the capture tells whether it came before the stop. If the time
// of the stop could not be read, the capture ends before it too. A 408 that
// ua-a got because ua-b fell silent counts as a stop, however late.
func (r Run) untilStop(length time.Duration) Run {
	seen, clocked := r.onBridge(r.callID()), r.unclocked() == nil
	var at time.Time
	var why, unknown string
	var byEnd []UA // whose BYE or CANCEL ends the sip.logs
	got := final(seen, false, 1)
	if got.Status == 0 && r.bridgeLost() != "" { // the capture may lack it
		got = final(r.A.SIP, false, 1)
		invite := func(l SIPLine) bool { return l.Sent && l.Status == 0 && l.Method == "INVITE" }
		if i, j := slices.IndexFunc(r.A.SIP, invite), slices.IndexFunc(seen, invite); i >= 0 && j >= 0 {
			got.At = seen[j].At.Add(got.At.Sub(r.A.SIP[i].At))
		} else if clocked {
			got.At = got.At.Add(-r.Clock) // ua-a's clock may be ahead
		} else {
			got.At = time.Time{} // not known by the capture's clock
		}
	}
	silent := got.Status == 408 && r.silent()
	if silent {
		at, why = got.At, r.B.Name+" sent no final response to the INVITE"
		if at.IsZero() {
			unknown = why
		}
	}
	for _, u := range []UA{r.A, r.B} {
		end := u.Stopped
		lost := end.IsZero() && r.Unread[u.Name+"/stopped"] != ""
		if lost || !end.IsZero() && !clocked {
			byEnd = append(byEnd, u)
		}
		if lost {
			i := slices.IndexFunc(seen, func(m SIPLine) bool { return ends(r.A, u, m) })
			if i < 0 {
				unknown = u.stopped()
				continue
			}
			end = seen[i].At
		}
		if !end.IsZero() && (at.IsZero() || end.Before(at)) {
			at, why = end, u.stopped()
		}
	}
	if at.IsZero() && unknown == "" {
		return r
	}
	t0, _, ok := established(seen)
	if !ok && len(seen) > 0 {
		t0 = seen[0].At
	}
	switch {
	case unknown != "":
		r.Stopped = unknown
	case len(seen) == 0 || silent || at.Before(t0.Add(length)):
		r.Stopped, r.Stop = why, at
	}
	if !at.IsZero() {
		r.Bridge = slices.DeleteFunc(slices.Clone(r.Bridge), func(p capture.UDP) bool { return !p.At.Before(at) })
	}
	for _, l := range []*UA{&r.A, &r.B} {
		i := slices.IndexFunc(l.SIP, func(m SIPLine) bool {
			return clocked && !at.IsZero() && !m.At.Before(at.Add(-r.Clock)) || silent && m.Status == 408 && m.CSeq == 1 ||
				slices.ContainsFunc(byEnd, func(u UA) bool { return ends(*l, u, m) })
		})
		if i >= 0 {
			l.SIP = l.SIP[:i]
		}
	}
	return r
}

// ends reports whether m, a message of l's, is a BYE or CANCEL that u sent.
func ends(l, u UA, m SIPLine) bool {
	return m.Sent == (l.Name == u.Name) && m.Status == 0 && (m.Method == "BYE" || m.Method == "CANCEL")
}

func (u UA) stopped() string {
	if u.Stopped.IsZero() {
		return "the driver stopped " + u.Name + " at an unknown time"
	}
	return fmt.Sprintf("the driver stopped %s at %s", u.Name, u.Stopped.Format("15:04:05.000"))
}

// callID returns the Call-ID of the INVITE with which ua-a starts a call,
// one without a To tag, in the bridge capture, or "".
func (r Run) callID() string {
	a, _ := r.Topology.UA(r.A.Name)
	kam := netip.AddrPortFrom(r.Topology.Kamailio.IP, r.Topology.SIPPort)
	for _, u := range r.Bridge {
		if m, err := sipmsg.Parse(u.Payload); err == nil && m.IsRequest && m.Method == "INVITE" && m.ToTag == "" && u.Dst == kam && u.Src.Addr() == a.IP {
			return m.CallID
		}
	}
	return ""
}

// setUp returns t0 and the CSeqs of ua-a's re-INVITEs from its sip.log,
// and r's call, planned to last length. What ua-a's sip.log lacks when it
// is not whole comes from the bridge capture, less r.Clock for t0, and from
// ua-b's sip.log. If neither ua-a's sip.log nor the capture has the 200, t0
// is the earliest that ua-b's allows, or zero if that is broken or has none.
func (r Run) setUp(length time.Duration) (t0 time.Time, cs []uint32, c call) {
	const repeat = 500 * time.Millisecond // sipua's T1, after which its timer repeats a 200
	c, err := r.open(length)
	t0, first, ok := established(r.A.SIP)
	// A log that lost its first lines may start with a re-INVITE. sipua's
	// first INVITE has CSeq 1.
	if first != 1 {
		t0, ok = time.Time{}, false
	}
	c.Refused = refused(r.A.SIP)
	cs = reinvites(r.A.SIP, 1)
	if r.cut(r.A) != nil {
		seen := r.onBridge(c.ID)
		if len(seen) > 0 {
			cs = append(cs, reinvites(seen, seen[0].CSeq)...)
		}
		// Two lines missing above the 200 may be the first 200 and its ACK.
		later := slices.ContainsFunc(r.A.SIP, func(l SIPLine) bool { return l.Missing > 1 && !l.At.After(t0) })
		at, _, found := established(seen)
		if found && (!ok || later && at.Add(r.Clock).Before(t0)) {
			t0 = at.Add(-r.Clock)
		}
		unsure := (!ok || later) && (!found || r.bridgeLost() != "")
		c.Early = r.early(seen, length)
		c.Refused = cmp.Or(c.Refused, refused(seen))
		// After an ACK, ua-b refused only a late copy of the INVITE.
		got := final(r.B.SIP, true, 1)
		acked := slices.ContainsFunc(r.B.SIP, func(l SIPLine) bool { return !l.Sent && l.Method == "ACK" && l.CSeq == 1 && l.At.Before(got.At) })
		if got.Status >= 300 && !acked {
			c.Refused = cmp.Or(c.Refused, fmt.Sprintf("%s sent %d to %s's INVITE", r.B.Name, got.Status, r.A.Name))
		}
		peer := peerOf(r.B.SIP)
		// The line of the first INVITE, whose CSeq is 1, may be broken.
		cs = append(cs, reinvites(peer, 1)...)
		// A broken log may have only a later copy of the 200. A t0 from the
		// capture is r.Clock before its 200, and ua-b's clock may be ahead
		// by as much.
		if at, _, ok := established(peer); ok && (t0.IsZero() || unsure && at.Add(repeat-2*r.Clock).Before(t0)) && r.Unread[r.B.Name+"/out/sip.log"] == "" {
			t0, c.Slack = at.Add(-r.Clock), length
			// ua-a had the 200 before it sent the ACK.
			if i := slices.IndexFunc(peer, func(l SIPLine) bool { return l.Sent && l.Method == "ACK" }); i >= 0 {
				c.Slack = peer[i].At.Sub(at) + 2*r.Clock
			}
		}
		slices.Sort(cs)
		cs = slices.Compact(cs)
	}
	c.Lost = r.bridgeLost()
	// Without an answer, the stop may have come before what set up the call.
	if _, _, answered := established(r.onBridge(c.ID)); !answered {
		c.Lost = cmp.Or(c.Lost, r.Stopped)
	}
	switch {
	case err == nil:
	case c.Lost != "":
		c.Lacks = c.Lost
	default:
		c.Lacks = "the bridge capture: " + err.Error()
	}
	if c.ID == "" {
		c.Lost = c.Lacks
	}
	return t0, cs, c
}

// early returns how seen, the call's lines of onBridge, shows that the call
// ended otherwise than with ua-a's BYE or more than a second before length,
// or "". ua-a counts the length by another clock.
func (r Run) early(seen []SIPLine, length time.Duration) string {
	start, _, ok := established(seen)
	if (!ok || r.bridgeLost() != "") && len(seen) > 0 {
		// The 200 or the BYE may be lost. ua-a got no 200 before its INVITE.
		start = seen[0].At
		seen = slices.DeleteFunc(slices.Clone(seen), func(l SIPLine) bool { return l.Method == "BYE" && l.Status >= 400 })
	}
	if err := byeFirst(seen, true, start.Add(length-time.Second)); err != nil && !errors.Is(err, errNoBYE) {
		return "in the bridge capture, " + err.Error()
	}
	return ""
}

// onBridge returns the messages of call callID between ua-a and Kamailio
// in the bridge capture, as ua-a's sip.log would have them.
func (r Run) onBridge(callID string) []SIPLine {
	a, _ := r.Topology.UA(r.A.Name)
	ua, kam := netip.AddrPortFrom(a.IP, r.Topology.SIPPort), netip.AddrPortFrom(r.Topology.Kamailio.IP, r.Topology.SIPPort)
	var ls []SIPLine
	for _, u := range r.Bridge {
		sent := u.Src == ua && u.Dst == kam
		if !sent && (u.Src != kam || u.Dst != ua) {
			continue
		}
		if m, err := sipmsg.Parse(u.Payload); err == nil && m.CallID == callID {
			start, _, _ := strings.Cut(string(u.Payload), "\r\n")
			ls = append(ls, SIPLine{At: u.At, Sent: sent, Start: start, Status: m.Status, CSeq: m.CSeqNum, Method: m.CSeqMethod})
		}
	}
	return ls
}

// peerOf returns lines, a UA's sip.log, with what it got as sent and what
// it sent as got.
func peerOf(lines []SIPLine) []SIPLine {
	lines = slices.Clone(lines)
	for i := range lines {
		lines[i].Sent = !lines[i].Sent
	}
	return lines
}

// answers returns ua-a's sip.log and, if that is not whole, after it the
// final responses to INVITEs cs of call callID that it lacks and the
// capture has.
func (r Run) answers(callID string, cs []uint32) []SIPLine {
	a := slices.Clone(r.A.SIP)
	if r.cut(r.A) == nil {
		return a
	}
	seen := r.onBridge(callID)
	for _, c := range cs {
		if got := final(seen, false, c); got.Status != 0 && final(a, false, c).Status == 0 {
			a = append(a, got)
		}
	}
	return a
}

// wrongEnd returns how r shows that ua-a's call c, for length from t0 on,
// was refused, or ended early or otherwise than with ua-a's BYE.
func (r Run) wrongEnd(c call, t0 time.Time, length time.Duration) []string {
	var whys []string
	if err := byeFirst(r.A.SIP, true, t0.Add(length)); err != nil && !errors.Is(err, errNoBYE) {
		whys = append(whys, r.A.Name+": "+err.Error())
	}
	for _, why := range []string{c.Refused, c.Early} {
		if why != "" {
			whys = append(whys, why)
		}
	}
	return whys
}

// unread returns which of names r could not read, and why.
func (r Run) unread(names ...string) []string {
	var whys []string
	for _, n := range names {
		if why := r.Unread[n]; why != "" {
			whys = append(whys, n+": "+why)
		}
	}
	return whys
}

// bridgeLost returns why r's bridge capture may have lost a packet or
// cannot be judged, or "" if it shows none lost.
func (r Run) bridgeLost() string {
	if why := r.unread("topology.json", "capture/bridge.pcap", "capture/bridge.stderr"); why != nil {
		return strings.Join(why, "; ")
	}
	return BridgeLost(r.BridgeStats, r.BridgeStderr)
}

// BridgeLost returns why a bridge capture, read with st and whose tcpdump
// printed stderr, may have lost a packet, or "" if it shows none lost.
func BridgeLost(st capture.Stats, stderr string) string {
	captured, err := g0a.TcpdumpStats(stderr, nil)
	switch {
	case st.Lost() != nil:
		return "the bridge capture " + st.Lost().Error()
	case err != nil:
		return "the bridge capture: " + err.Error()
	// A file that lost whole records at its end still reads cleanly.
	case st.Frames != captured:
		return fmt.Sprintf("the bridge capture holds %d frames, tcpdump captured %d", st.Frames, captured)
	}
	return ""
}

// byeKept returns that Kamailio did not send ua-a's BYE on to ua-b, which had
// sent none, if a whole bridge capture shows it. r is as recorded: the BYE of
// a ua-a that was stopped counts too.
func (r Run) byeKept(c call) []string {
	a, _ := r.Topology.UA(r.A.Name)
	b, _ := r.Topology.UA(r.B.Name)
	aSIP, bSIP := netip.AddrPortFrom(a.IP, r.Topology.SIPPort), netip.AddrPortFrom(b.IP, r.Topology.SIPPort)
	kam := netip.AddrPortFrom(r.Topology.Kamailio.IP, r.Topology.SIPPort)
	isBYE := func(m sipmsg.Message) bool { return m.IsRequest && m.Method == "BYE" }
	bye, ok := firstSIP(r.Bridge, aSIP, kam, c.ID, isBYE)
	_, sent := firstSIP(r.Bridge, kam, bSIP, c.ID, isBYE)
	own, ended := firstSIP(r.Bridge, bSIP, kam, c.ID, isBYE)
	if !ok || sent || ended && own.At.Before(bye.At) || c.Lost != "" || !r.wentOn(bye.At) {
		return nil
	}
	return []string{"Kamailio got ua-a's BYE and sent ua-b none"}
}

// wentOn reports whether the bridge capture goes on for a second after at. A
// stop of ua-b after that second shows it too, as the driver stops the
// capture only after the UAs.
func (r Run) wentOn(at time.Time) bool {
	later := at.Add(time.Second)
	return r.B.Stopped.After(later) || slices.ContainsFunc(r.Bridge, func(u capture.UDP) bool { return u.At.After(later) })
}

// talk returns the part from a second after both a and b have a packet to a
// second before the first of them has its last, or zero if there is none.
func talk(a, b []Packet) window {
	if len(a) == 0 || len(b) == 0 {
		return window{}
	}
	w := window{a[0].At, a[len(a)-1].At}
	if first := b[0].At; first.After(w.from) {
		w.from = first
	}
	if last := b[len(b)-1].At; last.Before(w.to) {
		w.to = last
	}
	w = window{w.from.Add(time.Second), w.to.Add(-time.Second)}
	if !w.from.Before(w.to) {
		return window{}
	}
	return w
}

// span returns the parts of a call of length to judge media in: from a second
// after t0 and c's Slack to a second before the end. They start earlier if
// both UAs had sent media by then, and without t0 they are while both sent.
// Those of an unclocked run, or of one with no time of its stop, are its
// ownWindows, and a Stopped run is judged up to a second before the Stop.
// unsure says why another part of the call may have to be judged.
func (r Run) span(c call, t0 time.Time, length time.Duration) (w windows, unsure []string) {
	if own := r.own(); own != nil {
		return r.ownWindows(c, length), own
	}
	both := window{t0.Add(c.Slack + time.Second), t0.Add(length - time.Second)}
	switch sent := talk(r.A.Out, r.B.Out); {
	case t0.IsZero():
		both = sent
	case c.Slack > 0 && !sent.from.IsZero() && sent.from.Before(both.from):
		both.from = sent.from
	}
	if r.Stopped != "" {
		both, unsure = both.until(r.Stop), append(unsure, r.Stopped)
	}
	if t0.IsZero() || c.Slack > 0 {
		unsure = append(unsure, "neither ua-a's sip.log nor the bridge capture has the first 200 to its INVITE")
	}
	return windows{both, both, both}, unsure
}

// own returns why each UA and the bridge capture of r need windows of their
// own, or nil.
func (r Run) own() []string {
	why := r.unclocked()
	if r.Stopped != "" && r.Stop.IsZero() {
		why = append(why, r.Stopped)
	}
	return why
}

// callMedia is media in the span of a call of length, and void if that is
// unsure.
func (r Run) callMedia(c call, t0 time.Time, length time.Duration) (fails, voids, notes []string) {
	w, unsure := r.span(c, t0, length)
	fails, voids, notes = r.media(c, w)
	return fails, append(voids, unsure...), notes
}

// direction is when the peer of the UA sender should hear it.
type direction struct {
	sender string
	windows
}

// media is mediaIn for both UAs in w.
func (r Run) media(c call, w windows) (fails, voids, notes []string) {
	return r.mediaIn(c, direction{r.A.Name, w}, direction{r.B.Name, w})
}

// mediaIn returns why a UA of r was not heard in its windows of ds, by the
// capture judgments of c and, in each of them, the arrival gap, the relay's
// transit between the bridge capture's points, the payloads and the grid;
// why one is void; and notes of each UA's own transit, from its log to its
// peer's, and of the relay's on its own interface.
func (r Run) mediaIn(c call, ds ...direction) (fails, voids, notes []string) {
	for _, j := range c.Captured {
		// Only M01 and M02 need RTCP; a scripted UA sends none.
		if j.Kind == judge.RTCP {
			continue
		}
		switch j.Result {
		case judge.Fail:
			fails = append(fails, j.Reasons...)
		case judge.Void:
			voids = append(voids, j.Reasons...)
		}
	}
	lost := r.bridgeLost()
	unclocked := r.unclocked() != nil
	// The relay's own capture gives only notes.
	notes = r.unread("capture/relay.pcap")
	for _, w := range ds {
		s, h, sw, hw := r.A, r.B, w.a, w.b
		up, down := c.Legs.RelayForCaller.RTP, c.Legs.Callee.RTP
		if w.sender == r.B.Name {
			s, h, sw, hw = r.B, r.A, w.b, w.a
			up, down = c.Legs.RelayForCallee.RTP, c.Legs.Caller.RTP
		}
		// A packet sent to the relay in the window is judged however late
		// the relay sends it on.
		sentOutside := func(u capture.UDP) bool { return u.Dst == up && !w.bridge.has(u.At) }
		// The oracle's transit bounds were measured at one bridge capture too.
		legs, _ := rtp.Group("bridge", slices.DeleteFunc(slices.Clone(r.Bridge), sentOutside))
		onRelay, _ := rtp.Group("relay", slices.DeleteFunc(slices.Clone(r.OnRelay), sentOutside))
		key := judge.DirKey(s.Name, cmp.Or(c.Relay.Name, "?"), h.Name)
		inFile, outFile, wavFile := h.Name+"/out/rtp-in.tsv", s.Name+"/out/rtp-out.tsv", h.Name+"/out/recv.wav"
		for _, why := range r.unread(inFile, outFile, wavFile) {
			voids = append(voids, key+": "+why)
		}
		ms, ok := r.Batch.DDirMs[key]
		bound := time.Duration(ms * float64(time.Millisecond))
		ua, _ := r.Topology.UA(s.Name)
		peer, _ := r.Topology.UA(h.Name)
		way := Way{Sender: s.Name, SIP: netip.AddrPortFrom(ua.IP, r.Topology.SIPPort), Peer: h.Name, PeerSIP: netip.AddrPortFrom(peer.IP, r.Topology.SIPPort), Call: c.ID, Holds: c.Holds, Up: up, Down: down, Bridge: r.Bridge, Lost: lost, Bound: bound, Clock: r.Clock, apart: unclocked}
		inCut, outCut := r.Unread[inFile] != "", r.Unread[outFile] != ""
		end := hw.to
		if why := way.Ended(h.In, h.Exit, down, hw.from, hw.to); why != "" && !inCut {
			voids, inCut = append(voids, key+": "+inFile+" "+why), true
			end = hw.from
			if len(h.In) > 0 {
				end = h.In[len(h.In)-1].At
			}
		}
		if why := way.Ended(s.Out, s.Exit, up, sw.from, sw.to); why != "" && !outCut {
			voids, outCut = append(voids, key+": "+outFile+" "+why), true
		}
		// A gap before the end of a cut log is one.
		if r.Unread[inFile] != "" {
			end = hw.from
		}
		var gapFails, gapVoids []string
		if unclocked {
			gapFails, gapVoids = way.apartGaps(h.In, hw.from, end, w.bridge)
		} else {
			gapFails, gapVoids = way.Gaps(h.In, hw.from, end, hw.to)
		}
		for _, why := range gapFails {
			fails = append(fails, key+": "+why)
		}
		for _, why := range gapVoids {
			voids = append(voids, key+": "+why)
		}
		switch tr := judge.DirTransit(key, legs, "bridge", up, "bridge", down); {
		case c.Lacks != "":
			voids = append(voids, key+": "+c.Lacks)
		case !ok:
			voids = append(voids, "the oracle has no transit bound for "+key)
		case len(tr.Times) > 0 && tr.Max > bound:
			fails = append(fails, fmt.Sprintf("%s: the relay took up to %v between the bridge capture's points, want at most %v", key, tr.Max, bound))
		// A packet the capture lost may have been later still.
		case lost != "":
			voids = append(voids, key+": "+lost)
		case len(tr.Times) == 0:
			voids = append(voids, key+": the bridge capture shows no packet both sent to the relay and relayed")
		}
		if tr := judge.DirTransit(key, onRelay, "relay", up, "relay", down); len(tr.Times) > 0 {
			notes = append(notes, fmt.Sprintf("%s: on its own interface the relay took up to %v, over %d packets", key, tr.Max, len(tr.Times)))
		}
		// The other rules judge what arrived by what the sender logged.
		in := slices.DeleteFunc(slices.Clone(h.In), func(p Packet) bool { return !hw.has(p.At) })
		heard := hw
		if unclocked {
			in = untilEnd(s.Out, in)
			heard = sentIn(s.Out, in)
		}
		switch {
		case outCut:
			// The log may lack a packet that was sent, but if only its end is
			// missing, none that arrived before the last one logged.
			var whole time.Time
			if r.Unread[outFile] == "" && !unclocked && len(s.Out) > 0 {
				whole = s.Out[len(s.Out)-1].At.Add(-r.Clock)
			}
			logged := sent(s.Out)
			in = slices.DeleteFunc(in, func(p Packet) bool { _, ok := logged[p.id()]; return !ok && !p.At.Before(whole) })
		case (!unclocked || heard.from.IsZero()) && !slices.ContainsFunc(s.Out, func(p Packet) bool { return sw.has(p.At) }):
			voids = append(voids, key+": the sender logged no packet in the window")
			continue
		}
		if err := Transit(s.Out, in, bound, r.Clock); ok && err != nil && !inCut && !outCut {
			notes = append(notes, key+": from the UA's log to its peer's, "+err.Error())
		}
		if err := Payloads(s.Out, in); err != nil {
			fails = append(fails, key+": "+err.Error())
		}
		// The topology has the tone each UA plays.
		if inCut || outCut || heard.from.IsZero() || r.unread("topology.json", wavFile) != nil {
			continue
		}
		res, err := Heard{WAV: h.WAV, In: h.In, Out: s.Out, Play: s.Play}.Pass(heard.from, heard.to, r.Params, r.Batch)
		if err != nil {
			fails = append(fails, key+": "+err.Error())
		}
		for _, why := range res.Reasons {
			if res.Result == "void" {
				voids = append(voids, key+": "+why)
			} else {
				fails = append(fails, key+": "+why)
			}
		}
	}
	return fails, voids, notes
}

// kept returns why the relay of c no longer has the Claim UID and epoch
// of its first offer at the end of r, or why its block is quarantined;
// and why the evidence of that is not whole.
func (r Run) kept(c call) (fails, voids []string) {
	switch {
	case c.Keys == nil && c.Lost != "":
		return nil, []string{c.Lost}
	case c.Keys == nil:
		return []string{c.Lacks}, nil
	}
	claim, epoch := c.Keys["dra-claim-uid"], c.Keys["dra-relay-epoch"]
	if why := r.unread("relayepochs.json"); why != nil {
		for _, q := range r.Quarantines {
			if slices.Contains(q.Spec.Epochs, epoch) {
				fails = append(fails, fmt.Sprintf("BlockQuarantine %s names epoch %s for %s", q.Name, epoch, q.Spec.Reason))
			}
		}
		return fails, append(why, r.unread("blockquarantines.json")...)
	}
	i := slices.IndexFunc(r.Epochs, func(re v1alpha1.RelayEpoch) bool { return re.Spec.ClaimUID == claim && re.Spec.Epoch == epoch })
	if i < 0 {
		return []string{fmt.Sprintf("no RelayEpoch has Claim UID %s and epoch %s at the end", claim, epoch)}, nil
	}
	for _, q := range r.Quarantines {
		if q.Spec.Block == r.Epochs[i].Spec.Block {
			fails = append(fails, fmt.Sprintf("BlockQuarantine %s holds block %s for %s", q.Name, q.Spec.Block, q.Spec.Reason))
		}
	}
	return fails, r.unread("blockquarantines.json")
}

// cut returns why u's sip.log may lack messages: it, sipua's exit status or
// the time of its stop could not be read, the driver stopped u, sipua did
// not exit with 0, or the log lacks the call's INVITE, its final response
// before any ACK, or the BYE.
func (r Run) cut(u UA) []string {
	exit, log := u.Name+"/out/exit-status", u.Name+"/out/sip.log"
	voids := r.unread(exit, log, u.Name+"/stopped")
	if !u.Stopped.IsZero() {
		voids = append(voids, u.stopped())
	}
	if u.Exit != "0" && r.Unread[exit] == "" {
		voids = append(voids, fmt.Sprintf("%s's sipua exited with %q, want 0", u.Name, u.Exit))
	}
	for _, m := range []string{"INVITE", "BYE"} {
		if r.Unread[log] == "" && !slices.ContainsFunc(u.SIP, func(l SIPLine) bool { return l.Status == 0 && l.Method == m }) {
			voids = append(voids, fmt.Sprintf("%s's sip.log has no %s", u.Name, m))
		}
	}
	i := slices.IndexFunc(u.SIP, func(l SIPLine) bool { return l.Status == 0 && l.Method == "INVITE" })
	before := u.SIP
	if ack := slices.IndexFunc(u.SIP, func(l SIPLine) bool { return l.Method == "ACK" }); ack >= 0 {
		before = u.SIP[:ack]
	}
	if r.Unread[log] == "" && i >= 0 && final(before, !u.SIP[i].Sent, u.SIP[i].CSeq).Status == 0 {
		voids = append(voids, u.Name+"'s sip.log has no final response to its first INVITE before an ACK")
	}
	return voids
}

// logged adds to fails what the sip.log of ua-a, a, and of ua-b, b,
// lack. A log that is not whole may have lost it, and voids says why.
func (r Run) logged(fails, a, b []string) (all, voids []string) {
	for _, l := range []struct {
		ua    UA
		lacks []string
	}{{r.A, a}, {r.B, b}} {
		if why := r.cut(l.ua); why != nil {
			voids = append(voids, why...)
		} else {
			fails = append(fails, l.lacks...)
		}
	}
	return fails, voids
}
