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
	"testing"

	"github.com/thc1006/dra-voip/test/media/align"
)

func TestNCC(t *testing.T) {
	a := []int16{1, 5, -3, 8, 0, 2}
	neg := []int16{-1, -5, 3, -8, 0, -2}
	shift := []int16{101, 105, 97, 108, 100, 102}
	for _, c := range []struct {
		b    []int16
		want float64
	}{{a, 1}, {neg, -1}, {shift, 1}} {
		if got, ok := align.NCC(a, c.b); !ok || got < c.want-1e-12 || got > c.want+1e-12 {
			t.Errorf("NCC(%v, %v) = %v, %v, want %v", a, c.b, got, ok, c.want)
		}
	}
	if got, ok := align.NCC(a, []int16{7, 7, 7, 7, 7, 7}); ok {
		t.Errorf("constant: NCC = %v, want undefined", got)
	}
}

func TestPeak(t *testing.T) {
	x := []int16{3, -1, 4, -1, 5}
	wav := []int16{0, 0, 0, 0, 0, 0, 3, -1, 4, -1, 5, 2, 9, -4}
	pos, best, second, ok := align.Peak(wav, x, 0, 100)
	if !ok || pos != 6 || best < 1-1e-12 || second >= best {
		t.Errorf("Peak = %d, %v, %v, %v, want 6 with 1 and a lower second", pos, best, second, ok)
	}
	// The window of zeros has no correlation and is skipped.
	if pos, _, _, ok := align.Peak(wav, x, 0, 1); ok {
		t.Errorf("zeros only: Peak at %d, want none", pos)
	}
	if pos, _, _, ok := align.Peak(wav, x, 7, 9); !ok || pos < 7 || pos > 9 {
		t.Errorf("range 7 to 9: Peak at %d, %v", pos, ok)
	}

	// The second highest may come after the peak.
	two := []int16{3, -1, 4, -1, 5, 0, 0, 0, 3, -1, 4, -1, 6}
	want, _ := align.NCC(two[8:], x)
	if pos, _, second, _ := align.Peak(two, x, 0, 100); pos != 0 || second != want {
		t.Errorf("Peak = %d with second %v, want 0 with %v", pos, second, want)
	}
}
