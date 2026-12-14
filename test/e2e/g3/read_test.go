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

package g3

import (
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestObservation(t *testing.T) {
	tests := []struct {
		name         string
		fails, voids []string
		want         runjson.JudgmentResult
	}{
		{name: "nothing wrong", want: "holds"},
		{name: "void", voids: []string{"no file"}, want: "void"},
		{name: "a fail wins over a void", fails: []string{"freed"}, voids: []string{"no file"}, want: "fail"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := observation("x", tt.fails, tt.voids); got.Result != tt.want {
				t.Errorf("observation(%q, %q) = %s, want %s", tt.fails, tt.voids, got.Result, tt.want)
			}
		})
	}
}
