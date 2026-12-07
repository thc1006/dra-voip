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
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/playfile"
)

var m2 = align.Method2{Enabled: true, MinCorr: 0.9, MinGap: 0.3, MaxResidual: 0.05}

// smear scales wav from at for n samples and adds noise of up to amp, so
// no exact match survives but the samples still correlate.
func smear(wav []int16, at, n int64, scale float64, amp int) {
	x := uint32(1)
	for k := at; k < at+n; k++ {
		x = x*1664525 + 1013904223
		noise := int(x>>16)%(2*amp+1) - amp
		wav[k] = int16(min(max(int(scale*float64(wav[k]))+noise, -32768), 32767))
	}
}

// placeAll places the frames of a call whose markers were all located
// before wav was changed.
func placeAll(wav []int16, edit func([]int16), m align.Method2) []align.Placed {
	spec, st, cm, _ := call()
	markers := align.LocateMarkers(wav, st, cm, spec, align.Method2{})
	edit(wav)
	return align.Place(wav, st, cm, markers, spec, m)
}

func TestCorrelatedMarkerPacket(t *testing.T) {
	_, _, _, wav := call()
	ps := placeAll(wav, func(w []int16) { smear(w, lead+24000, 160, 0.8, 300) }, m2)
	for f := range 2 {
		if p := frameAt(t, ps, 24000, f); p.Method != align.Correlated || p.Pos != lead+24000+80*int64(f) {
			t.Errorf("frame %d = %+v, want correlated at %d", f, p, lead+24000+80*f)
		}
	}
	// A packet with a frame placed exactly is not correlated.
	_, _, _, wav = call()
	ps = placeAll(wav, func(w []int16) { smear(w, lead+24000, 80, 0.8, 300) }, m2)
	if p := frameAt(t, ps, 24000, 1); p.Method != align.Exact {
		t.Errorf("exact half = %+v, want it exact", p)
	}
	if p := frameAt(t, ps, 24000, 0); p.Method == align.Correlated {
		t.Errorf("changed half = %+v, want it not correlated", p)
	}

	strict := m2
	strict.MinCorr = 0.99999
	spec, st, cm, wav := call()
	markers := align.LocateMarkers(wav, st, cm, spec, align.Method2{})
	smear(wav, lead+24000, 160, 0.8, 300)
	for name, m := range map[string]align.Method2{"disabled": {}, "below the threshold": strict} {
		ps := align.Place(wav, st, cm, markers, spec, m)
		if p := frameAt(t, ps, 24000, 0); p.Method == align.Correlated {
			t.Errorf("%s: frame = %+v, want it not correlated", name, p)
		}
	}
}

// Tone packets are never placed by correlation, even when a little noise
// leaves the peak at the right place and no gap is asked of it: the tone
// repeats.
func TestCorrelatedOnlyMarkers(t *testing.T) {
	_, _, _, wav := call()
	nogap := m2
	nogap.MinGap = 0
	ps := placeAll(wav, func(w []int16) { smear(w, lead+12000, 160, 1, 2) }, nogap)
	for f := range 2 {
		if p := frameAt(t, ps, 12000, f); p.Method == align.Correlated || p.Method == align.Exact {
			t.Errorf("tone frame %d = %+v, want neither exact nor correlated", f, p)
		}
	}
}

// A peak outside the exactly matched frames around the packet does not
// place it.
func TestCorrelatedOutsideBracket(t *testing.T) {
	_, _, _, wav := call()
	ps := placeAll(wav, func(w []int16) {
		copy(w[lead+26000:], w[lead+24000:lead+24160])
		smear(w, lead+26000, 160, 0.95, 50)
		smear(w, lead+24000, 160, 0, 8000)
	}, m2)
	if p := frameAt(t, ps, 24000, 0); p.Method == align.Correlated {
		t.Errorf("frame = %+v, want it not correlated", p)
	}
}

// Two packets that split a marker, placed by correlation where they
// overlap: the overlapping frames do not stay placed.
func TestCorrelatedOverlap(t *testing.T) {
	spec := plays()[1]
	spec.Seconds = 6
	st := send(spec, 80, 6*8000, 1000)
	cm := align.ContentMap{SourceUA: "ua-b", TS0: 1000, Content0: 80, Anchors: 5}
	wav := append(make([]int16, lead), playfile.Reference(playfile.Build(spec))...)
	markers := align.LocateMarkers(wav, st, cm, spec, align.Method2{})
	a, b := slices.Clone(wav[lead+7920:lead+8080]), slices.Clone(wav[lead+8080:lead+8240])
	smear(wav, lead+7920, 320, 0, 8000)
	copy(wav[lead+7920:], a)
	copy(wav[lead+8070:], b)
	smear(wav, lead+7920, 310, 0.9, 50)
	lenient := align.Method2{Enabled: true, MinCorr: 0.6, MaxResidual: 0.4}
	ps := align.Place(wav, st, cm, markers, spec, lenient)
	for _, c := range []struct{ pkt, f int64 }{{7920, 0}, {8080, 1}} {
		if p := frameAt(t, ps, c.pkt, int(c.f)); p.Method != align.Correlated {
			t.Errorf("frame %d of %d = %+v, want it correlated", c.f, c.pkt, p)
		}
	}
	for _, c := range []struct{ pkt, f int64 }{{7920, 1}, {8080, 0}} {
		if p := frameAt(t, ps, c.pkt, int(c.f)); p.Method == align.Correlated {
			t.Errorf("overlapping frame %d of %d = %+v, want it not correlated", c.f, c.pkt, p)
		}
	}
}
