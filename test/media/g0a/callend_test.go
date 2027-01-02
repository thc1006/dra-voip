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
	"bytes"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/topology"
)

var (
	sipA   = netip.MustParseAddrPort("10.77.10.21:5060")
	sipKam = netip.MustParseAddrPort("10.77.10.5:5060")
)

// sipMsg is a SIP message; from is the From user, if any, and body an
// optional SDP.
func sipMsg(start, cseq, callID, from, body string) []byte {
	ct := ""
	if body != "" {
		ct = "Content-Type: application/sdp\r\n"
	}
	if from != "" {
		from += "@"
	}
	return fmt.Appendf(nil, "%s\r\nVia: SIP/2.0/UDP 10.77.10.21:5060;branch=z9hG4bK1\r\n"+
		"From: <sip:%s10.77.10.21>;tag=a\r\nTo: <sip:ua-b@10.77.10.22>\r\nCall-ID: %s\r\nCSeq: %s\r\n%s"+
		"Content-Length: %d\r\n\r\n%s", start, from, callID, cseq, ct, len(body), body)
}

// pcapFile is a growing Ethernet pcap whose packets are 20 ms apart.
type pcapFile struct {
	t    *testing.T
	path string
	f    *os.File
	w    *pcapgo.Writer
	at   time.Time
}

func newPcapFile(t *testing.T) *pcapFile {
	t.Helper()
	return newPcapFileAt(t, filepath.Join(t.TempDir(), "bridge.pcap"))
}

func newPcapFileAt(t *testing.T, path string) *pcapFile {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	w := pcapgo.NewWriter(f)
	if err := w.WriteFileHeader(262144, layers.LinkTypeEthernet); err != nil { // tcpdump -s 0
		t.Fatal(err)
	}
	return &pcapFile{t: t, path: path, f: f, w: w, at: time.Unix(1764806400, 0)}
}

// ipFrame writes an Ethernet frame around an IPv4 packet.
func (p *pcapFile) ipFrame(ip []byte) {
	eth := append([]byte{2, 0, 0, 0, 0, 2, 2, 0, 0, 0, 0, 1, 0x08, 0x00}, ip...)
	p.at = p.at.Add(20 * time.Millisecond)
	ci := gopacket.CaptureInfo{Timestamp: p.at, CaptureLength: len(eth), Length: len(eth)}
	if err := p.w.WritePacket(ci, eth); err != nil {
		p.t.Error(err)
	}
}

// udp writes one unfragmented IPv4 UDP datagram.
func (p *pcapFile) udp(src, dst netip.AddrPort, payload []byte) {
	ip := &layers.IPv4{Version: 4, IHL: 5, TTL: 64, Protocol: layers.IPProtocolUDP, SrcIP: src.Addr().AsSlice(), DstIP: dst.Addr().AsSlice()}
	u := &layers.UDP{SrcPort: layers.UDPPort(src.Port()), DstPort: layers.UDPPort(dst.Port())}
	if err := u.SetNetworkLayerForChecksum(ip); err != nil {
		p.t.Fatal(err)
	}
	buf := gopacket.NewSerializeBuffer()
	opts := gopacket.SerializeOptions{FixLengths: true, ComputeChecksums: true}
	if err := gopacket.SerializeLayers(buf, opts, ip, u, gopacket.Payload(payload)); err != nil {
		p.t.Error(err)
	}
	p.ipFrame(buf.Bytes())
}

// call writes ua-a's side of a call up to the BYE.
func (p *pcapFile) call() {
	p.udp(sipA, sipKam, sipMsg("INVITE sip:ua-b@10.77.10.22 SIP/2.0", "1 INVITE", "c1", "ua-a", "v=0\r\n"))
	p.udp(sipKam, sipA, sipMsg("SIP/2.0 100 Trying", "1 INVITE", "c1", "ua-a", ""))
	p.udp(sipKam, sipA, sipMsg("SIP/2.0 200 OK", "1 INVITE", "c1", "ua-a", "v=0\r\n"))
	p.udp(sipA, sipKam, sipMsg("ACK sip:ua-b@10.77.10.22 SIP/2.0", "1 ACK", "c1", "ua-a", ""))
	p.udp(sipA, sipKam, sipMsg("BYE sip:ua-b@10.77.10.22 SIP/2.0", "2 BYE", "c1", "ua-a", ""))
}

func (p *pcapFile) byeOK() {
	p.udp(sipKam, sipA, sipMsg("SIP/2.0 200 OK", "2 BYE", "c1", "ua-a", ""))
}

func TestWaitCallEndBye(t *testing.T) {
	p := newPcapFile(t)
	p.call()
	p.byeOK()
	if _, err := WaitCallEnd(t.Context(), p.path, sipA, nil, 5*time.Second); err != nil {
		t.Error(err)
	}
}

// The callee hangs up: the call ends with the caller's 200 to that BYE, or
// with the one to its own if the callee's does not reach it.
func TestWaitCalleeBye(t *testing.T) {
	p := newPcapFile(t)
	p.udp(sipA, sipKam, sipMsg("INVITE sip:ua-b@10.77.10.22 SIP/2.0", "1 INVITE", "c1", "ua-a", "v=0\r\n"))
	p.udp(sipKam, sipA, sipMsg("SIP/2.0 200 OK", "1 INVITE", "c1", "ua-a", "v=0\r\n"))
	p.udp(sipKam, sipA, sipMsg("BYE sip:ua-a@10.77.10.21 SIP/2.0", "7 BYE", "c1", "ua-b", ""))
	p.udp(sipA, sipKam, sipMsg("SIP/2.0 481 Call/Transaction Does Not Exist", "7 BYE", "c1", "ua-b", ""))
	_, err := WaitCalleeBye(t.Context(), p.path, sipA, nil, 300*time.Millisecond)
	wantErr(t, err, "no 200 for the BYE")
	p.udp(sipA, sipKam, sipMsg("SIP/2.0 200 OK", "7 BYE", "c1", "ua-b", ""))
	if end, err := WaitCalleeBye(t.Context(), p.path, sipA, nil, 5*time.Second); err != nil || !end.Equal(p.at) {
		t.Errorf("WaitCalleeBye = %v, %v; want %v", end, err, p.at)
	}
	_, err = WaitCallEnd(t.Context(), p.path, sipA, nil, 300*time.Millisecond)
	wantErr(t, err, "no 200 for the BYE")

	p = newPcapFile(t)
	p.call()
	p.byeOK()
	if end, err := WaitCalleeBye(t.Context(), p.path, sipA, nil, 5*time.Second); err != nil || !end.Equal(p.at) {
		t.Errorf("WaitCalleeBye of the caller's own BYE = %v, %v; want %v", end, err, p.at)
	}
}

func TestWaitCallEndThisBye(t *testing.T) {
	p := newPcapFile(t)
	inv, bye := "INVITE sip:ua-b@10.77.10.22 SIP/2.0", "BYE sip:ua-b@10.77.10.22 SIP/2.0"
	p.udp(sipA, sipKam, sipMsg(inv, "1 INVITE", "c1", "ua-a", "v=0\r\n"))
	p.udp(sipKam, sipA, sipMsg("SIP/2.0 200 OK", "1 INVITE", "c1", "ua-a", "v=0\r\n"))
	// None of these answers the caller's BYE: one comes before the BYE, one
	// is of another call, one has another CSeq. Nor do the rejections of
	// another call's INVITE and of a re-INVITE end the call.
	p.udp(sipKam, sipA, sipMsg("SIP/2.0 200 OK", "2 BYE", "c1", "ua-a", ""))
	p.udp(sipA, sipKam, sipMsg(bye, "2 BYE", "c1", "ua-a", ""))
	p.udp(sipKam, sipA, sipMsg("SIP/2.0 200 OK", "2 BYE", "c2", "ua-a", ""))
	p.udp(sipKam, sipA, sipMsg("SIP/2.0 200 OK", "3 BYE", "c1", "ua-a", ""))
	p.udp(sipKam, sipA, sipMsg("SIP/2.0 486 Busy Here", "1 INVITE", "c2", "ua-a", ""))
	p.udp(sipKam, sipA, sipMsg("SIP/2.0 488 Not Acceptable Here", "5 INVITE", "c1", "ua-a", ""))
	_, err := WaitCallEnd(t.Context(), p.path, sipA, nil, 300*time.Millisecond)
	wantErr(t, err, "no 200 for the BYE")

	// The BYE is retransmitted, then answered.
	p.udp(sipA, sipKam, sipMsg(bye, "2 BYE", "c1", "ua-a", ""))
	p.byeOK()
	if _, err := WaitCallEnd(t.Context(), p.path, sipA, nil, 5*time.Second); err != nil {
		t.Error(err)
	}
}

func TestWaitCallEndRejected(t *testing.T) {
	p := newPcapFile(t)
	p.udp(sipA, sipKam, sipMsg("INVITE sip:ua-b@10.77.10.22 SIP/2.0", "1 INVITE", "c1", "ua-a", "v=0\r\n"))
	p.udp(sipKam, sipA, sipMsg("SIP/2.0 403 No Media Set", "1 INVITE", "c1", "ua-a", ""))
	start := time.Now()
	_, err := WaitCallEnd(t.Context(), p.path, sipA, nil, 5*time.Second)
	wantErr(t, err, "403")
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v, want it before the timeout", d)
	}
}

// A registrar challenges the caller's INVITE, which pjsua then sends again
// with credentials and the next CSeq.
func TestWaitCallEndChallenged(t *testing.T) {
	const inv, challenge = "INVITE sip:ua-b@10.77.10.22 SIP/2.0", "SIP/2.0 407 Proxy Authentication Required"
	p := newPcapFile(t)
	p.udp(sipA, sipKam, sipMsg(inv, "1 INVITE", "c1", "ua-a", "v=0\r\n"))
	p.udp(sipKam, sipA, sipMsg(challenge, "1 INVITE", "c1", "ua-a", ""))
	// Both sent again: not the retry.
	p.udp(sipA, sipKam, sipMsg(inv, "1 INVITE", "c1", "ua-a", "v=0\r\n"))
	p.udp(sipKam, sipA, sipMsg(challenge, "1 INVITE", "c1", "ua-a", ""))
	_, err := WaitCallEnd(t.Context(), p.path, sipA, nil, 300*time.Millisecond)
	wantErr(t, err, "no 200 for the BYE", "407")

	p.udp(sipA, sipKam, sipMsg(inv, "2 INVITE", "c1", "ua-a", "v=0\r\n"))
	p.udp(sipKam, sipA, sipMsg(challenge, "1 INVITE", "c1", "ua-a", "")) // retransmitted
	p.udp(sipKam, sipA, sipMsg("SIP/2.0 200 OK", "2 INVITE", "c1", "ua-a", "v=0\r\n"))
	// A re-INVITE is no retry either, and its rejection does not end the call.
	p.udp(sipA, sipKam, sipMsg(inv, "3 INVITE", "c1", "ua-a", "v=0\r\n"))
	p.udp(sipKam, sipA, sipMsg("SIP/2.0 488 Not Acceptable Here", "3 INVITE", "c1", "ua-a", ""))
	p.udp(sipA, sipKam, sipMsg("BYE sip:ua-b@10.77.10.22 SIP/2.0", "4 BYE", "c1", "ua-a", ""))
	p.udp(sipKam, sipA, sipMsg("SIP/2.0 200 OK", "4 BYE", "c1", "ua-a", ""))
	if _, err := WaitCallEnd(t.Context(), p.path, sipA, nil, 5*time.Second); err != nil {
		t.Error(err)
	}

	// A second challenge refuses the credentials.
	p = newPcapFile(t)
	for _, cseq := range []string{"1 INVITE", "2 INVITE"} {
		p.udp(sipA, sipKam, sipMsg(inv, cseq, "c1", "ua-a", "v=0\r\n"))
		p.udp(sipKam, sipA, sipMsg(challenge, cseq, "c1", "ua-a", ""))
	}
	start := time.Now()
	_, err = WaitCallEnd(t.Context(), p.path, sipA, nil, 5*time.Second)
	wantErr(t, err, "the INVITE got 407")
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v, want it before the timeout", d)
	}
}

// Each call that the caller places may be challenged once, whatever became
// of the one before it.
func TestWaitCallEndChallengedAnother(t *testing.T) {
	const inv, challenge = "INVITE sip:ua-b@10.77.10.22 SIP/2.0", "SIP/2.0 407 Proxy Authentication Required"
	p := newPcapFile(t)
	for _, id := range []string{"c0", "c1"} {
		p.udp(sipA, sipKam, sipMsg(inv, "1 INVITE", id, "ua-a", "v=0\r\n"))
		p.udp(sipKam, sipA, sipMsg(challenge, "1 INVITE", id, "ua-a", ""))
		p.udp(sipA, sipKam, sipMsg(inv, "2 INVITE", id, "ua-a", "v=0\r\n"))
	}
	p.udp(sipKam, sipA, sipMsg("SIP/2.0 200 OK", "2 INVITE", "c1", "ua-a", "v=0\r\n"))
	p.udp(sipA, sipKam, sipMsg("BYE sip:ua-b@10.77.10.22 SIP/2.0", "3 BYE", "c1", "ua-a", ""))
	p.udp(sipKam, sipA, sipMsg("SIP/2.0 200 OK", "3 BYE", "c1", "ua-a", ""))
	if end, err := WaitCallEnd(t.Context(), p.path, sipA, nil, 5*time.Second); err != nil || !end.Equal(p.at) {
		t.Errorf("WaitCallEnd = %v, %v; want %v", end, err, p.at)
	}

	// The error of the last call does not name the challenge of c0.
	p = newPcapFile(t)
	p.udp(sipA, sipKam, sipMsg(inv, "1 INVITE", "c0", "ua-a", "v=0\r\n"))
	p.udp(sipKam, sipA, sipMsg(challenge, "1 INVITE", "c0", "ua-a", ""))
	p.udp(sipA, sipKam, sipMsg(inv, "1 INVITE", "c1", "ua-a", "v=0\r\n"))
	if _, err := WaitCallEnd(t.Context(), p.path, sipA, nil, 300*time.Millisecond); err == nil || strings.Contains(err.Error(), "407") {
		t.Errorf("WaitCallEnd = %v, want an error without c0's 407", err)
	}
}

// ua-a gives up call c0 before c1 and tries c2 during it. The times and
// the end are c1's.
func TestCallAfterAnother(t *testing.T) {
	p := newPcapFile(t)
	inv := "INVITE sip:ua-b@10.77.10.22 SIP/2.0"
	p.udp(sipA, sipKam, sipMsg(inv, "1 INVITE", "c0", "ua-a", "v=0\r\n"))
	p.udp(sipKam, sipB, sipMsg(inv, "1 INVITE", "c0", "ua-a", "v=0\r\n"))
	p.udp(sipB, sipKam, sipMsg("SIP/2.0 487 Request Terminated", "1 INVITE", "c0", "ua-a", ""))
	p.udp(sipKam, sipB, sipMsg("ACK sip:ua-b@10.77.10.22 SIP/2.0", "1 ACK", "c0", "ua-a", ""))
	p.udp(sipKam, sipA, sipMsg("SIP/2.0 487 Request Terminated", "1 INVITE", "c0", "ua-a", ""))
	start := p.at.Add(20 * time.Millisecond)
	p.udp(sipA, sipKam, sipMsg(inv, "1 INVITE", "c1", "ua-a", "v=0\r\n"))
	p.udp(sipKam, sipB, sipMsg(inv, "1 INVITE", "c1", "ua-a", "v=0\r\n"))
	p.udp(sipKam, sipB, sipMsg("ACK sip:ua-b@10.77.10.22 SIP/2.0", "1 ACK", "c1", "ua-a", ""))
	connect := p.at
	p.udp(sipKam, sipA, sipMsg("SIP/2.0 200 OK", "1 INVITE", "c1", "ua-a", "v=0\r\n"))
	p.udp(sipA, sipKam, sipMsg(inv, "1 INVITE", "c2", "ua-a", "v=0\r\n"))
	p.udp(sipA, sipKam, sipMsg("BYE sip:ua-b@10.77.10.22 SIP/2.0", "2 BYE", "c1", "ua-a", ""))
	bye := p.at
	p.byeOK()
	if at, err := WaitConnect(t.Context(), p.path, sipB, nil, time.Second); err != nil || !at.Equal(connect) {
		t.Errorf("WaitConnect = %v, %v; want %v", at, err, connect)
	}
	if end, err := WaitCallEnd(t.Context(), p.path, sipA, nil, time.Second); err != nil || !end.Equal(p.at) {
		t.Errorf("WaitCallEnd = %v, %v; want %v", end, err, p.at)
	}
	udps, _, err := capture.ReadUDP(p.path)
	if err != nil {
		t.Fatal(err)
	}
	if s, c, e, _ := CallTimes(udps, topology.G0a(), m01); !s.Equal(start) || !c.Equal(connect) || !e.Equal(bye) {
		t.Errorf("CallTimes = %v, %v, %v; want %v, %v, %v", s, c, e, start, connect, bye)
	}
	if m := callerInvite(udps, sipA, sipKam); m == nil || m.m.CallID != "c1" {
		t.Errorf("callerInvite = %+v, want c1's", m)
	}
}

func TestWaitCallEndTime(t *testing.T) {
	p := newPcapFile(t)
	t0 := p.at
	p.call()
	p.at = t0.Add(5*time.Second - 20*time.Millisecond) // the next frame is 20 ms later
	p.byeOK()
	end, err := WaitCallEnd(t.Context(), p.path, sipA, nil, 5*time.Second)
	if want := t0.Add(5 * time.Second); err != nil || !end.Equal(want) {
		t.Errorf("WaitCallEnd = %v, %v; want %v", end, err, want)
	}

	p = newPcapFile(t)
	p.udp(sipA, sipKam, sipMsg("INVITE sip:ua-b@10.77.10.22 SIP/2.0", "1 INVITE", "c1", "ua-a", "v=0\r\n"))
	p.udp(sipKam, sipA, sipMsg("SIP/2.0 403 No Media Set", "1 INVITE", "c1", "ua-a", ""))
	if end, err := WaitCallEnd(t.Context(), p.path, sipA, nil, 5*time.Second); err == nil || !end.IsZero() {
		t.Errorf("WaitCallEnd = %v, %v after a 403; want the zero time and an error", end, err)
	}
}

func TestWaitCallEndFragmented(t *testing.T) {
	// The 200 for the BYE is fragmented, and its fragments reach the file
	// in two polls.
	p := newPcapFile(t)
	p.call()
	body := strings.Repeat("x", 3000)
	ok := sipMsg("SIP/2.0 200 OK", "2 BYE", "c1", "ua-a", "")
	ok = append(bytes.Replace(ok, []byte("Content-Length: 0\r\n\r\n"), fmt.Appendf(nil, "Content-Type: text/plain\r\nContent-Length: %d\r\n\r\n", len(body)), 1), body...)
	frags := fragments(t, sipKam, sipA, ok, 1500)
	p.ipFrame(frags[0])
	done := make(chan error)
	go func() {
		_, err := WaitCallEnd(t.Context(), p.path, sipA, nil, 3*time.Second)
		done <- err
	}()
	time.Sleep(500 * time.Millisecond) //nolint:forbidigo // the other fragments come in a later poll
	for _, f := range frags[1:] {
		p.ipFrame(f)
	}
	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestWaitCallEndCaptureEnded(t *testing.T) {
	ended := make(chan struct{})
	close(ended)
	p := newPcapFile(t)
	p.call()
	start := time.Now()
	_, err := WaitCallEnd(t.Context(), p.path, sipA, ended, 5*time.Second)
	wantErr(t, err, "no 200 for the BYE", "capture ended")
	if took := time.Since(start); took > time.Second {
		t.Errorf("took %v, want it at once", took)
	}
	// The 200 in the capture's last bytes still counts.
	p.byeOK()
	if _, err := WaitCallEnd(t.Context(), p.path, sipA, ended, 5*time.Second); err != nil {
		t.Error(err)
	}
}

func TestWaitCallEndEndedNoHeader(t *testing.T) {
	// tcpdump ended before it wrote the pcap header.
	path := filepath.Join(t.TempDir(), "bridge.pcap")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	close(ended)
	start := time.Now()
	_, err := WaitCallEnd(t.Context(), path, sipA, ended, 5*time.Second)
	wantErr(t, err, "capture ended")
	if took := time.Since(start); took > time.Second {
		t.Errorf("took %v, want it at once", took)
	}
}

func TestWaitCallEndEndsDuringRead(t *testing.T) {
	// The capture ends, with the 200 in its last bytes, during a read: the
	// end must be seen before the read, so the next read takes the 200.
	p := newPcapFile(t)
	p.call()
	ended := make(chan struct{})
	first := true
	readNext = func(f *capture.Follower) ([]capture.UDP, capture.Stats, error) {
		udps, st, err := f.Read()
		if first {
			first = false
			p.byeOK()
			close(ended)
		}
		return udps, st, err
	}
	t.Cleanup(func() { readNext = (*capture.Follower).Read })
	if _, err := WaitCallEnd(t.Context(), p.path, sipA, ended, 5*time.Second); err != nil {
		t.Error(err)
	}
}

func TestWaitCallEndTimeout(t *testing.T) {
	p := newPcapFile(t)
	p.call()
	_, err := WaitCallEnd(t.Context(), p.path, sipA, nil, 300*time.Millisecond)
	wantErr(t, err, "no 200 for the BYE")
}

func TestWaitCallEndGrowing(t *testing.T) {
	p := newPcapFile(t)
	p.call()
	go func() {
		time.Sleep(100 * time.Millisecond) //nolint:forbidigo // the BYE comes after the first read
		p.byeOK()
	}()
	if _, err := WaitCallEnd(t.Context(), p.path, sipA, nil, 5*time.Second); err != nil {
		t.Error(err)
	}
}

func TestWaitCallEndReadsOnce(t *testing.T) {
	var offs []int64
	total := 0
	readNext = func(f *capture.Follower) ([]capture.UDP, capture.Stats, error) {
		offs = append(offs, f.Offset())
		udps, st, err := f.Read()
		total += len(udps)
		return udps, st, err
	}
	t.Cleanup(func() { readNext = (*capture.Follower).Read })

	p := newPcapFile(t)
	for i := range 1000 {
		p.udp(netip.MustParseAddrPort("10.77.10.11:20000"), netip.MustParseAddrPort("10.77.10.21:4000"), []byte{byte(i)})
	}
	p.call()
	done := make(chan error)
	go func() {
		_, err := WaitCallEnd(t.Context(), p.path, sipA, nil, 5*time.Second)
		done <- err
	}()
	time.Sleep(500 * time.Millisecond) //nolint:forbidigo // the BYE comes after the first read
	p.byeOK()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(offs) < 3 || offs[0] != 0 || total != 1006 {
		t.Fatalf("offsets %v, %d datagrams in all; want several reads, each record once", offs, total)
	}
	for i := 1; i < len(offs); i++ {
		if offs[i] <= 0 || offs[i] < offs[i-1] {
			t.Errorf("offsets %v: read %d went back", offs, i)
		}
	}
}

func TestConnectFromACK(t *testing.T) {
	sipB := netip.MustParseAddrPort("10.77.10.22:5060")
	p := newPcapFile(t)
	p.udp(sipKam, sipB, sipMsg("INVITE sip:ua-b@10.77.10.22 SIP/2.0", "7 INVITE", "c2", "ua-a", "v=0\r\n"))
	p.udp(sipB, sipKam, sipMsg("SIP/2.0 200 OK", "7 INVITE", "c2", "ua-a", "v=0\r\n"))
	// An ACK of another call, and one to the caller, do not connect it.
	p.udp(sipKam, sipB, sipMsg("ACK sip:ua-b@10.77.10.22 SIP/2.0", "7 ACK", "c3", "ua-a", ""))
	p.udp(sipA, sipKam, sipMsg("ACK sip:ua-b@10.77.10.22 SIP/2.0", "7 ACK", "c2", "ua-a", ""))
	var want time.Time
	reads := 0
	readNext = func(f *capture.Follower) ([]capture.UDP, capture.Stats, error) {
		udps, st, err := f.Read()
		if reads++; reads == 1 {
			p.udp(sipKam, sipB, sipMsg("ACK sip:ua-b@10.77.10.22 SIP/2.0", "7 ACK", "c2", "ua-a", ""))
			want = p.at
		}
		return udps, st, err
	}
	t.Cleanup(func() { readNext = (*capture.Follower).Read })
	got, err := WaitConnect(t.Context(), p.path, sipB, nil, 5*time.Second)
	if err != nil || !got.Equal(want) || reads < 2 {
		t.Errorf("WaitConnect = %v, %v after %d reads; want the ACK's time %v from the second read", got, err, reads, want)
	}
}

func TestConnectCaptureEnded(t *testing.T) {
	p := newPcapFile(t)
	p.call()
	ended := make(chan struct{})
	close(ended)
	_, err := WaitConnect(t.Context(), p.path, netip.MustParseAddrPort("10.77.10.22:5060"), ended, 5*time.Second)
	wantErr(t, err, "got no ACK", "capture ended")
}

func TestCallerInvite(t *testing.T) {
	p := newPcapFile(t)
	// A request the caller sends elsewhere is not its INVITE to Kamailio.
	p.udp(sipA, netip.MustParseAddrPort("10.77.10.22:5060"), sipMsg("INVITE sip:ua-b@10.77.10.22 SIP/2.0", "1 INVITE", "c0", "ua-a", "v=0\r\n"))
	p.udp(sipA, sipKam, sipMsg("INVITE sip:ua-b@10.77.10.22 SIP/2.0", "1 INVITE", "c1", "ua-a", "v=0\r\n"))
	inv, err := CallerInvite(t.Context(), p.path, topology.G0a(), m01, nil)
	if err != nil || inv.CallID != "c1" || string(inv.Body) != "v=0\r\n" {
		t.Errorf("CallerInvite = Call-ID %q, body %q, %v; want c1's", inv.CallID, inv.Body, err)
	}
	ended := make(chan struct{})
	close(ended)
	if _, err := CallerInvite(t.Context(), newPcapFile(t).path, topology.G0a(), m01, ended); err == nil {
		t.Error("CallerInvite of a capture without one: no error")
	}
}
