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

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRunSteps(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"steps", "replay"}, nil, &out, &errOut); code != 0 || out.String() != "0\n1\n2\n3\n4\n5\n10\n11\n12\n13\n14\n15\n16\n17\n18\n19\nreplay\n20\n" {
		t.Errorf("x04 steps replay = %d, %q (%s)", code, out.String(), errOut.String())
	}
	out.Reset()
	if code := run([]string{"uas", "replay"}, nil, &out, &errOut); code != 0 || out.String() != "ua-a:4000\nua-b:4000\nua-a:4100\nua-b:4100\n" {
		t.Errorf("x04 uas replay = %d, %q (%s)", code, out.String(), errOut.String())
	}
	for _, args := range [][]string{{"steps", "hold"}, {"uas", "hold"}, {"steps"}, {"judge"}} {
		out.Reset()
		if code := run(args, nil, &out, &errOut); code != 2 || out.Len() > 0 {
			t.Errorf("x04 %q = %d, %q; want 2 and no output", args, code, out.String())
		}
	}
}

func TestRunGuard(t *testing.T) {
	for _, tc := range []struct {
		name, in, out string
		code          int
	}{
		{"held", `{"items": [{"spec": {"setID": 1, "revision": 2, "claimUID": "c", "epoch": "e1", "candidate": true}, "status": {"revision": 2, "readBack": "Matched"}}]}`, "", 0},
		{"not held", `{"items": []}`, "0 sets are candidates of claim c, epoch e1; want 1\n", 1},
		{"not JSON", `{`, "", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			if code := run([]string{"guard", "c", "e1"}, strings.NewReader(tc.in), &out, &errOut); code != tc.code || out.String() != tc.out {
				t.Errorf("x04 guard c e1 = %d, %q (%s); want %d, %q", code, out.String(), errOut.String(), tc.code, tc.out)
			}
		})
	}
}
