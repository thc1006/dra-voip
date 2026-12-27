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

package m04

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

func TestLoaded(t *testing.T) {
	av := addAt.Add(4700 * time.Millisecond)
	full := func() map[int64]int {
		m := map[int64]int{}
		for s := addAt.Unix() - 5; s <= av.Unix()+5; s++ {
			m[s] = 30
		}
		return m
	}
	for _, tc := range []struct {
		name   string
		av     time.Time // av when not zero
		change func(m map[int64]int)
		want   string // in the error; "" for none
	}{
		{name: "passes", change: func(map[int64]int) {}},
		{name: "short in the step", change: func(m map[int64]int) { m[addAt.Unix()+2] = 29 }, want: "29 load calls in the second from 12:00:23.000"},
		{name: "none in av's second", change: func(m map[int64]int) { delete(m, av.Unix()) }, want: "0 load calls"},
		{name: "short outside the step", change: func(m map[int64]int) { m[addAt.Unix()-1], m[av.Unix()+1] = 3, 3 }},
		{name: "short in add's second", change: func(m map[int64]int) { m[addAt.Unix()] = 29 }, want: "29 load calls in the second from 12:00:21.000"},
		{name: "over the rate", change: func(m map[int64]int) { m[addAt.Unix()+1] = 31 }},
		{name: "add and av in one second", av: addAt.Add(300 * time.Millisecond), change: func(m map[int64]int) { m[addAt.Unix()+1] = 0 }},
		{name: "add and av in one second, short", av: addAt.Add(300 * time.Millisecond), change: func(m map[int64]int) { m[addAt.Unix()] = 0 },
			want: "0 load calls in the second from 12:00:21.000"},
	} {
		m := full()
		tc.change(m)
		end := av
		if !tc.av.IsZero() {
			end = tc.av
		}
		err := Loaded(m, addAt, end)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want) || !errors.Is(err, ErrVoid)) {
			t.Errorf("%s: Loaded() = %v, want %q and void", tc.name, err, tc.want)
		}
	}
}

func TestReadIn(t *testing.T) {
	av := addAt.Add(10 * time.Second)
	// version is the record at generation gen, after, with request nonce
	// of sets and the answer to nonce.
	version := func(after time.Duration, gen int64, nonce string, sets ...int32) Watched {
		return Watched{addAt.Add(after), v1alpha1.EndpointOwnership{ObjectMeta: metav1.ObjectMeta{Name: "demo.10.89.0.3"},
			Status: v1alpha1.EndpointOwnershipStatus{Generation: gen, WitnessRequest: v1alpha1.WitnessRequest{Nonce: nonce, SetIDs: sets},
				Witness: v1alpha1.Witness{Nonce: nonce}}}}
	}
	for _, tc := range []struct {
		name  string
		watch []Watched
		want  string // in the error; "" for none
	}{
		{name: "within 5 s", watch: []Watched{version(0, 4, "n1", 5001), version(6*time.Second, 4, "n2", 5001, 5002), version(9*time.Second, 5, "n2", 5001, 5002)}},
		{name: "seen after av by the driver's clock", watch: []Watched{version(6*time.Second, 4, "n2", 5001, 5002), version(10200*time.Millisecond, 5, "n2", 5001, 5002)}},
		{name: "first seen too early", watch: []Watched{version(4*time.Second, 4, "n2", 5001, 5002), version(9*time.Second, 5, "n2", 5001, 5002)},
			want: "witness request n2 appeared at 12:00:25.000, 6s before"},
		{name: "no request of set 2", watch: []Watched{version(6*time.Second, 4, "n2", 5001), version(9*time.Second, 5, "n2", 5001)},
			want: "no witness request named set 5002"},
		{name: "first seen 5 s before av", watch: []Watched{version(5*time.Second, 4, "n2", 5001, 5002), version(9*time.Second, 5, "n2", 5001, 5002)}},
		{name: "first seen 5.001 s before av", watch: []Watched{version(4999*time.Millisecond, 4, "n2", 5001, 5002), version(9*time.Second, 5, "n2", 5001, 5002)},
			want: "5.001s before"},
		{name: "a version without a request", watch: []Watched{version(6*time.Second, 4, "")}, want: "no witness request named set 5002"},
	} {
		if err := ReadIn(tc.watch, av, 5002); tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: ReadIn() = %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestJudgeLoadSetup(t *testing.T) {
	result, reasons := JudgeLoad(passing(t))
	if result != Invalid || len(reasons) != 1 || !strings.HasPrefix(reasons[0], "setup: ") {
		t.Errorf("JudgeLoad of a run without the files after the addition = %s, %q; want INVALID for the setup", result, reasons)
	}
}

// loadRun is fullRun with load calls: LoadRate a second, prefix L-, from
// 2 s before the addition to 2 s after block 2's Available, but rate(s)
// in second s when rate gives one, answered ok in relay-1's journal and
// offered in its log.
func loadRun(t *testing.T, rate func(s int64) (int, bool)) string {
	t.Helper()
	dir := fullRun(t)
	r, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	av, ok := r.Available(runBlock2)
	if !ok {
		t.Fatal("no Available event of block 2 in testdata/run")
	}
	calls := []string{runA}
	var log strings.Builder
	for s := r.Add.Unix() - 2; s <= av.Unix()+2; s++ {
		n, ok := rate(s)
		if !ok {
			n = LoadRate
		}
		for i := range n {
			c := fmt.Sprintf("L-%d-%d@sipp", s, i)
			calls = append(calls, c)
			fmt.Fprintf(&log, "[%d.%03d] INFO: [%s]: [control] Received command 'offer' from 10.89.0.3:2223\n", s, 10*i, c)
		}
	}
	if err := os.Remove(filepath.Join(dir, "ng-relay-1.journal")); err != nil {
		t.Fatal(err)
	}
	offers(t, filepath.Join(dir, "ng-relay-1.journal"), calls...)
	if err := os.MkdirAll(filepath.Join(dir, "load"), 0o755); err != nil ||
		os.WriteFile(filepath.Join(dir, "load", "prefix.txt"), []byte("L-\n"), 0o644) != nil ||
		os.WriteFile(filepath.Join(dir, "summary", "relay-relay-1.log"), []byte(log.String()), 0o644) != nil {
		t.Fatal("cannot write the load evidence")
	}
	return dir
}

func TestJudgeLoad(t *testing.T) {
	t.Parallel()
	full := func(int64) (int, bool) { return 0, false }
	quarantined := func(t *testing.T, dir string) {
		edit(t, dir, "blockquarantines.json", func(string) string {
			return `{"items": [{"metadata": {"name": "q1"}, "spec": {"block": "ep-902432758676033840c9ab3f"}}]}`
		})
	}
	// seenEarly has the watch see each version 10 s earlier.
	seenEarly := func(t *testing.T, dir string) {
		edit(t, dir, "eo-watch.jsonl", func(s string) string {
			var out strings.Builder
			for l := range strings.Lines(s) {
				var w struct {
					At    float64         `json:"at"`
					Event json.RawMessage `json:"event"`
				}
				if err := json.Unmarshal([]byte(l), &w); err != nil {
					t.Fatal(err)
				}
				w.At -= 10
				b, _ := json.Marshal(w)
				out.Write(append(b, '\n'))
			}
			return out.String()
		})
	}
	addSecond := func(t *testing.T) int64 {
		t.Helper()
		b, err := os.ReadFile("testdata/run/add-time.txt")
		if err != nil {
			t.Fatal(err)
		}
		var ns int64
		if _, err := fmt.Sscan(string(b), &ns); err != nil {
			t.Fatal(err)
		}
		return time.Unix(0, ns).Unix()
	}
	for _, tc := range []struct {
		name   string
		rate   func(t *testing.T) func(int64) (int, bool)
		change func(t *testing.T, dir string)
		result Result
		reason string // what one reason starts with
		whole  bool   // reason is the whole reason
	}{
		{name: "passes", result: Pass},
		{name: "a short second in the step", rate: func(t *testing.T) func(int64) (int, bool) {
			add := addSecond(t)
			return func(s int64) (int, bool) { return LoadRate - 1, s == add+1 }
		}, result: Invalid, reason: "m04-load-rate: 29 load calls"},
		{name: "a short second before the step", rate: func(t *testing.T) func(int64) (int, bool) {
			add := addSecond(t)
			return func(s int64) (int, bool) { return 3, s == add-1 }
		}, result: Pass},
		{name: "the request seen 10 s earlier", change: seenEarly, result: Fail, reason: "m04-read: witness request"},
		{name: "the main variant fails", change: quarantined, result: Fail, reason: "m04: m04-not-held: "},
		{name: "the main variant is void", change: func(t *testing.T, dir string) {
			edit(t, dir, "samples.jsonl", func(s string) string { return s[:strings.Index(s, `{"at":179779496`)] })
		}, result: Invalid, reason: "m04: m04-kept: the samples do not cover 19:29:17.604 to 19:29:31.340: void", whole: true},
		{name: "A dropped", change: dropped, result: Fail, reason: "m04: m04-dropped: "},
		{name: "A's caller log cut before its BYE", change: cutBYE, result: Invalid, reason: "m04: m04-precondition: no BYE sent: void", whole: true},
		{name: "A's caller log cut and the request seen 10 s earlier", change: func(t *testing.T, dir string) {
			cutBYE(t, dir)
			seenEarly(t, dir)
		}, result: Fail, reason: "m04-read: witness request"},
		{name: "another block before the addition and the request seen 10 s earlier", change: func(t *testing.T, dir string) {
			records(t, dir, "before", func(eo *v1alpha1.EndpointOwnership) {
				eo.Spec.Blocks = append(eo.Spec.Blocks, v1alpha1.BlockEntry{Name: "b9"})
			})
			seenEarly(t, dir)
		}, result: Invalid, reason: "m04: m04-precondition: "},
		{name: "the main variant fails and no prefix", change: func(t *testing.T, dir string) {
			quarantined(t, dir)
			if err := os.Remove(filepath.Join(dir, "load", "prefix.txt")); err != nil {
				t.Fatal(err)
			}
		}, result: Fail, reason: "m04: m04-not-held: "},
		{name: "no prefix", change: func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "load", "prefix.txt")); err != nil {
				t.Fatal(err)
			}
		}, result: Invalid, reason: "setup: "},
		{name: "no counts", change: func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "counts.txt")); err != nil {
				t.Fatal(err)
			}
		}, result: Invalid, reason: "setup: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rate := full
			if tc.rate != nil {
				rate = tc.rate(t)
			}
			dir := loadRun(t, rate)
			if tc.change != nil {
				tc.change(t, dir)
			}
			result, reasons := JudgeLoad(dir)
			found := tc.reason == "" && len(reasons) == 0
			for _, r := range reasons {
				found = found || tc.reason != "" && (r == tc.reason || !tc.whole && strings.HasPrefix(r, tc.reason))
			}
			if result != tc.result || !found {
				t.Errorf("JudgeLoad() = %s, %q; want %s with a reason starting %q", result, reasons, tc.result, tc.reason)
			}
		})
	}
}
