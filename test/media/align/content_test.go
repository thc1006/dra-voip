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

package align_test

import (
	"errors"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/playfile"
)

// plays are the four UAs' play files of a call, 12 seconds each.
func plays() []playfile.Spec {
	var out []playfile.Spec
	for i, f := range []float64{643, 1031, 1523, 1987} {
		out = append(out, playfile.Spec{UA: []string{"ua-a", "ua-b", "ua-c", "ua-d"}[i], Freq: f, Amplitude: 8192, Seconds: 12})
	}
	return out
}

// send returns the packets that carry s from content position from to to,
// 160 samples each, encoded as pjmedia encodes them; the first has
// timestamp ts0 and is captured at t0.
func send(s playfile.Spec, from, to int64, ts0 uint32) align.Stream {
	enc := g711.Encode(nil, playfile.Build(s))
	var st align.Stream
	for c := from; c+160 <= to; c += 160 {
		i := (c - from) / 160
		p := enc[c : c+160]
		st.Pkts = append(st.Pkts, align.Pkt{At: t0.Add(time.Duration(i) * 20 * time.Millisecond), Seq: uint16(i), TS: ts0 + uint32(c-from), Payload: p, Samples: g711.Decode(nil, p)})
	}
	return st
}

func TestMapContent(t *testing.T) {
	// Ten markers, from second 1 to 10.
	s := send(plays()[0], 8000-480, 10*8000+800, 3000000000)
	m, err := align.MapContent(s, plays())
	if err != nil {
		t.Fatal(err)
	}
	want := align.ContentMap{SourceUA: "ua-a", TS0: 3000000000 + 480, Content0: 8000, Anchors: 10}
	if m != want {
		t.Errorf("map = %+v, want %+v", m, want)
	}
	for _, p := range s.Pkts {
		if got, want := m.Content(p.TS), int64(8000-480)+int64(p.TS-3000000000); got != want {
			t.Fatalf("Content(%d) = %d, want %d", p.TS, got, want)
		}
	}
}

func TestMapContentTwoAnchors(t *testing.T) {
	s := send(plays()[1], 2*8000-160, 3*8000+160, 1000)
	if m, err := align.MapContent(s, plays()); !errors.Is(err, align.ErrRTPAnchor) {
		t.Errorf("two markers: got %+v, %v, want ErrRTPAnchor", m, err)
	}
	s = send(plays()[1], 2*8000-160, 4*8000+160, 1000)
	if m, err := align.MapContent(s, plays()); err != nil || m.SourceUA != "ua-b" || m.Anchors != 3 {
		t.Errorf("three markers: got %+v, %v", m, err)
	}
}

func TestMapContentWrap(t *testing.T) {
	// The timestamp wraps between the third and the fourth marker.
	ts0 := uint32(1<<32 - 3*8000 - 160)
	s := send(plays()[2], 8000-160, 6*8000+160, ts0)
	m, err := align.MapContent(s, plays())
	if err != nil {
		t.Fatal(err)
	}
	if m.SourceUA != "ua-c" || m.Anchors != 6 {
		t.Errorf("map = %+v, want ua-c with 6 anchors", m)
	}
	last := s.Pkts[len(s.Pkts)-1]
	if last.TS >= ts0 {
		t.Fatalf("test data does not wrap: last timestamp %d", last.TS)
	}
	if got, want := m.Content(last.TS), int64(6*8000); got != want {
		t.Errorf("Content after the wrap = %d, want %d", got, want)
	}
}

func TestMapContentMismatch(t *testing.T) {
	// Timestamps that step by 80 per packet contradict the markers.
	s := send(plays()[3], 8000-160, 6*8000+160, 5000)
	for i := range s.Pkts {
		s.Pkts[i].TS = 5000 + 80*uint32(i)
	}
	if m, err := align.MapContent(s, plays()); !errors.Is(err, align.ErrRTPAnchor) {
		t.Errorf("80 per packet: got %+v, %v, want ErrRTPAnchor", m, err)
	}

	// A stream with two UAs' markers, three each, is not one direction.
	a := send(plays()[0], 8000-160, 3*8000+160, 5000)
	c := send(plays()[2], 5*8000-160, 7*8000+160, 5000+uint32(len(a.Pkts))*160)
	a.Pkts = append(a.Pkts, c.Pkts...)
	if m, err := align.MapContent(a, plays()); !errors.Is(err, align.ErrRTPAnchor) {
		t.Errorf("two UAs: got %+v, %v, want ErrRTPAnchor", m, err)
	}

	// A window in two play files anchors nothing.
	twice := append(plays(), plays()[0])
	if m, err := align.MapContent(send(plays()[0], 0, 5*8000+160, 1), twice); !errors.Is(err, align.ErrRTPAnchor) {
		t.Errorf("a play file twice: got %+v, %v, want ErrRTPAnchor", m, err)
	}

	// Without markers there is nothing to anchor on.
	if m, err := align.MapContent(send(plays()[0], 160, 8000-160, 1), plays()); !errors.Is(err, align.ErrRTPAnchor) {
		t.Errorf("tone only: got %+v, %v, want ErrRTPAnchor", m, err)
	}
}

// Packets that split each marker in two anchor all the same.
func TestMapContentUnaligned(t *testing.T) {
	s := send(plays()[1], 8000-40, 4*8000+400, 9)
	m, err := align.MapContent(s, plays())
	if err != nil {
		t.Fatal(err)
	}
	if want := (align.ContentMap{SourceUA: "ua-b", TS0: 9, Content0: 8000 - 40, Anchors: 4}); m != want {
		t.Errorf("map = %+v, want %+v", m, want)
	}
}

// An echoing relay returns A's own play file to A; the markers in the
// stream from the relay map it whether or not the relay keeps A's
// timestamps.
func TestEchoMapsOwnPlayfile(t *testing.T) {
	for name, ts0 := range map[string]uint32{"kept": 3000000000, "rewritten": 77} {
		s := send(plays()[0], 0, 5*8000+160, ts0)
		m, err := align.MapContent(s, plays())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if m.SourceUA != "ua-a" || m.Content(ts0) != 0 {
			t.Errorf("%s: map = %+v, want ua-a from 0", name, m)
		}
	}
}
