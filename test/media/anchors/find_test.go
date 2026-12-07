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
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/anchors"
)

const (
	ms   = int64(1e6)
	poll = 5 * ms
	took = 50_000 // ns one poll takes
)

// size is the file size after n batches of 3840 bytes.
func size(n int64) int64 { return 44 + 3840*n }

// seg is n polls that read one size.
type seg struct {
	n    int
	size int64
}

// polls returns polls every 5 ms from 0 that read the sizes of segs in turn.
func polls(segs ...seg) []anchors.Read {
	var reads []anchors.Read
	for _, s := range segs {
		for range s.n {
			start := int64(len(reads)) * poll
			reads = append(reads, anchors.Read{Start: start, End: start + took, Size: s.size})
		}
	}
	return reads
}

// check checks the sizes of the ordinary anchors in r and its Void.
func check(t *testing.T, r anchors.Result, want []int64, void string) {
	t.Helper()
	var got []int64
	for _, a := range r.Ordinary {
		got = append(got, a.At.Size)
	}
	if !slices.Equal(got, want) || r.Void != void {
		t.Errorf("anchors %v, void %q; want %v, %q", got, r.Void, want, void)
	}
}

func TestFindSteady(t *testing.T) {
	reads := polls(seg{2, -1}, seg{50, 0}, seg{48, size(1)}, seg{48, size(2)}, seg{48, size(3)}, seg{10, size(3) + 320})
	r := anchors.Find(reads, 0)
	if r.Void != "" || len(r.Excluded) != 0 {
		t.Fatalf("void %q, excluded %v", r.Void, r.Excluded)
	}
	want := []anchors.Anchor{
		{Index: 52, Prev: reads[51], At: reads[52], Frames: 1920},
		{Index: 100, Prev: reads[99], At: reads[100], Frames: 3840},
		{Index: 148, Prev: reads[147], At: reads[148], Frames: 5760},
	}
	if !reflect.DeepEqual(r.Ordinary, want) {
		t.Errorf("got %+v, want %+v", r.Ordinary, want)
	}
}

func TestFindFirstReadMultiple(t *testing.T) {
	check(t, anchors.Find(polls(seg{10, size(1)}, seg{48, size(2)}, seg{5, size(2) + 320}), 0), []int64{size(2)}, "")
}

func TestFindHeaderOnly(t *testing.T) {
	check(t, anchors.Find(polls(seg{5, 0}, seg{5, 44}, seg{5, 364}), 0), nil, "no anchor")
}

func TestFindMidBatch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reads []anchors.Read
		want  []int64
		void  string
	}{
		// 114688 is 28 pages: 3284 of the 3840 bytes of batch 30.
		{"one", polls(seg{5, 0}, seg{48, size(28)}, seg{48, size(29)}, seg{1, 114688}, seg{47, size(30)}, seg{48, size(31)}, seg{2, size(31) + 320}),
			[]int64{size(28), size(29), size(30), size(31)}, ""},
		{"two", polls(seg{5, 0}, seg{48, size(1)}, seg{48, size(2)}, seg{1, size(2) + 1000}, seg{1, size(2) + 2000}, seg{46, size(3)}, seg{2, size(3) + 320}),
			[]int64{size(1), size(2), size(3)}, "two mid-batch reads between anchors"},
		{"two, then the close", polls(seg{5, 0}, seg{48, size(1)}, seg{48, size(2)}, seg{2, size(2) + 1000}, seg{3, size(3)}),
			[]int64{size(1), size(2)}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) { check(t, anchors.Find(tc.reads, 0), tc.want, tc.void) })
	}
}

func TestFindNoPatch(t *testing.T) {
	check(t, anchors.Find(polls(seg{5, 0}, seg{60, 4096}, seg{60, 8192}, seg{60, 12288}, seg{3, 12608}), 0), nil, "no anchor")
}

// TestCloseFlushNotAnchor closes the recording after a number of 20 ms
// callbacks. The close writes what the buffer holds, a whole batch when the
// count is a multiple of 12, and that change is the last.
func TestCloseFlushNotAnchor(t *testing.T) {
	const flush = "last size change (close flush)"
	for _, tc := range []struct {
		callbacks int
		reads     []anchors.Read
		want      []int64
		excluded  []int64
		void      string
	}{
		{12, polls(seg{5, 0}, seg{5, size(1)}), nil, []int64{size(1)}, "no anchor"},
		{24, polls(seg{5, 0}, seg{48, size(1)}, seg{5, size(2)}), []int64{size(1)}, []int64{size(2)}, ""},
		{23, polls(seg{5, 0}, seg{48, size(1)}, seg{5, 7404}), []int64{size(1)}, nil, ""},
	} {
		t.Run(fmt.Sprint(tc.callbacks), func(t *testing.T) {
			r := anchors.Find(tc.reads, 0)
			check(t, r, tc.want, tc.void)
			var got []int64
			for _, e := range r.Excluded {
				if got = append(got, e.At.Size); e.Why != flush {
					t.Errorf("excluded %d: %q", e.At.Size, e.Why)
				}
			}
			if !slices.Equal(got, tc.excluded) {
				t.Errorf("excluded %v, want %v", got, tc.excluded)
			}
		})
	}
}

func TestFindAfterDisconnect(t *testing.T) {
	reads := polls(seg{5, 0}, seg{48, size(1)}, seg{48, size(2)}, seg{48, size(3)}, seg{5, size(4)})
	// Poll 101 reads size(3) first; poll 100 is its Prev.
	prev := reads[100].Start
	for _, tc := range []struct {
		name       string
		disconnect int64
		want       []int64
		after      bool
	}{
		{"before the change", prev - 1, []int64{size(1), size(2)}, true},
		{"at the change's Prev", prev, []int64{size(1), size(2), size(3)}, false},
		{"unknown", 0, []int64{size(1), size(2), size(3)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := anchors.Find(reads, tc.disconnect)
			check(t, r, tc.want, "")
			want := []anchors.Excluded{{Anchor: anchors.Anchor{Index: 149, Prev: reads[148], At: reads[149], Frames: 7680},
				Why: "last size change (close flush)"}}
			if tc.after {
				want = slices.Insert(want, 0, anchors.Excluded{Anchor: anchors.Anchor{Index: 101, Prev: reads[100], At: reads[101], Frames: 5760},
					Why: "after recorder disconnect"})
			}
			if !reflect.DeepEqual(r.Excluded, want) {
				t.Errorf("excluded %+v, want %+v", r.Excluded, want)
			}
		})
	}
}
