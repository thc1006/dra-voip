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

// Command caller calls a voice-gateway through a SIP proxy, interrupts its
// reply and keeps what it sent and got: call.json with the time of each
// packet, sip.log and heard.wav, the audio at its RTP timestamps.
//
// It sends quiet frames every 20 ms from the answer on. An interruption is
// three loud frames, the first a random 0 to 20 ms, drawn from -seed and
// -call, after the kernel got a packet of the reply.
//
// It fails if it did not hear what such a call has to have: see judge.
//
// With -captured it places no call, and checks in a capture that the second
// interruption of an earlier one got to the gateway: see arrived.
package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/inject"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/sipua"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// A sent packet has the time read right before it was sent, a got one the
// kernel's receive time, both CLOCK_REALTIME in ns.
type sent struct {
	At   int64  `json:"at"`
	Seq  uint16 `json:"seq"`
	SSRC uint32 `json:"ssrc"`
	Loud bool   `json:"loud,omitempty"`
}

type got struct {
	At     int64  `json:"at"`
	Seq    uint16 `json:"seq"`
	TS     uint32 `json:"ts"`
	SSRC   uint32 `json:"ssrc"`
	Marker bool   `json:"marker,omitempty"`
	Tone   string `json:"tone"`
}

// A barge is one interruption: the packet it waited for, if any, the offset
// drawn and when its first loud frame was due.
type barge struct {
	After    int64 `json:"after,omitempty"`
	OffsetNS int64 `json:"offsetNS"`
	Due      int64 `json:"due"`
}

type report struct {
	Call      int      `json:"call"`
	Seed      uint64   `json:"seed"`
	Trigger   int      `json:"trigger"`
	CallID    string   `json:"callID"`
	Responses []string `json:"responses"` // to the INVITE
	Invited   int64    `json:"invited"`
	Answered  int64    `json:"answered,omitempty"`
	Relay     string   `json:"relay,omitempty"` // where the answer wants our audio
	PeerBye   int64    `json:"peerBye,omitempty"`
	Bye       int64    `json:"bye,omitempty"`
	ByeReply  string   `json:"byeReply,omitempty"`
	ByeDone   int64    `json:"byeDone,omitempty"`
	Barges    []barge  `json:"barges"`
	Sent      []sent   `json:"sent"`
	Got       []got    `json:"got"`
	Unsent    int      `json:"unsent,omitempty"` // RTP packets whose write failed, not in Sent
	Strangers int      `json:"strangers"`        // packets from elsewhere than Relay
}

type caller struct {
	sip, rtp      *net.UDPConn
	self, proxy   netip.AddrPort
	to, out       string
	every, length time.Duration
	trigger       int
	reseed, lost  bool
	rng           *mrand.Rand
	log           io.Writer
	msgs          chan sipua.Msg

	mu      sync.Mutex
	rep     report
	relay   netip.AddrPort
	frames  map[uint32][]byte // of the reply, by RTP timestamp
	barging chan time.Time
}

func tones() map[string]string {
	m := map[string]string{}
	for name, f := range map[string]float64{"660": 660, "880": 880, "440": 440} {
		for _, p := range inject.PCMU(f, 8000, 30) {
			m[string(p)] = name
		}
	}
	return m
}

func (c *caller) send(m sipua.Msg) error {
	_, _ = fmt.Fprintf(c.log, "%s send\n%s\n", time.Now().UTC().Format(time.RFC3339Nano), m.Bytes())
	_, err := c.sip.WriteToUDPAddrPort(m.Bytes(), c.proxy)
	return err
}

// listenSIP passes on the proxy's messages, and answers a BYE itself.
func (c *caller) listenSIP() {
	buf := make([]byte, 65535)
	for {
		n, from, err := c.sip.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		now := time.Now()
		_, _ = fmt.Fprintf(c.log, "%s recv %s\n%s\n", now.UTC().Format(time.RFC3339Nano), from, buf[:n])
		m, err := sipua.Parse(buf[:n])
		if err != nil {
			continue
		}
		if strings.HasPrefix(m.Start, "BYE ") {
			_ = c.send(sipua.Reply(m, "200 OK", "", "", ""))
			c.mu.Lock()
			c.rep.PeerBye = cmp.Or(c.rep.PeerBye, now.UnixNano())
			c.mu.Unlock()
		}
		c.msgs <- m
	}
}

func status(m sipua.Msg) string {
	s, ok := strings.CutPrefix(m.Start, "SIP/2.0 ")
	if !ok {
		return ""
	}
	return s
}

// ask sends m until a final response to method comes, for at most limit.
func (c *caller) ask(m sipua.Msg, method string, limit time.Duration, provisional func(string)) (sipua.Msg, error) {
	end, wait, again := time.Now().Add(limit), 500*time.Millisecond, true
	for time.Now().Before(end) {
		if again {
			if err := c.send(m); err != nil {
				return sipua.Msg{}, err
			}
		}
		timer := time.After(wait)
	reading:
		for {
			select {
			case r := <-c.msgs:
				s := status(r)
				if s == "" || !strings.HasSuffix(r.Get("cseq"), " "+method) {
					continue
				}
				if s[0] == '1' {
					again = false // RFC 3261 17.1.1.2
					provisional(s)
					continue
				}
				return r, nil
			case <-timer:
				break reading
			}
		}
		wait = min(2*wait, 4*time.Second)
	}
	return sipua.Msg{}, fmt.Errorf("no final response to %s in %s", method, limit)
}

func uri(v string) string {
	_, rest, _ := strings.Cut(v, "<")
	u, _, _ := strings.Cut(rest, ">")
	return u
}

func (c *caller) branch() string {
	return fmt.Sprintf("SIP/2.0/UDP %s;rport;branch=z9hG4bK%s", c.self, rand.Text())
}

// run places the call and returns when it has ended.
func (c *caller) run(ctx context.Context) error {
	c.rep.CallID = rand.Text()
	from, port := "<sip:caller@"+c.self.Addr().String()+">;tag="+rand.Text(), c.rtp.LocalAddr().(*net.UDPAddr).Port
	contact := "<sip:caller@" + c.self.String() + ">"
	sdp := fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 %[1]s\r\ns=-\r\nc=IN IP4 %[1]s\r\nt=0 0\r\nm=audio %[2]d RTP/AVP 0\r\na=rtpmap:0 PCMU/8000\r\na=sendrecv\r\n", c.self.Addr(), port)
	inv := sipua.Msg{Start: "INVITE " + c.to + " SIP/2.0", Body: sdp, Hdrs: [][2]string{{"via", c.branch()}, {"max-forwards", "70"},
		{"route", "<sip:" + c.proxy.String() + ";lr>"}, {"from", from}, {"to", "<" + c.to + ">"}, {"call-id", c.rep.CallID},
		{"cseq", "1 INVITE"}, {"contact", contact}, {"user-agent", "dra-voip-voice-caller"}}}
	c.rep.Invited = time.Now().UnixNano()
	resp, err := c.ask(inv, "INVITE", 45*time.Second, func(s string) { c.rep.Responses = append(c.rep.Responses, s) })
	if err != nil {
		return err
	}
	c.rep.Responses = append(c.rep.Responses, status(resp))
	if status(resp)[0] != '2' {
		ack := sipua.Msg{Start: "ACK " + c.to + " SIP/2.0", Hdrs: [][2]string{inv.Hdrs[0], inv.Hdrs[1], inv.Hdrs[2], inv.Hdrs[3],
			{"to", resp.Get("to")}, {"call-id", c.rep.CallID}, {"cseq", "1 ACK"}}}
		return errors.Join(c.send(ack), fmt.Errorf("the INVITE got %s", status(resp)))
	}
	c.rep.Answered = time.Now().UnixNano()
	var route [][2]string
	for _, v := range resp.All("record-route") {
		for r := range strings.SplitSeq(v, ",") {
			route = append(route, [2]string{"route", strings.TrimSpace(r)})
		}
	}
	slices.Reverse(route)
	request := func(method string, n int) sipua.Msg {
		h := append([][2]string{{"via", c.branch()}, {"max-forwards", "70"}}, route...)
		return sipua.Msg{Start: method + " " + uri(resp.Get("contact")) + " SIP/2.0", Hdrs: append(h, [2]string{"from", from},
			[2]string{"to", resp.Get("to")}, [2]string{"call-id", c.rep.CallID}, [2]string{"cseq", fmt.Sprint(n, " ", method)})}
	}
	s, err := sipmsg.ParseSDP([]byte(resp.Body))
	if err != nil || s.Audio == nil {
		return fmt.Errorf("no audio in the answer: %w", err)
	}
	relay := netip.AddrPortFrom(s.ConnAddr, s.Audio.Port)
	c.mu.Lock()
	c.relay, c.rep.Relay = relay, relay.String()
	c.mu.Unlock()
	ack := request("ACK", 1)
	if err := c.send(ack); err != nil {
		return err
	}

	talking, hush := context.WithCancel(ctx)
	var talk sync.WaitGroup
	talk.Go(func() { c.talk(talking, relay) })
	c.stay(ack)
	hush()
	talk.Wait()
	if c.rep.PeerBye != 0 {
		return nil
	}
	c.rep.Bye = time.Now().UnixNano()
	resp, err = c.ask(request("BYE", 2), "BYE", 10*time.Second, func(string) {})
	if err != nil {
		return err
	}
	c.rep.ByeReply, c.rep.ByeDone = status(resp), time.Now().UnixNano()
	return nil
}

// stay keeps the call up for c.length, or without one until 150 ms after the
// 30th packet of the reply to the first interruption, for 8 s at most. It
// ends when the peer hangs up, and acknowledges a 2xx that comes again.
func (c *caller) stay(ack sipua.Msg) {
	limit := time.After(cmp.Or(c.length, 8*time.Second))
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case m := <-c.msgs:
			if strings.HasPrefix(m.Start, "BYE ") {
				return
			}
			if s := status(m); strings.HasPrefix(s, "2") && strings.HasSuffix(m.Get("cseq"), " INVITE") {
				_ = c.send(ack)
			}
		case <-limit:
			return
		case <-tick.C:
			if c.length == 0 && c.heardTwo() {
				return
			}
		}
	}
}

// replyFrames is the length of the gateway's default tone in packets.
const replyFrames = 30

// interruptions returns the runs of loud packets that were sent with one SSRC
// and no gap.
func (r *report) interruptions() [][]sent {
	var runs [][]sent
	var last sent
	for _, p := range r.Sent {
		if p.Loud && (!last.Loud || p.SSRC != last.SSRC || p.Seq != last.Seq+1) {
			runs = append(runs, nil)
		}
		if p.Loud {
			runs[len(runs)-1] = append(runs[len(runs)-1], p)
		}
		last = p
	}
	return runs
}

// secondReply counts the packets of the reply to the first interruption, one
// that came twice once. Its marker comes after the three loud packets that
// interrupt the gateway and before the next interruption, and is newer than the
// first packet. All replies have one SSRC, and the timestamps of each have no
// gap.
func (r *report) secondReply() int {
	loud := r.interruptions()
	if len(r.Got) == 0 || len(loud) == 0 || len(loud[0]) < 3 {
		return 0
	}
	// What came between the two interruptions. The marker may come late.
	var between []got
	for _, g := range r.Got {
		if g.SSRC == r.Got[0].SSRC && int16(g.Seq-r.Got[0].Seq) > 0 && g.At >= loud[0][2].At && (len(loud) == 1 || g.At < loud[1][0].At) {
			between = append(between, g)
		}
	}
	marker := slices.IndexFunc(between, func(g got) bool { return g.Marker })
	if marker < 0 {
		return 0
	}
	start, seen := between[marker], map[uint16]bool{}
	for _, g := range between {
		if g.Marker && g.Seq != start.Seq {
			break
		}
		if g.TS-start.TS == uint32(g.Seq-start.Seq)*inject.Samples {
			seen[g.Seq] = true
		}
	}
	return len(seen)
}

// judge returns what was wrong with a call that was hung up. Every call has to
// have sent all its RTP packets and got a 200 to its BYE. Its audio has to come
// from the relay and to be a tone of the gateway's replies, 660 or 880 Hz, with
// replyFrames packets of the reply to its first interruption. One with c.reseed
// has to have sent the second one from another SSRC and needs silence from then
// on for at least 1 s, since the gateway takes only the first SSRC. Any other
// with c.length needs new packets of the replies until its end, without a gap
// of over 1 s, unless c.lost.
func (c *caller) judge() error {
	if c.rep.PeerBye != 0 {
		return errors.New("the peer hung up")
	}
	if c.rep.Unsent != 0 {
		return fmt.Errorf("%d RTP packets could not be sent", c.rep.Unsent)
	}
	if !strings.HasPrefix(c.rep.ByeReply, "200 ") {
		return fmt.Errorf("the BYE got %q, want a 200", c.rep.ByeReply)
	}
	if c.rep.Strangers != 0 {
		return fmt.Errorf("got %d packets from elsewhere than the relay", c.rep.Strangers)
	}
	for _, g := range c.rep.Got {
		if g.Tone != "660" && g.Tone != "880" {
			return fmt.Errorf("packet %d has the tone %q, not that of a reply", g.Seq, g.Tone)
		}
	}
	if second := c.rep.secondReply(); second < replyFrames {
		return fmt.Errorf("heard %d packets of the reply to the first interruption, want %d", second, replyFrames)
	}
	if c.reseed {
		loud := c.rep.interruptions()
		if len(loud) < 2 || len(loud[1]) < 3 || loud[1][0].SSRC == loud[0][0].SSRC {
			return errors.New("no interruption from another SSRC")
		}
		if late := c.rep.Got[len(c.rep.Got)-1].At - loud[1][0].At; late > 0 {
			return fmt.Errorf("heard a packet %s after the change of the SSRC", time.Duration(late))
		}
		if quiet := time.Duration(c.rep.Bye - loud[1][2].At); quiet < time.Second {
			return fmt.Errorf("hung up %s after the interruption from another SSRC, want 1s at least", quiet)
		}
		return nil
	}
	if c.length == 0 || c.lost {
		return nil
	}
	last := c.rep.Answered
	for _, at := range append(c.rep.sound(), c.rep.Bye) {
		if gap := time.Duration(at - last); gap > time.Second {
			return fmt.Errorf("heard nothing for %s, from %s after the answer on", gap, time.Duration(last-c.rep.Answered))
		}
		last = at
	}
	return nil
}

// sound returns when each packet of the replies came, one that came twice
// only once. All replies have the SSRC of the first packet.
func (r *report) sound() []int64 {
	var at []int64
	seen := map[uint32]bool{}
	for _, g := range r.Got {
		if g.SSRC == r.Got[0].SSRC && !seen[g.TS] {
			seen[g.TS] = true
			at = append(at, g.At)
		}
	}
	return at
}

func (c *caller) heardTwo() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(c.rep.Got)
	return n > 0 && time.Now().UnixNano()-c.rep.Got[n-1].At > int64(150*time.Millisecond) && c.rep.secondReply() >= replyFrames
}

// talk sends a frame every 20 ms. An interruption moves the clock of the
// frames to its own first one.
func (c *caller) talk(ctx context.Context, relay netip.AddrPort) {
	var b [10]byte
	_, _ = rand.Read(b[:])
	seq, ts, ssrc := binary.BigEndian.Uint16(b[:]), binary.BigEndian.Uint32(b[2:]), binary.BigEndian.Uint32(b[6:])
	loud, quiet := inject.PCMU(500, 8000, 1)[0], []byte(strings.Repeat("\xff", inject.Samples))
	next, left, turn := time.Now(), 0, 0
	for first := true; ; first = false {
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			return
		case at := <-c.barging:
			timer.Stop()
			next, left, turn = at, 3, turn+1
			if c.reseed && turn == 2 {
				ssrc++
			}
			time.Sleep(time.Until(next))
		case <-timer.C:
		}
		frame := quiet
		if left > 0 {
			frame = loud
		}
		p := inject.Packet(first, seq, ts, ssrc, frame)
		now := time.Now().UnixNano()
		_, err := c.rtp.WriteToUDPAddrPort(p, relay)
		c.mu.Lock()
		if err != nil {
			c.rep.Unsent++
		} else {
			c.rep.Sent = append(c.rep.Sent, sent{now, seq, ssrc, left > 0})
		}
		c.mu.Unlock()
		left = max(left-1, 0)
		seq, ts, next = seq+1, ts+inject.Samples, next.Add(inject.PTime)
	}
}

// interrupt draws an offset from a packet got at after, or from now if that
// is 0, and has talk begin there, unless talk has not begun the last one or
// has ended. c.mu is held.
func (c *caller) interrupt(after int64) {
	b := barge{After: after, OffsetNS: c.rng.Int64N(int64(inject.PTime))}
	b.Due = cmp.Or(after, time.Now().UnixNano()) + b.OffsetNS
	select {
	case c.barging <- time.Unix(0, b.Due):
		c.rep.Barges = append(c.rep.Barges, b)
	default:
	}
}

// hear records the RTP and decides when to interrupt: at packet c.trigger of
// the first reply and, with c.every, that long after the last interruption,
// at the next packet or after 500 ms without one.
func (c *caller) hear() {
	known := tones()
	buf, oob := make([]byte, 2048), make([]byte, 128)
	for {
		_ = c.rtp.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		n, on, _, from, err := c.rtp.ReadMsgUDPAddrPort(buf, oob)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		c.mu.Lock()
		due := c.every > 0 && len(c.rep.Barges) > 0 && time.Now().UnixNano() > c.rep.Barges[len(c.rep.Barges)-1].Due+int64(c.every)
		if err != nil {
			if due && time.Now().UnixNano() > c.rep.Barges[len(c.rep.Barges)-1].Due+int64(c.every+500*time.Millisecond) {
				c.interrupt(0)
			}
			c.mu.Unlock()
			continue
		}
		at := stamp(oob[:on])
		switch {
		case from != c.relay:
			c.rep.Strangers++
		case n < 12 || at == 0:
		default:
			p := buf[:n]
			g := got{At: at, Seq: binary.BigEndian.Uint16(p[2:]), TS: binary.BigEndian.Uint32(p[4:]), SSRC: binary.BigEndian.Uint32(p[8:]),
				Marker: p[1]&0x80 != 0, Tone: cmp.Or(known[string(p[12:])], "other")}
			c.rep.Got = append(c.rep.Got, g)
			c.frames[g.TS] = slices.Clone(p[12:])
			if due || len(c.rep.Barges) == 0 && len(c.rep.Got) == c.trigger {
				c.interrupt(at)
			}
		}
		c.mu.Unlock()
	}
}

// write writes call.json and heard.wav, where time without a packet is zero.
func (c *caller) write() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	b, err := json.Marshal(c.rep)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(c.out, "call.json"), b, 0o644); err != nil || len(c.rep.Got) == 0 {
		return err
	}
	var pcm []int16
	first := c.rep.Got[0].TS
	for ts, f := range c.frames {
		at := int(ts - first)
		if at > 8000*600 {
			continue // before the first, or no time of this call
		}
		if need := at + len(f); need > len(pcm) {
			pcm = append(pcm, make([]int16, need-len(pcm))...)
		}
		copy(pcm[at:], g711.Decode(nil, f))
	}
	return wav.Write(filepath.Join(c.out, "heard.wav"), 8000, pcm)
}

// longTone writes a WAV file of 10 s of the 660 Hz tone, for voice-gateway.
func longTone(path string) error {
	var pcm []int16
	for _, f := range inject.PCMU(660, 8000, 500) {
		pcm = g711.Decode(pcm, f)
	}
	return wav.Write(path, 8000, pcm)
}

// arrived fails unless udps has each packet of r's second interruption on its
// way to gateway.
func (r *report) arrived(udps []capture.UDP, gateway netip.AddrPort) error {
	type packet struct {
		ssrc uint32
		seq  uint16
	}
	there := map[packet]bool{}
	for _, u := range udps {
		if h, _, err := rtp.Parse(u.Payload); err == nil && u.Dst == gateway {
			there[packet{h.SSRC, h.Seq}] = true
		}
	}
	loud := r.interruptions()
	if len(loud) < 2 {
		return errors.New("the call had no second interruption")
	}
	for _, p := range loud[1] {
		if !there[packet{p.SSRC, p.Seq}] {
			return fmt.Errorf("packet %d of SSRC %d did not get to %s", p.Seq, p.SSRC, gateway)
		}
	}
	return nil
}

// checkCapture is arrived for the call.json in dir and the capture in file.
func checkCapture(file, dir, gateway string) error {
	to, err := netip.ParseAddrPort(gateway)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(dir, "call.json"))
	if err != nil {
		return err
	}
	var r report
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	udps, _, err := capture.ReadUDP(file)
	if err != nil {
		return err
	}
	return r.arrived(udps, to)
}

func run() (err error) {
	c := caller{msgs: make(chan sipua.Msg, 64), barging: make(chan time.Time, 1), frames: map[uint32][]byte{}}
	tone := flag.String("long-tone", "", "only write 10 s of the 660 Hz tone to this WAV file")
	captured := flag.String("captured", "", "only check this capture for the second interruption of the call in -out")
	gateway := flag.String("gateway", "", "RTP address of the gateway, for -captured")
	self := flag.String("addr", "", "our SIP address")
	port := flag.Uint("rtp", 4000, "our RTP port")
	proxy := flag.String("proxy", "", "SIP address of the proxy")
	flag.StringVar(&c.to, "to", "", "URI to call")
	flag.StringVar(&c.out, "out", "", "existing directory for the files")
	flag.Uint64Var(&c.rep.Seed, "seed", 1, "seed of the offsets")
	flag.IntVar(&c.rep.Call, "call", 0, "number of the call, which goes into the seed")
	flag.IntVar(&c.trigger, "trigger", 10, "packet of the first reply that the first interruption follows")
	flag.DurationVar(&c.every, "every", 0, "interrupt again that long after the last time")
	flag.BoolVar(&c.reseed, "new-ssrc", false, "send from another SSRC from the second interruption on")
	flag.BoolVar(&c.lost, "lost-relay", false, "the relay is lost during the call, so do not fail without sound at its end")
	flag.DurationVar(&c.length, "for", 0, "how long to stay in the call, or 0 to hang up after the second reply")
	flag.Parse()
	if *tone != "" {
		return longTone(*tone)
	}
	if *captured != "" {
		return checkCapture(*captured, c.out, *gateway)
	}
	if c.self, err = netip.ParseAddrPort(*self); err != nil {
		return err
	}
	if c.proxy, err = netip.ParseAddrPort(*proxy); err != nil {
		return err
	}
	c.rep.Trigger, c.rng = c.trigger, mrand.New(mrand.NewPCG(c.rep.Seed, uint64(c.rep.Call)))
	log, err := os.Create(filepath.Join(c.out, "sip.log"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, log.Close()) }()
	c.log = log
	if c.sip, err = net.ListenUDP("udp4", net.UDPAddrFromAddrPort(c.self)); err != nil {
		return err
	}
	if c.rtp, err = net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(c.self.Addr(), uint16(*port)))); err != nil {
		return err
	}
	if err := stampPackets(c.rtp); err != nil {
		return err
	}
	var readers sync.WaitGroup
	readers.Go(c.listenSIP)
	readers.Go(c.hear)
	err = c.run(context.Background())
	_ = c.sip.Close()
	_ = c.rtp.Close()
	readers.Wait()
	if err == nil {
		err = c.judge()
	}
	return errors.Join(err, c.write())
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "caller:", err)
		os.Exit(1)
	}
}
