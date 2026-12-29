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

package x04

import (
	"strings"
	"testing"
)

func TestCallUAs(t *testing.T) {
	const ab, cd, c = "ua-a:4000 ua-b:4000", " ua-c:4000 ua-d:4000", " ua-a:4100 ua-b:4100"
	for variant, want := range map[string]string{"main": ab + cd + c, "restart-before-drain": ab + cd + c, "refuse": ab + cd, "stale-sender": ab + cd, "replay": ab + c} {
		if got, err := CallUAs(variant); err != nil || strings.Join(got, " ") != want {
			t.Errorf("CallUAs(%q) = %q, %v; want %q", variant, got, err, want)
		}
	}
	if got, err := CallUAs("hold"); err == nil {
		t.Errorf("CallUAs(%q) = %q, want an error", "hold", got)
	}
}

func TestSteps(t *testing.T) {
	for _, tc := range []struct {
		variant, want string
	}{
		{"main", "0 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20"},
		{"restart-before-drain", "0 1 2 3 4 7 8 9 5 6 10 11 12 13 14 15 16 17 18 19 20"},
		{"refuse", "0 1 2 3 refuse 5 6 7 8 9 10 11 12 13 14 confirm-refused 20"},
		{"stale-sender", "0 1 2 3 4 5 6 7 8 9 10 forge 11 12 quarantine observe 20"},
		{"replay", "0 1 2 3 4 5 10 11 12 13 14 15 16 17 18 19 replay 20"},
	} {
		got, err := Steps(tc.variant)
		if err != nil || strings.Join(got, " ") != tc.want {
			t.Errorf("Steps(%q) = %q, %v; want %q", tc.variant, got, err, tc.want)
		}
	}
	if got, err := Steps("hold"); err == nil {
		t.Errorf("Steps(%q) = %q, want an error", "hold", got)
	}
}
