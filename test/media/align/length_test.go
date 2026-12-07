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
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// record writes n frames as pjmedia's wav_writer does, lets edit change
// the file's bytes, and returns what wav.Read gives and the file's size.
func record(t *testing.T, n int, edit func([]byte) []byte) (wav.Info, int64) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "rec.wav")
	if err := wav.Write(p, 8000, make([]int16, n)); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		b = edit(b)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	info, _, _ := wav.Read(p) // a bad file still returns its header
	return info, int64(len(b))
}

func TestLength1s(t *testing.T) {
	info, size := record(t, 8000, nil)
	w0 := t0
	l := align.RecordingLength(info, size, t0.Add(1002*ms), w0, t0.Add(1010*ms))
	want := align.Length{Frames: 8000, Duration: time.Second, MinusDisconnect: -2 * ms, MinusBye: -10 * ms, HasBye: true}
	if l != want {
		t.Fatalf("length = %+v, want %+v", l, want)
	}
	if v := l.Check(-3*ms, 1*ms); v != "" {
		t.Errorf("within tolerance: void %q", v)
	}
	if v := l.Check(-1*ms, 1*ms); v != "sample-tolerance/recording-length" {
		t.Errorf("out of tolerance: void %q", v)
	}
	if l.Check(-2*ms, 1*ms) != "" || l.Check(-3*ms, -2*ms) != "" {
		t.Error("a difference at an end of the tolerance voids the length")
	}
	if l := align.RecordingLength(info, size, t0.Add(1002*ms), w0, time.Time{}); l.HasBye || l.MinusBye != 0 {
		t.Errorf("no BYE: %+v", l)
	}
}

// A pjsua killed before it closed the file leaves wav_writer's zero
// lengths in the header; that and any other structure fault void the
// length.
func TestLengthKilled(t *testing.T) {
	for name, edit := range map[string]func([]byte) []byte{
		"zero lengths": func(b []byte) []byte {
			binary.LittleEndian.PutUint32(b[4:], 0)
			binary.LittleEndian.PutUint32(b[40:], 0)
			return b
		},
		"truncated":   func(b []byte) []byte { return b[:len(b)-1000] },
		"riff length": func(b []byte) []byte { binary.LittleEndian.PutUint32(b[4:], 0); return b },
		"odd data":    func(b []byte) []byte { binary.LittleEndian.PutUint32(b[40:], 15999); return b[:len(b)-1] },
		"stereo":      func(b []byte) []byte { binary.LittleEndian.PutUint16(b[22:], 2); return b },
	} {
		info, size := record(t, 8000, edit)
		l := align.RecordingLength(info, size, t0.Add(time.Second), t0, t0.Add(time.Second))
		if l.Void != "derivation/wav-structure" {
			t.Errorf("%s: length %+v, want void derivation/wav-structure", name, l)
		}
		if v := l.Check(-time.Hour, time.Hour); v != "derivation/wav-structure" {
			t.Errorf("%s: check %q, want derivation/wav-structure", name, v)
		}
	}
}

// Frames 1.5 s short of the log time void the length; a missing recorder
// disconnect or w0 line voids it too, the missing w0 first.
func TestLengthShort15(t *testing.T) {
	info, size := record(t, 18500*8, nil)
	l := align.RecordingLength(info, size, t0.Add(20*time.Second), t0, t0.Add(20*time.Second))
	if l.MinusDisconnect != -1500*ms {
		t.Errorf("length minus disconnect = %v, want -1.5s", l.MinusDisconnect)
	}
	if v := l.Check(-3*ms, 1*ms); v != "sample-tolerance/recording-length" {
		t.Errorf("1.5 s short: void %q", v)
	}
	if l := align.RecordingLength(info, size, time.Time{}, t0, t0.Add(20*time.Second)); l.Void != "observation-requirement/disconnect-log" || l.Check(-time.Hour, time.Hour) != l.Void {
		t.Errorf("no disconnect line: %+v", l)
	}
	if l := align.RecordingLength(info, size, t0.Add(20*time.Second), time.Time{}, t0.Add(20*time.Second)); l.Void != "observation-requirement/w0-log" {
		t.Errorf("no w0 line: %+v", l)
	}
	if l := align.RecordingLength(info, size, time.Time{}, time.Time{}, t0.Add(20*time.Second)); l.Void != "observation-requirement/w0-log" {
		t.Errorf("neither line: %+v", l)
	}
}
