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
	"fmt"
	"io"
	"net"
	"time"

	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/inject"
	"github.com/thc1006/dra-voip/test/media/playfile"
)

// A packetConn sends UDP datagrams: a *net.UDPConn, or a test's slow one.
type packetConn interface {
	WriteToUDP(b []byte, addr *net.UDPAddr) (int, error)
	LocalAddr() net.Addr
}

// A sender sends a UA's play file as PCMU, a 20 ms frame per packet, and
// writes a line of rtp-out.tsv for each packet: the time its send began,
// source, destination, SSRC, sequence number, timestamp, payload type,
// marker bit and the payload's SHA-256.
type sender struct {
	conn   packetConn
	frames [][]byte
	ssrc   uint32
	seq    uint16
	ts     uint32
	next   int // the next frame to send
	log    io.Writer
}

func newSender(conn packetConn, play playfile.Spec, log io.Writer) *sender {
	pcmu := g711.Encode(nil, playfile.Build(play))
	s := &sender{conn: conn, log: log}
	for i := 0; i+inject.Samples <= len(pcmu); i += inject.Samples {
		s.frames = append(s.frames, pcmu[i:i+inject.Samples])
	}
	var b [10]byte
	_, _ = rand.Read(b[:]) // never fails
	s.ssrc, s.seq, s.ts = binary.BigEndian.Uint32(b[:]), binary.BigEndian.Uint16(b[4:]), binary.BigEndian.Uint32(b[6:])
	return s
}

// send sends the next frames to to, the first at start and each 20 ms
// after the one before by the clock, not by the last send, until ctx ends
// or the play file does. The first packet has the marker bit.
func (s *sender) send(ctx context.Context, to *net.UDPAddr, start time.Time) error {
	t := time.NewTimer(time.Until(start))
	defer t.Stop()
	for k := 0; s.next < len(s.frames); k++ {
		select {
		case <-t.C:
		case <-ctx.Done():
			return nil
		}
		f := s.frames[s.next]
		p := inject.Packet(k == 0, s.seq, s.ts, s.ssrc, f)
		// Taken before the write, so that no receiver logs the packet earlier.
		at := time.Now()
		if _, err := s.conn.WriteToUDP(p, to); err != nil {
			return err
		}
		sum := sha256.Sum256(f)
		_, _ = fmt.Fprintf(s.log, "%s\t%s\t%s\t%d\t%d\t%d\t0\t%t\t%x\n", at.UTC().Format(time.RFC3339Nano),
			s.conn.LocalAddr(), to, s.ssrc, s.seq, s.ts, k == 0, sum)
		s.next, s.seq, s.ts = s.next+1, s.seq+1, s.ts+inject.Samples
		t.Reset(time.Until(start.Add(time.Duration(k+1) * inject.PTime)))
	}
	return nil
}
