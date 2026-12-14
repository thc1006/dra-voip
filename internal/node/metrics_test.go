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
	"context"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"

	"github.com/thc1006/dra-voip/internal/metrics"
	"github.com/thc1006/dra-voip/internal/state"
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

// histogram returns the sample count and sum of h's series with labels.
func histogram(t *testing.T, h *prometheus.HistogramVec, labels ...string) (uint64, float64) {
	t.Helper()
	var m dto.Metric
	if err := h.WithLabelValues(labels...).(prometheus.Metric).Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetHistogram().GetSampleCount(), m.GetHistogram().GetSampleSum()
}

// Each claim's Prepare is observed by its result.
func TestPrepareSeconds(t *testing.T) {
	metrics.PrepareSeconds.Reset()
	tn := newTestNode(t)
	tn.prepared(t)
	unallocated := testClaim("6c5c9b2e-1d1f-4b7a-9a43-0d3c2a1b4e5f")
	unallocated.Status.Allocation = nil
	if _, err := tn.prepareClaim(t, unallocated); err == nil {
		t.Fatal("prepared a claim with no allocation")
	}
	for _, c := range []struct {
		result string
		want   uint64
	}{{"ok", 1}, {"error", 1}, {"retry", 0}} {
		if n, _ := histogram(t, metrics.PrepareSeconds, c.result); n != c.want {
			t.Errorf("Prepares with result %s: %d, want %d", c.result, n, c.want)
		}
	}
}

// A block's time in a state is observed when it moves on, by CLOCK_BOOTTIME,
// unless it entered the state in another boot.
func TestBlockStateSeconds(t *testing.T) {
	metrics.BlockStateSeconds.Reset()
	tn := newTestNode(t)
	move := func(to string) {
		t.Helper()
		err := tn.commitBlockState(context.Background(), testBlock, func(*ledgerTx, state.BlockRecord) (string, error) { return to, nil })
		if err != nil {
			t.Fatal(err)
		}
	}
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
			b.State, b.StateBootID = "Cleaning", testPod // a UUID of another boot
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	move("Cooling")
	tn.Boottime = func() int64 { return 42 + int64(30*time.Second) }
	move("Quarantined")
	if n, _ := histogram(t, metrics.BlockStateSeconds, "Cleaning", "Cooling"); n != 0 {
		t.Errorf("%d observations of a state entered in another boot, want 0", n)
	}
	if n, sum := histogram(t, metrics.BlockStateSeconds, "Cooling", "Quarantined"); n != 1 || sum != 30 {
		t.Errorf("Cooling to Quarantined: %d observations, %v s; want 1 of 30 s", n, sum)
	}
}
