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

// Package inject builds and paces the RTP the G0 lab injects into a call.
package inject

import (
	"context"
	"encoding/binary"
	"time"

	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/tone"
)

const (
	// PTime is the packet time of every G0 stream, 160 samples at 8 kHz.
	PTime   = 20 * time.Millisecond
	Samples = 160
)

// Packet returns an RTP packet of PCMU, payload type 0.
func Packet(marker bool, seq uint16, ts, ssrc uint32, payload []byte) []byte {
	p := make([]byte, 12, 12+len(payload))
	p[0] = 0x80 // version 2
	if marker {
		p[1] = 0x80
	}
	binary.BigEndian.PutUint16(p[2:], seq)
	binary.BigEndian.PutUint32(p[4:], ts)
	binary.BigEndian.PutUint32(p[8:], ssrc)
	return append(p, payload...)
}

// PCMU returns n payloads of 20 ms of PCMU, a sine at freq with the given
// peak that runs on from one payload to the next.
func PCMU(freq, amplitude float64, n int) [][]byte {
	s := g711.Encode(nil, tone.Sine(freq, amplitude, 0, 8000, n*Samples))
	out := make([][]byte, n)
	for i := range out {
		out[i] = s[i*Samples : (i+1)*Samples]
	}
	return out
}

// Sender sends packets 20 ms apart; tests replace its clock.
type Sender struct {
	Now   func() time.Time
	Sleep func(time.Duration)
	Send  func([]byte) error
}

// NewSender returns a Sender on the real clock.
func NewSender(send func([]byte) error) Sender {
	return Sender{Now: time.Now, Sleep: time.Sleep, Send: send}
}

// Stream sends pkts in order, each 20 ms after the time read right before
// the previous send. It never sends early to make up for a late send: a
// burst would let a foreign source through pjsua's switch, which takes 10
// packets from it with none from the current source in between. sent gets
// each packet's index and that read.
func (s Sender) Stream(ctx context.Context, pkts [][]byte, sent func(int, time.Time)) error {
	var last time.Time
	for i, p := range pkts {
		if i > 0 {
			if d := last.Add(PTime).Sub(s.Now()); d > 0 {
				s.Sleep(d)
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		last = s.Now()
		if err := s.Send(p); err != nil {
			return err
		}
		sent(i, last)
	}
	return nil
}
