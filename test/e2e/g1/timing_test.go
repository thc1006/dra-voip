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

package g1

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestStopwatch(t *testing.T) {
	for _, tc := range []struct {
		name string
		laps int // the phases that end before a failure, 3 for none
		want Timing
	}{
		{"every phase", 3, Timing{Variant: "v", SetupSeconds: 1, RunSeconds: 2, JudgeSeconds: 3, CleanupSeconds: 5}},
		{"setup fails", 0, Timing{Variant: "v", SetupSeconds: 1, CleanupSeconds: 5}},
		{"run fails", 1, Timing{Variant: "v", SetupSeconds: 1, RunSeconds: 2, CleanupSeconds: 5}},
		{"judge fails", 2, Timing{Variant: "v", SetupSeconds: 1, RunSeconds: 2, JudgeSeconds: 3, CleanupSeconds: 5}},
	} {
		synctest.Test(t, func(t *testing.T) {
			got := Timing{Variant: "v"}
			w := startStopwatch(&got)
			for i := range 3 {
				time.Sleep(time.Duration(i+1) * time.Second) //nolint:forbidigo // synctest's fake clock
				if i == tc.laps {
					break
				}
				w.lap()
			}
			w.stopRun()
			time.Sleep(5 * time.Second) //nolint:forbidigo // synctest's fake clock
			w.lap()
			if got != tc.want {
				t.Errorf("%s: timing %+v, want %+v", tc.name, got, tc.want)
			}
		})
	}
}
