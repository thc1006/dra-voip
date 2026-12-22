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

package sip

import (
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
)

// heard returns ua-b's recording of ua-a's six-second play file, sent from
// t0 with timestamps that wrap, when the first three packets were lost.
func heard(t *testing.T, t0 time.Time) Heard {
	t.Helper()
	play := playfile.Spec{UA: "ua-a", Freq: 643, Amplitude: 8192, Seconds: 6}
	h := Heard{Play: play, WAV: playfile.Reference(playfile.Build(play))[480:]}
	for k := range 300 {
		p := Packet{At: t0.Add(time.Duration(k) * 20 * time.Millisecond), SSRC: 7, Seq: uint16(k), TS: 4294960000 + uint32(160*k)}
		h.Out = append(h.Out, p)
		if k >= 3 {
			p.At = p.At.Add(5 * time.Millisecond)
			h.In = append(h.In, p)
		}
	}
	return h
}

func TestGridOnRecording(t *testing.T) {
	p, err := oracle.LoadByHash("d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Batch("g0b")
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	silent := heard(t, t0)
	clear(silent.WAV[2*8000-480 : 3*8000-480])
	head, tail := heard(t, t0), heard(t, t0)
	head.In, head.WAV = head.In[82:], head.WAV[13600-480:]
	tail.In, tail.WAV = tail.In[:197], tail.WAV[:4*8000-480]
	// Another UA's tone at 1/28 of the amplitude, -28.9 dB, is over the
	// cell threshold and under the subwindow's. Before a marker only a
	// subwindow checks it.
	var faint [3]Heard
	var tone []int16
	for k, ua := range []string{"ua-b", "ua-c", "ua-d"} {
		tone = playfile.Reference(playfile.Build(playfile.Spec{UA: ua, Freq: p.Tone.Frequencies[k+1], Amplitude: 8192, Seconds: 6}))
		faint[k] = heard(t, t0)
		for i := range faint[k].WAV {
			faint[k].WAV[i] += tone[i] / 28
		}
	}
	sub := heard(t, t0)
	for i := 2*8000 - 800; i < 2*8000-480; i++ {
		sub.WAV[i] += tone[i] / 28
	}
	other := heard(t, t0)
	other.WAV = playfile.Reference(playfile.Build(playfile.Spec{UA: "ua-b", Freq: 1031, Amplitude: 8192, Seconds: 6}))
	for _, c := range []struct {
		name string
		h    Heard
		want string
	}{
		{"the play file", heard(t, t0), "pass"},
		{"a silent second", silent, "fail"},
		{"the first 1.7 s lost", head, "fail"},
		{"the last second lost", tail, "fail"},
		{"ua-b's play file", other, "fail"},
		{"ua-b's tone", faint[0], "fail"},
		{"ua-c's tone", faint[1], "fail"},
		{"ua-d's tone", faint[2], "fail"},
		{"ua-d's tone before a marker", sub, "pass"},
	} {
		got, err := c.h.Pass(t0.Add(time.Second), t0.Add(5*time.Second), p, b)
		if err != nil || got.Result != c.want || got.Nominal != 40 {
			t.Errorf("%s: got %s %v over %d cells, error %v; want %s over 40", c.name, got.Result, got.Reasons, got.Nominal, err, c.want)
		}
	}
	// Cells 10 to 48 lie in the window, and three of them hold a marker.
	if got, err := heard(t, t0).Pass(t0.Add(time.Second), t0.Add(5*time.Second), p, b); err != nil || got.Participating != 36 {
		t.Errorf("the play file: got %d participating cells, error %v; want 36", got.Participating, err)
	}
	if got, err := heard(t, t0).Pass(t0.Add(time.Second), t0.Add(2*time.Second), p, b); err != nil || got.Result != "void" ||
		!slices.Equal(got.Reasons, []string{"observation-requirement/coverage"}) {
		t.Errorf("one second: got %s %v, error %v; want void for coverage", got.Result, got.Reasons, err)
	}
	if got, err := heard(t, t0).Pass(t0.Add(time.Second), t0.Add(time.Minute), p, b); err != nil || got.Nominal != 50 {
		t.Errorf("to the end: got %d cells, error %v; want the 50 from 1 s to the recording's end", got.Nominal, err)
	}
	if got, err := head.Pass(t0.Add(time.Second), t0.Add(time.Minute), p, b); err != nil || got.Nominal != 50 {
		t.Errorf("the first 1.7 s lost, to the end: got %d cells, error %v; want 50", got.Nominal, err)
	}
	if got, err := tail.Pass(t0.Add(time.Second), t0.Add(time.Minute), p, b); err != nil || got.Result != "fail" || got.Nominal != 50 {
		t.Errorf("the last two seconds lost, to the end: got %s %v over %d cells, error %v; want fail over 50", got.Result, got.Reasons, got.Nominal, err)
	}
	// Six packets lost, the last three of them within the window, put each
	// marker mid-cell.
	six := heard(t, t0)
	six.In, six.WAV = six.In[3:], six.WAV[480:]
	if got, err := six.Pass(t0.Add(60*time.Millisecond), t0.Add(5*time.Second), p, b); err != nil || got.Result != "pass" || got.Nominal != 49 {
		t.Errorf("six packets lost: got %s %v over %d cells, error %v; want pass over 49", got.Result, got.Reasons, got.Nominal, err)
	}
	none, unsent, off, stray := heard(t, t0), heard(t, t0), heard(t, t0), heard(t, t0)
	none.In, unsent.Out, off.Play.Freq = nil, nil, 1000
	stray.In[0].TS += 80
	for name, h := range map[string]Heard{"no packets received": none, "none sent": unsent, "a 1000 Hz play file": off, "a first packet not sent": stray} {
		if _, err := h.Pass(t0.Add(time.Second), t0.Add(5*time.Second), p, b); err == nil {
			t.Errorf("%s: got no error", name)
		}
	}
}
