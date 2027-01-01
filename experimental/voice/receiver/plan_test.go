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

package receiver

import (
	"strings"
	"testing"
)

const goodPlan = `{"turns":[{"start":0,"end":320,"expect":"odd","frames":1,"cut":160},{"start":320,"end":480,"expect":"silence","frames":0}]}`

func TestParsePlan(t *testing.T) {
	p, err := parsePlan([]byte(goodPlan))
	if err != nil || len(p.Turns) != 2 || *p.Turns[0].Cut != 160 {
		t.Fatalf("parsePlan(%s) = %+v, %v", goodPlan, p, err)
	}
	for _, tc := range []struct{ name, old, new string }{
		{"not JSON", "]}", "]"},
		{"no turns", goodPlan, `{"turns":[]}`},
		{"unknown key", `"frames":1`, `"frames":1,"x":1`},
		{"key twice", `"frames":1`, `"frames":1,"frames":1`},
		{"late start", `"start":0,"end":320,"expect":"odd","frames":1,"cut":160`, `"start":160,"end":320,"expect":"odd","frames":1`},
		{"gap", `"start":320,"end":480`, `"start":480,"end":640`},
		{"empty window", `"end":480`, `"end":320`},
		{"part of a frame", `"end":480`, `"end":481`},
		{"unknown tone", `"odd"`, `"third"`},
		{"tone twice", `"silence","frames":0`, `"odd","frames":1`},
		{"no frames", `"frames":1`, `"frames":0`},
		{"too many frames", `"frames":1,"cut":160`, `"frames":3`},
		{"cut too early", `"cut":160`, `"cut":159`},
		{"cut after the window", `"cut":160`, `"cut":321`},
		{"frames of silence", `"frames":0`, `"frames":1`},
		{"cut in silence", `"frames":0`, `"frames":0,"cut":400`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := strings.Replace(goodPlan, tc.old, tc.new, 1)
			if p, err := parsePlan([]byte(in)); err == nil || in == goodPlan {
				t.Errorf("parsePlan(%s) = %+v, want an error", in, p)
			}
		})
	}
}

func FuzzPlan(f *testing.F) {
	f.Add([]byte(goodPlan))
	f.Fuzz(func(t *testing.T, b []byte) {
		p, err := parsePlan(b)
		if err != nil {
			return
		}
		end := 0
		for _, w := range p.Turns {
			if w.Start != end || w.End <= end || w.End%frame != 0 || w.Frames*frame > w.End-w.Start {
				t.Fatalf("parsePlan(%q) took window %+v after %d", b, w, end)
			}
			end = w.End
		}
	})
}
