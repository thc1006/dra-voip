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

package g0b

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g2"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

var m20Stop = baseline.Item{CaseID: "M20", Variant: "stop-relay"}

// The relay of ua-a's call is kept when that of ua-c's, which is not in the
// capture, is not known, and media after its stop still fails the run.
func TestStopRelayOneKnown(t *testing.T) {
	d, rc := recordedG2(t, m20Stop)
	r := stopRun(t, d, rc)
	if err := (labOps{d}).chooseRelay(rc, m01); err == nil {
		t.Error("chooseRelay() without a call of ua-c: no error")
	}
	var kept map[string]any
	if _, err := readTopology(filepath.Join(rc.Dir, topologyFile), &kept); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(kept["Sets"], kept["RelayUnknown"]); got != "map[ua-a:1 ua-c:1] [ua-c]" {
		t.Errorf("topology.json: sets and callers without a known relay %s; want ua-a in relay-1's set 1, and ua-c", got)
	}
	if v, failed := stopVerdict(t, rc, r); v != "FAIL" || !slices.Contains(failed, judge.NegativeArrival) {
		t.Errorf("verdict %s, failed %q; want FAIL by negative-arrival", v, failed)
	}
}

// stopRun returns rc's run.json, after its stop read the relay of ua-a's call.
func stopRun(t *testing.T, d Deps, rc RunContext) runjson.Run {
	t.Helper()
	if _, err := watchPick(t.Context(), d, rc, m01, time.Second); err == nil || !strings.Contains(err.Error(), "Pods of relay relay-1") {
		t.Fatalf("watchPick() without a Pod = %v, want that relay-1 has none", err)
	}
	return readRun(t, rc.Dir)
}

// stopVerdict is the verdict of rc's analysis, with the kinds that failed.
func stopVerdict(t *testing.T, rc RunContext, r runjson.Run) (string, []judge.Kind) {
	t.Helper()
	res, err := analyzeItem(rc.Dir, rc.Item.Item, rc.Item.Oracle)
	if err != nil {
		t.Fatal(err)
	}
	r.Judgments = nil
	var failed []judge.Kind
	for _, j := range res.Seen.Judgments {
		r.Judgments = append(r.Judgments, g0a.Judgment(j))
		if j.Result == judge.Fail {
			failed = append(failed, j.Kind)
		}
	}
	return string(g2.Verdict(r, nil, "judgment").Value), failed
}
