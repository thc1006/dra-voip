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
		change func(m map[int64]int)
		want   string // in the error; "" for none
	}{
		{name: "passes", change: func(map[int64]int) {}},
		{name: "short in the step", change: func(m map[int64]int) { m[addAt.Unix()+2] = 29 }, want: "29 load calls in the second from 12:00:23.000"},
		{name: "none in av's second", change: func(m map[int64]int) { delete(m, av.Unix()) }, want: "0 load calls"},
		{name: "short outside the step", change: func(m map[int64]int) { m[addAt.Unix()-1], m[av.Unix()+1] = 3, 3 }},
	} {
		m := full()
		tc.change(m)
		err := Loaded(m, addAt, av)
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
