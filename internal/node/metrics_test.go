//go:build linux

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

package node

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/thc1006/dra-voip/internal/metrics"
)

// blocksWant is the exposition of metrics.Blocks with one block, in
// state s.
func blocksWant(s string) string {
	var b strings.Builder
	b.WriteString("# HELP dra_voip_node_blocks Blocks of the node's record by state.\n# TYPE dra_voip_node_blocks gauge\n")
	for _, st := range []string{"Available", "Cleaning", "Cooling", "Draining", "Prepared", "Quarantined", "Retired", "Serving", "Starting"} {
		c := "0"
		if st == s {
			c = "1"
		}
		b.WriteString(`dra_voip_node_blocks{state="` + st + `"} ` + c + "\n")
	}
	return b.String()
}

// The block counts follow state.db, and a Quarantined block is also
// counted by its event's reason.
func TestCountBlocks(t *testing.T) {
	tn := newTestNode(t)
	if err := tn.countBlocks(); err != nil {
		t.Fatal(err)
	}
	if err := testutil.CollectAndCompare(metrics.Blocks, strings.NewReader(blocksWant("Available"))); err != nil {
		t.Error(err)
	}
	if n := testutil.CollectAndCount(metrics.QuarantinedBlocks); n != 0 {
		t.Errorf("%d quarantine reasons, want none", n)
	}

	tn.quarantineLate(t)
	if err := tn.countBlocks(); err != nil {
		t.Fatal(err)
	}
	if err := testutil.CollectAndCompare(metrics.Blocks, strings.NewReader(blocksWant("Quarantined"))); err != nil {
		t.Error(err)
	}
	if got := testutil.ToFloat64(metrics.QuarantinedBlocks.WithLabelValues("CleaningDeadline")); got != 1 {
		t.Errorf("Quarantined for CleaningDeadline = %v, want 1", got)
	}
}
