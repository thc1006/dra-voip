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

package metrics

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

// JournalTimes adds totals up and serves them as a summary of each op.
func TestJournalTimes(t *testing.T) {
	j := &JournalTimes{}
	j.Add(2, 0.125, 1, 0.5)
	j.Add(1, 0.125, 0, 0)
	want := `# HELP dra_voip_node_journal_write_seconds Time the node's relay gate journals took to write or to sync records, by op.
# TYPE dra_voip_node_journal_write_seconds summary
dra_voip_node_journal_write_seconds_sum{op="sync"} 0.5
dra_voip_node_journal_write_seconds_count{op="sync"} 1
dra_voip_node_journal_write_seconds_sum{op="write"} 0.25
dra_voip_node_journal_write_seconds_count{op="write"} 3
`
	if err := testutil.CollectAndCompare(j, strings.NewReader(want)); err != nil {
		t.Error(err)
	}
}

// Node serves the gate metrics: one counter and a summary of two ops.
func TestNodeGateMetrics(t *testing.T) {
	n, err := testutil.GatherAndCount(NewRegistry(Node()...), "dra_voip_node_gate_unknown_total", "dra_voip_node_journal_write_seconds")
	if err != nil || n != 3 {
		t.Errorf("gate metrics gathered: %d series, %v; want 3", n, err)
	}
}
