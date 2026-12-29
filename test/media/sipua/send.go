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

package sipua

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/inject"
	"github.com/thc1006/dra-voip/test/media/playfile"
)

// A packetConn sends UDP datagrams: a *net.UDPConn, or a test's fake.
type packetConn interface {
	WriteToUDP(b []byte, addr *net.UDPAddr) (int, error)
	LocalAddr() net.Addr
}

// A codec is one of the audio codecs a UA speaks.
type codec struct {
	encode func(int16) byte
	decode func(byte) int16
}

// codecs holds the codecs by their static payload types (RFC 3551).
var codecs = map[int]codec{0: {g711.EncodeULaw, g711.DecodeULaw}, 8: {g711.EncodeALaw, g711.DecodeALaw}}

// A sender sends a UA's play file in PCMU or PCMA, a 20 ms frame per packet, and
// writes a line of rtp-out.tsv for each packet: the time its send began,
// source, destination, SSRC, sequence number, timestamp, payload type,
// marker bit and the payload's SHA-256.
type sender struct {
	conn   packetConn
	play   playfile.Spec
	second []int16 // the second of play that next is in
	ssrc   uint32
	seq    uint16
	ts     uint32
	next   int // the next frame to send
	log    io.Writer
}

func newSender(conn packetConn, play playfile.Spec, log io.Writer) *sender {
	s := &sender{conn: conn, play: play, log: log}
	var b [10]byte
	_, _ = rand.Read(b[:]) // never fails
	s.ssrc, s.seq, s.ts = binary.BigEndian.Uint32(b[:]), binary.BigEndian.Uint16(b[4:]), binary.BigEndian.Uint32(b[6:])
	return s
}

// send sends the next frames to to with payload type pt, the first at start
// and each 20 ms after the one before by the clock, not by the last send,
// until ctx ends or the play file does. The first packet has the marker bit.
func (s *sender) send(ctx context.Context, to *net.UDPAddr, pt int, start time.Time) error {
	encode := codecs[pt].encode
	t := time.NewTimer(time.Until(start))
	defer t.Stop()
	const perSecond = playfile.PeriodSamples / inject.Samples
	for k := 0; s.next < s.play.Seconds*perSecond; k++ {
		i := s.next % perSecond
		if i == 0 {
			s.second = playfile.Second(s.play, s.next/perSecond)
		}
		select {
		case <-t.C:
		case <-ctx.Done():
			return nil
		}
		f := make([]byte, 0, inject.Samples)
		for _, x := range s.second[i*inject.Samples : (i+1)*inject.Samples] {
			f = append(f, encode(x))
		}
		p := inject.Packet(k == 0, s.seq, s.ts, s.ssrc, f)
		p[1] |= byte(pt)
		// Taken before the write, so that no receiver logs the packet earlier.
		at := time.Now()
		_, err := s.conn.WriteToUDP(p, to)
		if errors.Is(err, syscall.EPERM) {
			// conntrack can refuse a first packet that crosses the peer's.
			_, err = s.conn.WriteToUDP(p, to)
		}
		if err != nil {
			return err
		}
		sum := sha256.Sum256(f)
		_, _ = fmt.Fprintf(s.log, "%s\t%s\t%s\t%d\t%d\t%d\t%d\t%t\t%x\n", at.UTC().Format(time.RFC3339Nano),
			s.conn.LocalAddr(), to, s.ssrc, s.seq, s.ts, pt, k == 0, sum)
		s.next, s.seq, s.ts = s.next+1, s.seq+1, s.ts+inject.Samples
		t.Reset(time.Until(start.Add(time.Duration(k+1) * inject.PTime)))
	}
	return nil
}
