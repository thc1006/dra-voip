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

package gatefault

import (
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// NG09 is judged from M10's run and NG10 from M16's, by that case's judge.
func TestJudges(t *testing.T) {
	want := map[string]func(string) ([]g1.Observation, error){"M10": M10, "M11": M11, "M16": M16, "M17": M17, "M17/before-child": M17BeforeChild, "NG05": NG05, "NG09": M10, "NG10": M16}
	if got := slices.Sorted(maps.Keys(Judges)); !slices.Equal(got, slices.Sorted(maps.Keys(want))) {
		t.Fatalf("Judges has %v, want %v", got, slices.Sorted(maps.Keys(want)))
	}
	for c, j := range want {
		if reflect.ValueOf(Judges[c]).Pointer() != reflect.ValueOf(j).Pointer() {
			t.Errorf("Judges[%s] is not the judge of its run", c)
		}
	}
}
