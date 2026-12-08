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

package proc

import "testing"

func TestStartTicks(t *testing.T) {
	// Fields 3 to 24 after the command name; field 22 is 4242.
	rest := " S 1 1 1 0 -1 4194560 100 0 0 0 0 0 0 0 20 0 1 0 4242 0 0"
	for _, comm := range []string{"(sleep)", "(a b)", "(x) (y))"} {
		if got, err := StartTicks([]byte("17 " + comm + rest)); err != nil || got != 4242 {
			t.Errorf("StartTicks with %s = %d, %v, want 4242", comm, got, err)
		}
	}
	for _, stat := range []string{"17 sleep S 1", "17 (sleep) S 1 1"} {
		if _, err := StartTicks([]byte(stat)); err == nil {
			t.Errorf("StartTicks(%q) took a broken stat", stat)
		}
	}
}

func TestPrivateInit(t *testing.T) {
	for status, want := range map[string]bool{
		"Name:\tsleep\nNSpid:\t117\t1\n": true,
		"NSpid:\t117\n":                  false,
		"NSpid:\t117\t201\t1\n":          false,
		"NSpid:\t118\t1\n":               false,
		"Name:\tsleep\n":                 false,
	} {
		if got := privateInit(status, 117); got != want {
			t.Errorf("privateInit(%q, 117) = %v, want %v", status, got, want)
		}
	}
}
