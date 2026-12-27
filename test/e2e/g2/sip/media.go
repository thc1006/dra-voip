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

// Package sip judges the G2 lab cases whose calls are placed by scripted
// UAs.
package sip

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// MaxGap is the longest time G0's oracle allows between two packets of a
// direction.
const MaxGap = 300 * time.Millisecond

// Packet is a line of a scripted UA's rtp-out.tsv or rtp-in.tsv.
type Packet struct {
	At       time.Time
	From, To netip.AddrPort
	SSRC     uint32
	Seq      uint16
	TS       uint32
	PT       uint8
	Marker   bool
	Sum      string // the payload's SHA-256, in hex
}

// wholeLines returns the lines of the log at path, without a last one
// that has no newline. That one and a failed read are its errors.
func wholeLines(path string) ([]string, []error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, []error{err}
	}
	lines := strings.Split(string(b), "\n")
	last := len(lines) - 1
	if lines[last] != "" {
		return lines[:last], []error{fmt.Errorf("%s line %d is cut short", path, last+1)}
	}
	return lines[:last], nil
}

// ReadPackets reads the rtp-out.tsv or rtp-in.tsv at path. With an error
// it returns the packets of the lines it could read.
func ReadPackets(path string) ([]Packet, error) {
	lines, bad := wholeLines(path)
	var ps []Packet
	for i, line := range lines {
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 9 {
			bad = append(bad, fmt.Errorf("%s line %d: %d fields, want 9", path, i+1, len(f)))
			continue
		}
		var p Packet
		var ssrc, seq, ts, pt uint64
		var errs [8]error
		p.At, errs[0] = time.Parse(time.RFC3339Nano, f[0])
		p.From, errs[1] = netip.ParseAddrPort(f[1])
		p.To, errs[2] = netip.ParseAddrPort(f[2])
		ssrc, errs[3] = strconv.ParseUint(f[3], 10, 32)
		seq, errs[4] = strconv.ParseUint(f[4], 10, 16)
		ts, errs[5] = strconv.ParseUint(f[5], 10, 32)
		pt, errs[6] = strconv.ParseUint(f[6], 10, 7)
		p.Marker, errs[7] = strconv.ParseBool(f[7])
		if err := errors.Join(errs[:]...); err != nil {
			bad = append(bad, fmt.Errorf("%s line %d: %w", path, i+1, err))
			continue
		}
		p.SSRC, p.Seq, p.TS, p.PT, p.Sum = uint32(ssrc), uint16(seq), uint32(ts), uint8(pt), f[8]
		ps = append(ps, p)
	}
	return ps, errors.Join(bad...)
}

// ArrivalGap returns an error if from to to holds a time of more than
// MaxGap with no packet of in arriving.
func ArrivalGap(in []Packet, from, to time.Time) error {
	at := []time.Time{from, to}
	for _, p := range in {
		if p.At.After(from) && p.At.Before(to) {
			at = append(at, p.At)
		}
	}
	slices.SortFunc(at, time.Time.Compare)
	for i := 1; i < len(at); i++ {
		if d := at[i].Sub(at[i-1]); d > MaxGap {
			return fmt.Errorf("no packet for %v from %s", d, at[i-1].Format("15:04:05.000"))
		}
	}
	return nil
}

type packetID struct {
	ssrc uint32
	seq  uint16
	ts   uint32
}

func sent(out []Packet) map[packetID]Packet {
	m := map[packetID]Packet{}
	for _, p := range out {
		m[packetID{p.SSRC, p.Seq, p.TS}] = p
	}
	return m
}

// ErrUnpaired is Transit's error when no packet received was sent.
var ErrUnpaired = errors.New("no packet received was sent")

// Transit returns an error unless each packet of in that the peer's out
// sent, by SSRC, sequence number and timestamp, arrived no later than
// bound after it was sent and not before. eps is how far the two hosts'
// clocks may be apart, and widens both limits.
func Transit(out, in []Packet, bound, eps time.Duration) error {
	s := sent(out)
	paired := false
	for _, p := range in {
		o, ok := s[packetID{p.SSRC, p.Seq, p.TS}]
		if !ok {
			continue
		}
		paired = true
		if d := p.At.Sub(o.At); d-eps > bound || d+eps < 0 {
			return fmt.Errorf("packet %d of SSRC %d took %v, want 0 to %v within %v", p.Seq, p.SSRC, d, bound, eps)
		}
	}
	if !paired {
		return ErrUnpaired
	}
	return nil
}

// Payloads returns an error unless each packet of in carries the payload
// and payload type that the peer's out sent under its SSRC, sequence
// number and timestamp.
func Payloads(out, in []Packet) error {
	s := sent(out)
	for _, p := range in {
		o, ok := s[packetID{p.SSRC, p.Seq, p.TS}]
		switch {
		case !ok:
			return fmt.Errorf("packet %d of SSRC %d, timestamp %d, was never sent", p.Seq, p.SSRC, p.TS)
		case o.Sum != p.Sum || o.PT != p.PT:
			return fmt.Errorf("packet %d of SSRC %d arrived with payload type %d and payload %.12s, sent with %d and %.12s",
				p.Seq, p.SSRC, p.PT, p.Sum, o.PT, o.Sum)
		}
	}
	return nil
}
