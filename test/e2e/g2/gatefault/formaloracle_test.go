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

package gatefault

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/oracle"
)

// The formal calls of the gate fault cases, call A of M10 too, are judged by
// the oracle the lab's other formal runs have.
func TestLabFormalCallOracle(t *testing.T) {
	const approved = "d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae"
	for _, tc := range []struct{ name, start, log string }{
		{"M16", `x_start 1; wait "${placing[0]}"`, "x-1.log"},
		{"M10", `a_start; wait "$placing_a"`, "call-a.log"},
	} {
		out := filepath.Join(t.TempDir(), "run")
		if err := os.Mkdir(out, 0o755); err != nil {
			t.Fatal(err)
		}
		b, _, err := labRun(t, out, `echo '{"runID": "g3-run"}' >"$build/needs-revert"
g2_relay() { :; }
echo 'Confirmed peer address' >"$out/relay-R.log"
printf '#!/bin/sh\necho "$@"\n' >"$STAGE/bin/g0run"
chmod +x "$STAGE/bin/g0run"
`+tc.start, "GATEFAULT_CASE="+tc.name, "GATEFAULT_VARIANT=planned", "G3_PURPOSE=formal", "G3_SERIES=2", "G3_ATTEMPT=3", "G3_SEED=5")
		if err != nil {
			t.Fatalf("%s: %v:\n%s", tc.name, err, b)
		}
		got, err := os.ReadFile(filepath.Join(out, tc.log))
		_, args, _ := strings.Cut(string(got), " -oracle ")
		file, _, _ := strings.Cut(args, " ")
		if _, sum, lerr := oracle.LoadApproved(file); err != nil || lerr != nil || sum != approved {
			t.Errorf("%s: g0run got\n%s%v; the oracle is %s, %v; want %s", tc.name, got, err, sum, lerr, approved)
		}
	}
}
