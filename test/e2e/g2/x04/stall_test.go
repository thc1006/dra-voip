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
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

func TestStalls(t *testing.T) {
	at := func(s int64) time.Time { return time.Unix(1000+s, 0) }
	for _, tc := range []struct {
		name, beats string
		end         int64
		want        []lab.Window
	}{
		{"every second", "1000000000000\n1001000000000\n1002000000000\n", 3, nil},
		{"a gap of 5 s", "1000000000000\n1005000000000\n", 5, nil},
		{"a gap of 6 s", "1000000000000\n1001000000000\n1007000000000\n", 7, []lab.Window{{From: at(1), To: at(7)}}},
		{"5 s after the last beat", "1000000000000\n", 5, nil},
		{"a broken beat", "1000000000000\nnow\n1002000000000\n", 3, nil},
		{"broken beats for 6 s", "1000000000000\nnow\n1006000000000\n", 7, []lab.Window{{From: at(0), To: at(6)}}},
		{"the last beat cut short", "1000000000000\n1001000000000\n10020", 3, nil},
		{"stalled at the end", "1000000000000\n1001000000000\n", 7, []lab.Window{{From: at(1), To: at(7)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "heartbeat.txt")
			if err := os.WriteFile(file, []byte(tc.beats), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := Stalls(file, at(tc.end))
			want := append([]lab.Window{{To: at(-5)}}, tc.want...)
			if err != nil || !slices.EqualFunc(got, want, func(a, b lab.Window) bool { return a.From.Equal(b.From) && a.To.Equal(b.To) }) {
				t.Errorf("Stalls() = %v, %v; want %v", got, err, want)
			}
		})
	}
}

func TestStallsBadFile(t *testing.T) {
	for _, tc := range []struct{ name, beats string }{{"no beat", ""}, {"not a time", "now\n"}, {"cut short", "1000000000"}} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "heartbeat.txt")
			if err := os.WriteFile(file, []byte(tc.beats), 0o644); err != nil {
				t.Fatal(err)
			}
			if got, err := Stalls(file, time.Unix(1001, 0)); err == nil {
				t.Errorf("Stalls() = %v, want an error", got)
			}
		})
	}
}
