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

package calib_test

import (
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/calib"
)

// frames returns the source sample of each output sample after ops on n
// frames of 80 samples, in order: "ins" puts a frame without a source
// before output frame at, "del" removes output frame at.
func frames(n int, ops ...op) []int64 {
	fs := make([]int64, n)
	for i := range fs {
		fs[i] = int64(i)
	}
	for _, o := range ops {
		if o.op == "ins" {
			fs = slices.Insert(fs, o.at, -1)
		} else {
			fs = slices.Delete(fs, o.at, o.at+1)
		}
	}
	var src []int64
	for _, f := range fs {
		for k := range int64(80) {
			if f < 0 {
				src = append(src, -1)
			} else {
				src = append(src, 80*f+k)
			}
		}
	}
	return src
}

type op = struct {
	op string
	at int
}

// The marker at 8000 is source frames 100 and 101.
func TestMarkerLabel(t *testing.T) {
	for _, c := range []struct {
		name  string
		src   []int64
		label int64
		ok    bool
	}{
		{"unchanged", frames(300), 8000, true},
		{"insert far before", frames(300, op{"ins", 10}), 8080, true},
		{"delete far before", frames(300, op{"del", 10}), 7920, true},
		// Concealment leaves the lost frame without a source; the marker
		// after it is rewritten but keeps its place.
		{"frame before concealed", frames(300, op{"del", 99}, op{"ins", 99}), 8000, true},
		{"frame inserted before", frames(300, op{"ins", 100}), 8080, true},
		{"frame deleted before", frames(300, op{"del", 99}), 7920, true},
		// The frames around keep their spacing while the marker moves.
		{"insert before, delete after", frames(300, op{"ins", 100}, op{"del", 103}), 0, false},
		{"delete before, insert after", frames(300, op{"del", 99}, op{"ins", 101}), 0, false},
		{"frame inside replaced by an inserted one", frames(300, op{"del", 101}, op{"ins", 101}), 0, false},
		{"played twice", append(frames(103), frames(300)...), 0, false},
	} {
		label, ok := calib.MarkerLabel(c.src, 8000)
		if label != c.label || ok != c.ok {
			t.Errorf("%s: label %d, %v, want %d, %v", c.name, label, ok, c.label, c.ok)
		}
	}
	if label, ok := calib.MarkerLabel(frames(300), 0); !ok || label != 0 {
		t.Errorf("marker at the start: label %d, %v, want 0", label, ok)
	}
}
