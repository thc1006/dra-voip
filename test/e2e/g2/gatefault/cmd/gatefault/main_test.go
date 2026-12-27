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
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	var out, errOut bytes.Buffer
	for _, args := range [][]string{nil, {"judge", "M14", t.TempDir()}, {"faults"}, {"faults", "M13"}} {
		if code := run(args, &out, &errOut); code != 2 {
			t.Errorf("run(%q) = %d, want 2", args, code)
		}
	}
	out.Reset()
	if code := run([]string{"faults", "M16"}, &out, &errOut); code != 0 || out.String() != `[{"point":"gate/offer-reply-lost","action":"drop","count":1}]`+"\n" {
		t.Errorf("faults M16 = %d, %q", code, out.String())
	}
	// A run that left nothing is INVALID, for M16, for NG10, which is
	// judged from M16's run, and for each variant of M17 and NG11.
	for _, c := range []string{"M16", "NG10", "M17", "M17/before-child", "NG11/delete-delay", "NG11/early", "NG11/tombstone"} {
		dir := t.TempDir()
		out.Reset()
		if code := run([]string{"judge", c, dir}, &out, &errOut); code != 1 || !strings.HasPrefix(out.String(), c+": INVALID") {
			t.Errorf("judge %s of an empty directory = %d, %q", c, code, out.String())
		}
		var v struct {
			Case    string
			Verdict struct{ Value string }
		}
		b, err := os.ReadFile(filepath.Join(dir, "verdict.json"))
		if err == nil {
			err = json.Unmarshal(b, &v)
		}
		if err != nil || v.Case != c || v.Verdict.Value != "INVALID" {
			t.Errorf("verdict.json of %s = %+v, %v", c, v, err)
		}
	}
}
