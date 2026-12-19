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
	"testing"
)

func TestRunSteps(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"steps", "replay"}, &out, &errOut); code != 0 || out.String() != "0\n1\n2\n3\n4\n5\n10\n11\n12\n13\n14\n15\n16\n17\n18\n19\nreplay\n20\n" {
		t.Errorf("x04 steps replay = %d, %q (%s)", code, out.String(), errOut.String())
	}
	for _, args := range [][]string{{"steps", "hold"}, {"steps"}, {"judge"}} {
		out.Reset()
		if code := run(args, &out, &errOut); code != 2 || out.Len() > 0 {
			t.Errorf("x04 %q = %d, %q; want 2 and no output", args, code, out.String())
		}
	}
}
