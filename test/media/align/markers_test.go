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
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/playfile"
)

// lead is the silence before the first sample of the play file in the
// recordings of these tests.
const lead = 400

// call returns ua-b's six second play file, the stream that carries all
// of it, its content map, and a recording of the stream: lead samples of
// silence, then the play file as pjmedia decodes it.
func call() (playfile.Spec, align.Stream, align.ContentMap, []int16) {
	spec := plays()[1]
	spec.Seconds = 6
	st := send(spec, 0, 6*8000, 1000)
	cm := align.ContentMap{SourceUA: "ua-b", TS0: 1000, Anchors: 6}
	wav := append(make([]int16, lead), playfile.Reference(playfile.Build(spec))...)
	return spec, st, cm, wav
}

// exact checks that hits are the markers of seconds, found by exact match
// lead samples later than in the play file.
func exact(t *testing.T, hits []align.MarkerHit, seconds ...int) {
	t.Helper()
	var got []int
	for _, h := range hits {
		got = append(got, h.Second)
		if h.Method != align.Exact || h.Pos != lead+int64(h.Second)*8000 || h.Residual != 0 {
			t.Errorf("marker %d = %+v, want exact at %d", h.Second, h, lead+h.Second*8000)
		}
		if h.Content != int64(h.Second)*8000 || !h.Arrival.Equal(t0.Add(time.Duration(h.Second)*time.Second)) {
			t.Errorf("marker %d = %+v: content or arrival differ", h.Second, h)
		}
	}
	if !slices.Equal(got, seconds) {
		t.Errorf("markers %v, want %v", got, seconds)
	}
}

func TestMarkersClean(t *testing.T) {
	spec, st, cm, wav := call()
	exact(t, align.LocateMarkers(wav, st, cm, spec, align.Method2{}), 0, 1, 2, 3, 4, 5)
}

func TestMarkerNotReceived(t *testing.T) {
	spec, st, cm, wav := call()
	// Lose the packet with marker 3 and the second half of marker 5's.
	st.Pkts = slices.Delete(st.Pkts, 150, 151)
	st.Pkts[249].Samples = st.Pkts[249].Samples[:80]
	exact(t, align.LocateMarkers(wav, st, cm, spec, align.Method2{}), 0, 1, 2, 4)
}

func TestMarkerTwoPlaces(t *testing.T) {
	spec, st, cm, wav := call()
	m2 := wav[lead+2*8000 : lead+2*8000+160]
	// A copy past marker 3 is out of order; the one between 1 and 3 stays.
	copy(wav[lead+4*8000+1000:], m2)
	exact(t, align.LocateMarkers(wav, st, cm, spec, align.Method2{}), 0, 1, 2, 3, 4, 5)

	// A second copy between markers 1 and 3 leaves two in order.
	copy(wav[lead+8000+1000:], m2)
	hits := align.LocateMarkers(wav, st, cm, spec, align.Method2{})
	if len(hits) != 6 {
		t.Fatalf("%d markers, want 6", len(hits))
	}
	if h := hits[2]; h.Second != 2 || h.Method != align.Unplaced || h.Pos != -1 {
		t.Errorf("marker 2 = %+v, want not located", h)
	}
	exact(t, slices.Delete(hits, 2, 3), 0, 1, 3, 4, 5)
}

// Two markers that each match once but out of order are both dropped.
func TestMarkersOutOfOrder(t *testing.T) {
	spec, st, cm, wav := call()
	at := func(s int) []int16 { return wav[lead+s*8000 : lead+s*8000+160] }
	m3 := slices.Clone(at(3))
	copy(at(3), at(2))
	copy(at(2), m3)
	hits := align.LocateMarkers(wav, st, cm, spec, align.Method2{})
	if len(hits) != 6 {
		t.Fatalf("%d markers, want 6", len(hits))
	}
	for _, i := range []int{2, 3} {
		if hits[i].Method != align.Unplaced {
			t.Errorf("marker %d = %+v, want not located", i, hits[i])
		}
	}
	exact(t, slices.Delete(hits, 2, 4), 0, 1, 4, 5)
}

// Dropping one inverted pair can leave another: markers 1 and 2 found
// late, 3 and 4 early.
func TestMarkersOutOfOrderTwice(t *testing.T) {
	spec, st, cm, wav := call()
	ref := playfile.Reference(playfile.Build(spec))
	for i, at := range []int{30000, 31000, 8000, 16000} {
		m := 8000 * (i + 1)
		clear(wav[lead+m : lead+m+160])
		copy(wav[lead+at:], ref[m:m+160])
	}
	last := int64(-1)
	for _, h := range align.LocateMarkers(wav, st, cm, spec, align.Method2{}) {
		if h.Pos >= 0 && h.Pos <= last {
			t.Errorf("marker %d at %d, not after %d", h.Second, h.Pos, last)
		}
		last = max(last, h.Pos)
	}
}

// A marker that the receiver changed is located by correlation, if the
// thresholds accept its peak.
func TestMarkerCorrelated(t *testing.T) {
	spec, st, cm, wav := call()
	x := uint32(1)
	for k := lead + 4*8000; k < lead+4*8000+160; k++ {
		x = x*1664525 + 1013904223
		wav[k] = int16(0.8*float64(wav[k])) + int16(int(x>>16)%601-300)
	}
	m2 := align.Method2{Enabled: true, MinCorr: 0.9, MinGap: 0.3, MaxResidual: 0.05}
	hits := align.LocateMarkers(wav, st, cm, spec, m2)
	if len(hits) != 6 {
		t.Fatalf("%d markers, want 6", len(hits))
	}
	if h := hits[4]; h.Method != align.Correlated || h.Pos != lead+4*8000 || h.Residual <= 0 || h.Residual > 0.05 {
		t.Errorf("marker 4 = %+v, want correlated at %d", h, lead+4*8000)
	}
	exact(t, slices.Delete(hits, 4, 5), 0, 1, 2, 3, 5)

	for name, f := range map[string]func(*align.Method2){
		"disabled":         func(m *align.Method2) { m.Enabled = false },
		"peak too low":     func(m *align.Method2) { m.MinCorr = 0.99999 },
		"gap too small":    func(m *align.Method2) { m.MinGap = 0.999 },
		"residual too big": func(m *align.Method2) { m.MaxResidual = 1e-6 },
	} {
		m := m2
		f(&m)
		if h := align.LocateMarkers(wav, st, cm, spec, m)[4]; h.Method != align.Unplaced || h.Pos != -1 {
			t.Errorf("%s: marker 4 = %+v, want not located", name, h)
		}
	}
}
