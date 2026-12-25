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

package ng11

import (
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// testdata/dlg.list is Kamailio's output for a call that rings, early-1,
// and one that was answered, answered-1, on the same relay.
func TestReadSamples(t *testing.T) {
	list, err := os.ReadFile("testdata/dlg.list")
	if err != nil {
		t.Fatal(err)
	}
	whole := "at 1000000000\n" + string(list) + "end\n"
	both := sample{at: time.Unix(1, 0), early: []string{"early-1"}, established: []string{"answered-1"}}
	for _, tc := range []struct {
		name, log, epoch string
		want             []sample
		err              string
	}{
		{"one", whole, "ep-1", []sample{both}, ""},
		{"no dialog", whole + "at 2000000000\nend\n", "ep-1", []sample{both, {at: time.Unix(2, 0)}}, ""},
		{"another epoch", whole, "ep-2", []sample{{at: time.Unix(1, 0)}}, ""},
		{"ended dialogs", strings.NewReplacer("state: 2", "state: 5", "state: 3", "state: 5").Replace(whole), "ep-1", []sample{{at: time.Unix(1, 0)}}, ""},
		{"confirmed", strings.Replace(whole, "state: 3", "state: 4", 1), "ep-1", []sample{both}, ""},
		{"cut", whole + whole[:200], "ep-1", []sample{both}, "ends inside a sample"},
		{"no end", whole[:len(whole)-4] + whole, "ep-1", nil, "has no end"},
		// As kamcmd 6.1.6 prints it, with exit status 0.
		{"Kamailio's error", whole + "at 2000000000\nerror: 500 - command dlg.list not found\nend\n", "ep-1", []sample{both}, "error: 500"},
		{"a dialog cut before its epoch", whole + "at 2000000000\n" + string(list[:strings.Index(string(list), "epoch:")]) + "end\n", "ep-1", []sample{both}, "cuts one"},
		{"no state", strings.Replace(whole, "state: 3\n", "", 1), "ep-1", nil, `answered-1 has state ""`},
		{"no start", string(list), "ep-1", nil, "is in no sample"},
		{"empty", "", "ep-1", nil, ""},
	} {
		got, err := readSamples([]byte(tc.log), "claim-1", tc.epoch)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: samples %+v, want %+v", tc.name, got, tc.want)
		}
		if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.err)
		}
	}
}
