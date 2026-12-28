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
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

var addAt = time.Date(2026, 12, 20, 12, 0, 21, 0, time.UTC)

func TestReadWatch(t *testing.T) {
	b := []byte(`{"at": 1797768021.25, "event": {"type": "MODIFIED", "object": {"metadata": {"name": "demo.10.89.0.3"},` +
		` "status": {"witnessRequest": {"nonce": "n1", "setIDs": [5001, 5002]}}}}}` + "\n")
	w, err := ReadWatch(b)
	if err != nil || len(w) != 1 || !w[0].At.Equal(addAt.Add(250*time.Millisecond)) || w[0].EO.Status.WitnessRequest.Nonce != "n1" {
		t.Errorf("ReadWatch() = %+v, %v; want one version at %v with request n1", w, err, addAt.Add(250*time.Millisecond))
	}
	if w, err := ReadWatch(slices.Concat(b, []byte("{\n"), b)); len(w) != 3 || w[1].EO.Name != "" || err == nil || !strings.Contains(err.Error(), "watch line 2") {
		t.Errorf("ReadWatch() with line 2 cut = %+v, %v; want a zero version there and an error of line 2", w, err)
	}
}

func TestWitness(t *testing.T) {
	// version is the record at generation gen, with request req and the
	// answer w.
	version := func(gen int64, req v1alpha1.WitnessRequest, w v1alpha1.Witness) Watched {
		return Watched{addAt, v1alpha1.EndpointOwnership{ObjectMeta: metav1.ObjectMeta{Name: "demo.10.89.0.3"},
			Spec:   v1alpha1.EndpointOwnershipSpec{Blocks: []v1alpha1.BlockEntry{{KamailioSetID: 5001}, {KamailioSetID: 5002}}},
			Status: v1alpha1.EndpointOwnershipStatus{Generation: gen, WitnessRequest: req, Witness: w}}}
	}
	old := v1alpha1.Witness{Nonce: "n1", Source: "kamailio"}
	request := v1alpha1.WitnessRequest{Nonce: "n2", SetIDs: []int32{5001, 5002}}
	upUntil := time.Date(2026, 12, 20, 19, 31, 30, 0, time.UTC)
	answer := v1alpha1.Witness{Nonce: "n2", Source: "kamailio", ReadTime: "2026-12-20T19:29:26.26Z", ClosedSetIDs: []int32{5002},
		Counts: []v1alpha1.WitnessCount{{SetID: 5001, ClaimUID: "u1", Epoch: "e1", Dialogs: 1}}}
	for _, tc := range []struct {
		name   string
		change func(req *v1alpha1.WitnessRequest, w *v1alpha1.Witness)
		commit bool   // the generation advances after the answer
		quiet  bool   // no dialog is required on set 1, as in WorkerB
		want   string // in the error; "" for none
	}{
		{name: "passes", change: func(*v1alpha1.WitnessRequest, *v1alpha1.Witness) {}, commit: true},
		{name: "no request of set 2", change: func(req *v1alpha1.WitnessRequest, _ *v1alpha1.Witness) { req.SetIDs = []int32{5001} },
			commit: true, want: "no witness request named set 5002"},
		{name: "no answer before the commit", change: func(_ *v1alpha1.WitnessRequest, w *v1alpha1.Witness) { *w = old },
			commit: true, want: "no witness request named set 5002"},
		{name: "no commit", change: func(*v1alpha1.WitnessRequest, *v1alpha1.Witness) {}, want: "void"},
		{name: "set 2 open", change: func(_ *v1alpha1.WitnessRequest, w *v1alpha1.Witness) { w.ClosedSetIDs = nil },
			commit: true, want: "closed sets [], want kamailio and set 5002"},
		{name: "A not counted", change: func(_ *v1alpha1.WitnessRequest, w *v1alpha1.Witness) { w.Counts = nil },
			commit: true, want: "counts no dialog on set 5001"},
		{name: "A counted with no dialog", change: func(_ *v1alpha1.WitnessRequest, w *v1alpha1.Witness) { w.Counts[0].Dialogs = 0 },
			commit: true, want: "counts no dialog on set 5001"},
		{name: "not from Kamailio", change: func(_ *v1alpha1.WitnessRequest, w *v1alpha1.Witness) { w.Source = "none" },
			commit: true, want: `has source "none"`},
		{name: "another epoch on set 1", change: func(_ *v1alpha1.WitnessRequest, w *v1alpha1.Witness) {
			w.Counts = append(w.Counts, v1alpha1.WitnessCount{SetID: 5001, ClaimUID: "u1", Epoch: "e0", Dialogs: 1})
		}, commit: true, want: "counts set 5001 under claim u1 epoch e0"},
		{name: "no dialog, read after A ended", change: func(_ *v1alpha1.WitnessRequest, w *v1alpha1.Witness) {
			w.Counts, w.ReadTime = nil, "2026-12-20T19:31:30Z"
		}, commit: true},
		{name: "no dialog, none required", change: func(_ *v1alpha1.WitnessRequest, w *v1alpha1.Witness) { w.Counts[0].Dialogs = 0 },
			commit: true, quiet: true},
		{name: "another claim, no dialog required", change: func(_ *v1alpha1.WitnessRequest, w *v1alpha1.Witness) {
			w.Counts = []v1alpha1.WitnessCount{{SetID: 5001, ClaimUID: "u9", Epoch: "e1"}}
		}, commit: true, quiet: true, want: "counts set 5001 under claim u9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, w := request, answer
			req.SetIDs, w.Counts = slices.Clone(request.SetIDs), slices.Clone(answer.Counts)
			tc.change(&req, &w)
			watch := []Watched{version(4, v1alpha1.WitnessRequest{Nonce: "n1", SetIDs: []int32{5001}}, old),
				version(4, req, old), version(4, req, w)}
			if tc.commit {
				// A later request of the periodic round does not count.
				later := v1alpha1.WitnessRequest{Nonce: "n3", SetIDs: []int32{5001, 5002}}
				watch = append(watch, version(5, req, w), version(5, later, w), version(5, later, v1alpha1.Witness{Nonce: "n3"}))
			}
			until := upUntil
			if tc.quiet {
				until = time.Time{}
			}
			err := Witness(watch, 5001, 5002, "u1", "e1", until)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Witness() = %v, want %q", err, tc.want)
			}
		})
	}
	// other is another record's version at generation gen.
	other := func(gen int64) Watched {
		return Watched{addAt, v1alpha1.EndpointOwnership{ObjectMeta: metav1.ObjectMeta{Name: "demo.10.89.0.4"},
			Status: v1alpha1.EndpointOwnershipStatus{Generation: gen}}}
	}
	for _, tc := range []struct {
		name  string
		watch []Watched
		want  string // in the error; "" for none
	}{
		{name: "another record steps before the commit", watch: []Watched{other(7), version(4, request, old), other(8),
			version(4, request, answer), other(9), version(5, request, answer)}},
		{name: "only another record steps", watch: []Watched{other(7), version(4, request, old), version(4, request, answer), other(8)},
			want: "advanced its generation: void"},
		{name: "a lost line before an unasked commit", watch: []Watched{version(4, v1alpha1.WitnessRequest{}, old), {}, version(5, v1alpha1.WitnessRequest{}, old)},
			want: "eo-watch.jsonl lacks a line, and shows no answered request that named set 5002: void"},
	} {
		if err := Witness(tc.watch, 5001, 5002, "u1", "e1", upUntil); tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: Witness() = %v, want %q", tc.name, err, tc.want)
		}
	}
	if err := Witness(nil, 5001, 5002, "u1", "e1", upUntil); !errors.Is(err, ErrVoid) {
		t.Errorf("Witness of an empty watch = %v, want void", err)
	}
}

func TestNotHeld(t *testing.T) {
	const unread = `failed to open log file "/var/log/pods/x/0.log": open /var/log/pods/x/0.log: permission denied`
	const quiet = "2026/12/20 12:00:25 WARN periodic round failed err=\"witness: watch ended\"\n"
	q := func(block string) []v1alpha1.BlockQuarantine {
		return []v1alpha1.BlockQuarantine{{ObjectMeta: metav1.ObjectMeta{Name: "q1"}, Spec: v1alpha1.BlockQuarantineSpec{Block: block}}}
	}
	for _, tc := range []struct {
		name string
		log  string
		qs   []v1alpha1.BlockQuarantine
		want string // in the error; "" for none
		void bool
	}{
		{name: "passes", log: quiet, qs: q("b3")},
		{name: "held on block 1", log: quiet + "2026/12/20 12:00:26 WARN periodic round failed err=\"the witness shows dialogs on block b1\"\n",
			want: "dialogs held back the addition"},
		{name: "held on set 1", log: "2026/12/20 12:00:27 WARN periodic round failed err=\"the witness shows dialogs 1 on set 5001\"\n",
			want: "dialogs held back the addition"},
		{name: "another set", log: "2026/12/20 12:00:27 WARN periodic round failed err=\"the witness shows dialogs 1 on set 50011\"\n"},
		{name: "before the addition", log: "2026/12/20 12:00:19 WARN periodic round failed err=\"the witness shows dialogs on block b1\"\n"},
		{name: "block 2 quarantined", qs: q("b2"), want: "BlockQuarantine q1 names block b2"},
		{name: "in the second of the addition", log: "2026/12/20 12:00:21 WARN periodic round failed err=\"the witness shows dialogs on block b1\"\n",
			want: "dialogs held back the addition"},
		{name: "at Available", log: "2026/12/20 12:00:31 WARN periodic round failed err=\"the witness shows dialogs on block b1\"\n",
			want: "dialogs held back the addition"},
		{name: "after Available", log: "2026/12/20 12:00:32 WARN periodic round failed err=\"the witness shows dialogs on block b1\"\n"},
		{name: "kubelet's error after the log", log: quiet + unread, want: "did not read all of the log", void: true},
		{name: "held before kubelet's error", log: "2026/12/20 12:00:26 WARN periodic round failed err=\"the witness shows dialogs on block b1\"\n" + unread,
			want: "\nthe holder's log: kubelet did not read all of the log"},
		{name: "no log", want: "the log is empty", void: true},
		{name: "other lines", log: "short\n2026/12/20 12:00:26 INFO dialogs on block b1 kept\n"},
		{name: "after a long line", log: "dravoip-event {" + strings.Repeat("x", 70000) + "}\n" +
			"2026/12/20 12:00:26 WARN periodic round failed err=\"the witness shows dialogs on block b1\"\n", want: "dialogs held back the addition"},
	} {
		if err := NotHeld([]byte(tc.log), addAt, addAt.Add(10*time.Second), "b1", "b2", 5001, tc.qs); tc.want == "" && err != nil ||
			tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) || errors.Is(err, ErrVoid) != tc.void {
			t.Errorf("%s: NotHeld() = %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestUntouched(t *testing.T) {
	// version is record a at at s, with its first block's set set and a
	// request naming sets.
	version := func(s int, set int32, sets ...int32) Watched {
		return Watched{addAt.Add(time.Duration(s) * time.Second), v1alpha1.EndpointOwnership{ObjectMeta: metav1.ObjectMeta{Name: "a"},
			Spec:   v1alpha1.EndpointOwnershipSpec{Blocks: []v1alpha1.BlockEntry{{Name: "b1", KamailioSetID: set}}},
			Status: v1alpha1.EndpointOwnershipStatus{WitnessRequest: v1alpha1.WitnessRequest{Nonce: "n", SetIDs: sets}}}}
	}
	other := Watched{addAt, v1alpha1.EndpointOwnership{ObjectMeta: metav1.ObjectMeta{Name: "b"},
		Status: v1alpha1.EndpointOwnershipStatus{WitnessRequest: v1alpha1.WitnessRequest{SetIDs: []int32{5002}}}}}
	for _, tc := range []struct {
		name  string
		watch []Watched
		want  string // in the error; "" for none
		void  bool
	}{
		{name: "passes", watch: []Watched{version(0, 5001, 5001), other, version(9, 5001, 5001)}},
		{name: "a request of set 2", watch: []Watched{version(0, 5001, 5001), version(9, 5001, 5001, 5002)},
			want: "at 12:00:30.000 a had a witness request naming set 5002"},
		{name: "spec changed", watch: []Watched{version(0, 5001, 5001), version(9, 5009, 5001)}, want: "at 12:00:30.000 a's spec changed"},
		{name: "no version of a", watch: []Watched{other}, want: "the watch has no version of a", void: true},
	} {
		err := Untouched(tc.watch, "a", 5002)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) || errors.Is(err, ErrVoid) != tc.void {
			t.Errorf("%s: Untouched() = %v, want %q, void %v", tc.name, err, tc.want, tc.void)
		}
	}
}
