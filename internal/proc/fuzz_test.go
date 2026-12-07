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

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

func FuzzStatusNSpid(f *testing.F) {
	f.Add("Name:\tsleep\nNSpid:\t117\t1\nNSsid:\t1\n", 117)
	f.Add("NSpid:\t117\n", 117)
	f.Add("NSpid:\t117\t201\t1\n", 117)
	f.Add("NSpid: 117 2\n", 117)
	f.Add("NSpid:\t118\t1\n", 117)
	f.Add("NSpid:\t117\t1\t1\n", 117)
	f.Fuzz(func(t *testing.T, status string, pid int) {
		if !privateInit(status, pid) {
			return
		}
		for line := range strings.Lines(status) {
			if v, ok := strings.CutPrefix(line, "NSpid:"); ok {
				if f := strings.Fields(v); len(f) != 2 || f[0] != strconv.Itoa(pid) || f[1] != "1" {
					t.Fatalf("accepted NSpid %q for %d", f, pid)
				}
				return
			}
		}
		t.Fatal("accepted a status without NSpid")
	})
}

func FuzzCgroup(f *testing.F) {
	for _, tc := range cgroupForms {
		f.Add(tc.line)
	}
	f.Fuzz(func(t *testing.T, cg string) {
		for _, uid := range PodUIDsInCgroup(cg) {
			if !isUID(uid, '-') {
				t.Fatalf("not a UID: %q", uid)
			}
			if !strings.Contains(cg, "pod"+uid) && !strings.Contains(cg, "-pod"+systemd(uid)+".slice") {
				t.Fatalf("%q not named in %q", uid, cg)
			}
		}
	})
}

func FuzzStat(f *testing.F) {
	f.Add("sleep", uint64(4242))
	f.Add("a b", uint64(1))
	f.Add("x) S 1 2", uint64(99))
	f.Add(") (", uint64(0))
	f.Fuzz(func(t *testing.T, comm string, ticks uint64) {
		stat := fmt.Sprintf("42 (%s) S 1 42 42 0 -1 4194560 100 0 0 0 1 2 0 0 20 0 1 0 %d 2240512 200 18446744073709551615\n", comm, ticks)
		if got, err := startTicks([]byte(stat)); err != nil || got != ticks {
			t.Fatalf("comm %q: got %d, %v, want %d", comm, got, err, ticks)
		}
	})
}
