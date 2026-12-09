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

package offline

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/anchors"
	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
)

// played is a 6 s call from t0 in which ua-b's recording holds, from its
// sample 0 at t0, each packet of src's play file as it arrives every
// 20 ms, with anchors every 240 ms.
func played(p oracle.Params, src playfile.Spec) heard {
	pcm := playfile.Build(src)
	var h heard
	for i := 0; (i+1)*160 <= len(pcm); i++ {
		payload := g711.Encode(nil, pcm[i*160:(i+1)*160])
		pkt := align.Pkt{At: t0.Add(time.Duration(i) * 20 * time.Millisecond), Seq: uint16(i), TS: uint32(i * 160),
			Payload: payload, Samples: g711.Decode(nil, payload)}
		h.recv.Pkts = append(h.recv.Pkts, pkt)
		h.wav = append(h.wav, pkt.Samples...)
	}
	for k := range 24 {
		at := t0.Add(100*time.Millisecond + time.Duration(k)*240*time.Millisecond).UnixNano()
		frames := (at - t0.UnixNano()) / 125000
		h.r.Ordinary = append(h.r.Ordinary, anchors.Anchor{Index: k + 1, Prev: anchors.Read{Start: at - 5e6, End: at - 5e6 + 1e5},
			At: anchors.Read{Start: at, End: at + 1e5}, Frames: frames})
	}
	h.disc = t0.Add(6 * time.Second)
	return h
}

func TestAudio(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Batch("g0a-podman")
	if err != nil {
		t.Fatal(err)
	}
	spec := func(ua string, tone int) playfile.Spec {
		return playfile.Spec{UA: ua, Freq: p.Tone.Frequencies[tone], Amplitude: p.Tone.Amplitude, Seconds: 6}
	}
	a, own := spec("ua-a", 0), spec("ua-b", 1)
	d := judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}
	// lose takes a packet at 2.5 s out of the recording.
	lose := func(h *heard) { clear(h.wav[125*160 : 126*160]) }
	for _, tc := range []struct {
		name string
		src  playfile.Spec
		edit func(h *heard)
		want []string
	}{
		{"clean", a, nil, []string{"pass holds", "own-frequency holds", "crosstalk holds"}},
		{"lost packet", a, lose, []string{"pass void derivation/clean-match", "own-frequency holds", "crosstalk holds"}},
		{"lost packet, no recorder disconnect", a, func(h *heard) { lose(h); h.disc = time.Time{} },
			[]string{"pass void observation-requirement/disconnect-log", "own-frequency holds", "crosstalk holds"}},
		// A relay that echoes plays ua-b its own file.
		{"echo", own, nil, []string{"pass fail acceptance-limit/p-percent", "own-frequency fail content/own-frequency", "crosstalk holds"}},
		{"no play file", spec("ua-c", 2), nil, []string{"pass void observation-requirement/markers", "own-frequency void observation-requirement/markers",
			"crosstalk void observation-requirement/markers"}},
	} {
		h := played(p, tc.src)
		h.play, h.own = a, own
		if tc.edit != nil {
			tc.edit(&h)
		}
		m, js, _ := audio(d, h, p, b, t0.UnixNano(), t0.Add(6*time.Second).UnixNano(), 1, 0, true)
		var got []string
		for _, j := range js {
			s := fmt.Sprintf("%s %s", j.Kind, j.Result)
			if len(j.Reasons) > 0 {
				s += " " + string(judge.KeyOf(j.Reasons[0]))
			}
			got = append(got, s)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: judgments %q (%v), want %q", tc.name, got, js, tc.want)
		}
		if tc.name == "clean" && (len(m.Frames) != 2*len(h.recv.Pkts) || m.Coverage == nil) {
			t.Errorf("clean: %d frames, coverage %v, want %d frames and a coverage", len(m.Frames), m.Coverage, 2*len(h.recv.Pkts))
		}
	}
}

// TestAudioMix judges a play file that mixes in a third tone from its
// third second, as self-test 4a's does: crosstalk fails, and the third
// tone came in where the file mixes it in.
func TestAudioMix(t *testing.T) {
	p, _, err := oracle.Load("../oracle/testdata/oracle-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Batch("g0a-podman")
	if err != nil {
		t.Fatal(err)
	}
	a := playfile.Spec{UA: "ua-a", Freq: p.Tone.Frequencies[0], Amplitude: p.Tone.Amplitude, Seconds: 6,
		Mix: &playfile.Mix{Freq: p.Tone.Frequencies[2], FromSecond: 3}}
	h := played(p, a)
	h.play, h.own = a, playfile.Spec{UA: "ua-b", Freq: p.Tone.Frequencies[1], Amplitude: p.Tone.Amplitude, Seconds: 6}
	m, js, mix := audio(judge.Direction{CallID: "c1", From: "ua-a", To: "ua-b"}, h, p, b, t0.UnixNano(), t0.Add(6*time.Second).UnixNano(), 1, 0, false)
	if js[2].Kind != judge.Crosstalk || js[2].Result != judge.Fail {
		t.Errorf("crosstalk %+v, want it to fail", js[2])
	}
	if mix == nil || !mix.Holds() || m.Mix == nil || !m.Mix.Holds {
		t.Errorf("mix %+v, analysis %+v, want one that holds", mix, m.Mix)
	}
}
