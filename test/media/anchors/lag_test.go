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

package anchors_test

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/anchors"
)

func TestLagClean(t *testing.T) {
	rng := rand.New(rand.NewPCG(31, 32))
	for range 20 {
		m := newModel(constant(0), 1000, rng.Float64()*20e6)
		r := anchors.Find(m.polls(-200e6-rng.Float64()*5e6), 0)
		for _, a := range r.Ordinary {
			if lag := anchors.Lag(r, a); lag > 1 {
				t.Fatalf("anchor at %d: lag %d callbacks, want 0 or 1", a.At.Start, lag)
			}
		}
	}
}

// TestLagWholeProcessStall stops pjsua for 230 ms just before a write. The
// write runs when it resumes, 230 ms late, which rounds up to 12 callbacks;
// the writes after it are back on time.
func TestLagWholeProcessStall(t *testing.T) {
	m := newModel(constant(0), 1000, 2.5e6)
	w := m.cb[12*40]
	m.stall(w-0.1e6, 230e6)
	r := anchors.Find(m.polls(-200e6), 0)
	for _, a := range r.Ordinary {
		want := int64(1)
		if a.Frames == 40*1920 {
			want = 12
		}
		if lag := anchors.Lag(r, a); lag != want {
			t.Errorf("anchor of batch %d: lag %d callbacks, want %d", a.Frames/1920, lag, want)
		}
	}
}

// TestLagStaircase delays each of 8 writes 5.5 ms more than the one before
// and keeps the delay, so the recorder falls behind while every gap stays
// under the threshold; the phase of the polls keeps the bounds under it too.
// Each anchor's lag covers how far behind it was.
func TestLagStaircase(t *testing.T) {
	nominal := newModel(constant(0), 1000, 0.5e6)
	m := newModel(constant(0), 1000, 0.5e6)
	for k := 1; k <= 8; k++ {
		m.delay(12*(10+k), len(m.cb), 5.5e6)
	}
	reads := m.polls(-200e6)
	r := anchors.Find(reads, 0)
	if p := anchors.Paused(r, reads, r.Ordinary[0].At.End+1, r.Ordinary[len(r.Ordinary)-1].Prev.Start-1, 0, threshold); p.Paused {
		t.Fatalf("the stalls must stay under the threshold: %+v", p)
	}
	for _, a := range r.Ordinary {
		i := 12 * a.Frames / 1920
		behind := int64(math.Ceil((m.cb[i] - nominal.cb[i]) / 20e6))
		if lag := anchors.Lag(r, a); lag < behind {
			t.Errorf("anchor of batch %d: lag %d callbacks, recorder %d behind", i/12, lag, behind)
		}
	}
}

// TestCatchUp stops the recorder, which then catches up. The bound covers
// the most that any frame was behind.
func TestCatchUp(t *testing.T) {
	for _, c := range []struct {
		name string
		stop func(m *model)
		want time.Duration
	}{
		{"on time", func(*model) {}, 260 * time.Millisecond},
		{"a stop between two writes", func(m *model) { m.stall(m.cb[481]-1e6, 219e6) }, 260 * time.Millisecond},
		{"a stop over a write", func(m *model) { m.stall(m.cb[470]-1e6, 400e6) }, 460 * time.Millisecond},
		{"a stop over two writes", func(m *model) { m.stall(m.cb[481]-1e6, 468e6) }, 500 * time.Millisecond},
		{"three stops made up for at once", func(m *model) {
			for _, k := range []int{484, 496, 508} {
				m.delay(k, 520, 160e6)
			}
			for i := 520; m.cb[i] < m.cb[519]; i++ {
				m.cb[i] = m.cb[519]
			}
		}, 740 * time.Millisecond},
	} {
		on, m := newModel(constant(0), 1000, 2.5e6), newModel(constant(0), 1000, 2.5e6)
		c.stop(m)
		most := 0.0
		for i := range m.cb {
			most = max(most, m.cb[i]-on.cb[i])
		}
		r := anchors.Find(m.polls(-200e6), 0)
		got, upto := anchors.CatchUp(r)
		if last := r.Ordinary[len(r.Ordinary)-1].Frames; upto != last {
			t.Errorf("%s: known up to frame %d, want the last anchor's %d", c.name, upto, last)
		}
		if got != c.want || float64(got) < most {
			t.Errorf("%s: %v, want %v, at least the %v made up for", c.name, got, c.want, time.Duration(most))
		}
	}
	if got, upto := anchors.CatchUp(anchors.Result{Ordinary: []anchors.Anchor{{Frames: 1920}}}); got != 0 || upto != 0 {
		t.Errorf("one anchor: %v up to frame %d, want 0 and 0", got, upto)
	}
}
