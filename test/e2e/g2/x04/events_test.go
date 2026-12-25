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
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

func TestWorkerRecord(t *testing.T) {
	// p1 is the Pod deleted at 30, p2 the one that replaced it.
	p1 := record(ev{"p1", 10, "start", nil}, ev{"p1", 20, "block-state", nil}, ev{"p1", 30, "stop", nil})
	p2 := record(ev{"p2", 40, "start", nil}, ev{"p2", 50, "block-state", nil})
	other := p2[0]
	other.BootID, other.Boottime = "b0", 99
	changed := p1[1]
	changed.Boottime = 21
	for _, tc := range []struct {
		name string
		logs [][]events.Event
		want string
	}{
		{"two Pods", [][]events.Event{p2, p1}, "p1 1 10, p1 2 20, p1 3 30, p2 1 40, p2 2 50"},
		{"an event in two logs", [][]events.Event{p1, p1[1:], p2}, "p1 1 10, p1 2 20, p1 3 30, p2 1 40, p2 2 50"},
		{"another boot", [][]events.Event{p1[:2], {other}}, "p2 1 99, p1 1 10, p1 2 20"},
		{"differs", [][]events.Event{p1, {changed}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for i, l := range tc.logs {
				var b strings.Builder
				b.WriteString("level=INFO msg=\"node started\"\n")
				for _, e := range l {
					j, _ := json.Marshal(e)
					b.WriteString(events.Prefix + string(j) + "\n")
				}
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("node-worker-a-node-%d.log", i)), []byte(b.String()), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			rec, err := workerRecord(dir)
			var got []string
			for _, e := range rec {
				got = append(got, fmt.Sprint(e.Process, " ", e.Seq, " ", e.Boottime))
			}
			if tc.want == "" {
				if err == nil {
					t.Errorf("workerRecord() = %q, want an error", got)
				}
				return
			}
			if err != nil || strings.Join(got, ", ") != tc.want {
				t.Errorf("workerRecord() = %q, %v; want %s", got, err, tc.want)
			}
		})
	}
}

func TestWorkerRecordNoLog(t *testing.T) {
	if _, err := workerRecord(t.TempDir()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("workerRecord() error = %v, want %v", err, fs.ErrNotExist)
	}
}

// TestWorkerRecordBadLine has the middle and the last line of a Pod's log
// cut, with and without a second log that has them whole.
func TestWorkerRecordBadLine(t *testing.T) {
	var lines []string
	for _, e := range record(ev{"p1", 10, "start", nil}, ev{"p1", 20, "block-state", nil}, ev{"p1", 30, "block-state", nil}, ev{"p1", 40, "block-state", nil}) {
		j, _ := json.Marshal(e)
		lines = append(lines, events.Prefix+string(j)+"\n")
	}
	cut := lines[1][:len(lines[1])/2] + "\n"
	for _, tc := range []struct {
		name  string
		logs  []string
		n     int   // events, or 0 for an error
		until int64 // to which the record is whole
	}{
		{"one log", []string{lines[0] + cut + lines[2] + lines[3][:20]}, 2, 10},
		{"another has the lines", []string{lines[0] + cut + lines[2] + lines[3][:20], strings.Join(lines, "")}, 4, math.MaxInt64},
		{"nothing else", []string{cut}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for i, l := range tc.logs {
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("node-worker-a-node-%d.log", i)), []byte(l), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			rec, err := workerRecord(dir)
			if len(rec) != tc.n || (err != nil) != (tc.n == 0) {
				t.Fatalf("workerRecord() = %v, %v; want %d events, or an error if none", rec, err, tc.n)
			}
			if until, why := g1.Whole(rec); tc.n > 0 && until != tc.until {
				t.Errorf("g1.Whole() = %d, %q; want %d", until, why, tc.until)
			}
		})
	}
}
