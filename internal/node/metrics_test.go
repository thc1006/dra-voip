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
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/metrics"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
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
	quarantined := `# HELP dra_voip_node_quarantined_blocks Quarantined blocks of the node's record by the reason of their last quarantine event.
# TYPE dra_voip_node_quarantined_blocks gauge
dra_voip_node_quarantined_blocks{reason="CleaningDeadline"} 1
`
	if err := testutil.CollectAndCompare(metrics.QuarantinedBlocks, strings.NewReader(quarantined)); err != nil {
		t.Error(err)
	}

	tn.retireSpec()
	if err := errors.Join(tn.RetireBlocks(t.Context()), tn.countBlocks()); err != nil {
		t.Fatal(err)
	}
	if err := testutil.CollectAndCompare(metrics.Blocks, strings.NewReader(blocksWant("Retired"))); err != nil {
		t.Error(err)
	}
	if n := testutil.CollectAndCount(metrics.QuarantinedBlocks); n != 0 {
		t.Errorf("%d quarantine reasons after the block retired, want none", n)
	}
}

// Each round of a running node counts its blocks.
func TestRunCountsBlocks(t *testing.T) {
	metrics.Blocks.Reset()
	tn := newTestNode(t)
	tn.api.eo = testEO()
	tn.api.put(v1alpha1.EndpointOwnershipStatus{})
	startRun(t, tn)
	available := metrics.Blocks.WithLabelValues("Available")
	for deadline := time.Now().Add(10 * time.Second); testutil.ToFloat64(available) != 1; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("Available blocks %v after 10 s, want 1", testutil.ToFloat64(available))
		}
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
	if _, err := tn.prepareClaim(t, testClaim("7a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d")); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("Prepare of a block another claim holds: %v, want ErrRetry", err)
	}
	for _, result := range []string{"ok", "error", "retry"} {
		if n, _ := histogram(t, metrics.PrepareSeconds, result); n != 1 {
			t.Errorf("Prepares with result %s: %d, want 1", result, n)
		}
	}
	// The retried Prepare read state.db, longer than the clock's resolution.
	if _, sum := histogram(t, metrics.PrepareSeconds, "retry"); sum <= 0 {
		t.Errorf("retried Prepare took %v s, want more than 0", sum)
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

// A quiet window that starts again is counted by why: the counter made
// again in this boot, or a new boot. The first window is not counted.
func TestQuietWindowRestarts(t *testing.T) {
	restarts := func(reason string) float64 {
		return testutil.ToFloat64(metrics.QuietWindowRestarts.WithLabelValues(reason))
	}
	metrics.QuietWindowRestarts.Reset()
	tn := newTestNode(t)
	tn.drained(t, "")
	tn.Media = media(5)
	tn.cleaned(t)
	if n := testutil.CollectAndCount(metrics.QuietWindowRestarts); n != 0 {
		t.Errorf("%d restart series after the first window, want 0", n)
	}
	tn.Media = func(context.Context, string) (MediaCount, error) {
		return MediaCount{Packets: 5, Handle: 10, Table: 3}, nil
	}
	tn.cleaned(t)
	tn.cleaned(t)
	if restarts("counter") != 1 {
		t.Errorf("counter restarts %v, want 1", restarts("counter"))
	}
	tn.reboot(t)
	tn.cleaned(t)
	if restarts("boot") != 1 || restarts("counter") != 1 {
		t.Errorf("boot restarts %v, counter %v; want 1 each", restarts("boot"), restarts("counter"))
	}
}

// The time from the last counter read to the CAS is observed for each
// cooled block offered again, and not while it still cools.
func TestCoolingReadToCAS(t *testing.T) {
	tn := newTestNode(t)
	tn.cooling(t, 5)
	count := func() uint64 {
		var m dto.Metric
		if err := metrics.CoolingReadToCASSeconds.Write(&m); err != nil {
			t.Fatal(err)
		}
		return m.GetHistogram().GetSampleCount()
	}
	before := count()
	for _, c := range []struct {
		after time.Duration
		want  uint64
	}{{CoolingTime - time.Nanosecond, 0}, {CoolingTime, 1}} {
		tn.Boottime = func() int64 { return 42 + int64(c.after) }
		if err := tn.FinishCooling(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := count() - before; got != c.want {
			t.Errorf("after %v: %d observations, want %d", c.after, got, c.want)
		}
	}
}

// slowWriter takes its time for each Write.
type slowWriter time.Duration

func (d slowWriter) Write(p []byte) (int, error) {
	time.Sleep(time.Duration(d))
	return len(p), nil
}

// The time starts at the end of the read under the external lock: the
// write of the cooling-read event is in it, the reads are not. A read
// there that fails is not observed.
func TestCoolingReadToCASStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tn := newTestNode(t)
		tn.cooling(t, 5)
		tn.Boottime = func() int64 { return 42 + int64(CoolingTime) }
		tn.Events = events.New(slowWriter(2*time.Second), testUID, 0, func() (int64, int64) { return 0, 0 })
		hist := func() *dto.Histogram {
			var m dto.Metric
			if err := metrics.CoolingReadToCASSeconds.Write(&m); err != nil {
				t.Fatal(err)
			}
			return m.GetHistogram()
		}
		for _, c := range []struct {
			locked error // of the read under the external lock
			count  uint64
			took   time.Duration
		}{{errors.New("no table"), 0, 0}, {nil, 1, 2 * time.Second}} {
			reads := 0
			tn.Media = func(context.Context, string) (MediaCount, error) {
				time.Sleep(time.Second)
				reads++
				if reads == 2 {
					return MediaCount{Packets: 5, Handle: 9, Table: 3}, c.locked
				}
				return MediaCount{Packets: 5, Handle: 9, Table: 3}, nil
			}
			before := hist()
			err := tn.FinishCooling(t.Context())
			after := hist()
			count := after.GetSampleCount() - before.GetSampleCount()
			took := time.Duration((after.GetSampleSum() - before.GetSampleSum()) * float64(time.Second)).Round(time.Millisecond)
			if !errors.Is(err, c.locked) || count != c.count || took != c.took {
				t.Errorf("read under the lock %v: FinishCooling %v, %d observations of %v; want %d of %v", c.locked, err, count, took, c.count, c.took)
			}
		}
	})
}

// A scrape while the blocks are counted again finds the reason of the
// block that stays Quarantined.
func TestQuarantinedBlocksScrape(t *testing.T) {
	tn := newTestNode(t)
	tn.quarantineLate(t)
	if err := tn.countBlocks(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-done:
				return
			default:
			}
			if err := tn.countBlocks(); err != nil {
				t.Error(err)
				return
			}
		}
	})
	defer wg.Wait()
	defer close(done)
	for i := range 2000 {
		if n := testutil.CollectAndCount(metrics.QuarantinedBlocks); n != 1 {
			t.Fatalf("scrape %d: %d quarantine reasons, want 1", i, n)
		}
	}
}

// A block that isolation moves to Quarantined has its time in its state
// observed too.
func TestIsolationStateSeconds(t *testing.T) {
	metrics.BlockStateSeconds.Reset()
	tn := newStartNode(t)
	if err := tn.reconcileStart(t.Context(), tn.api.eo.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); b.State != "Available" {
		t.Fatalf("block %s is %q, want Available", testBlock, b.State)
	}
	tn.Boottime = func() int64 { return 42 + int64(5*time.Second) }
	tn.api.eo.Spec.Owners[0].MachineUUID = testUID
	if err := tn.reconcileRound(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n, sum := histogram(t, metrics.BlockStateSeconds, "Available", "Quarantined"); n != 1 || sum != 5 {
		t.Errorf("Available to Quarantined: %d observations, %v s; want 1 of 5 s", n, sum)
	}
}

// labBlock is the ith block of 10.77.0.11 after testBlock.
func labBlock(t *testing.T, i int64) endpoint.Block {
	t.Helper()
	b, err := endpoint.ParseBlock(endpoint.RawBlock{Realm: "lab", LocalIP: "10.77.0.11", AdvertisedIP: "10.77.0.11",
		MediaFirst: 21024 + 256*i, MediaLast: 21279 + 256*i,
		GateIngress:   endpoint.RawListener{Transport: "UDP", BindIP: "10.77.0.11", Port: 25004 + i},
		RelayBackend:  endpoint.RawListener{Transport: "TCP", BindIP: "127.0.0.1", Port: 26004 + i},
		KamailioSetID: 4 + i, Authority: string(endpoint.BuildAuthority)})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The time ends when state.db has the move, not after the BlockQuarantines.
func TestIsolationStateSecondsSlowAPI(t *testing.T) {
	metrics.BlockStateSeconds.Reset()
	tn := newTestNode(t)
	now := int64(42)
	tn.Boottime = func() int64 { return now }
	var blocks []endpoint.Block
	for i := range int64(4) {
		b := labBlock(t, i)
		if err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error { return tx.AddBlock(testRecord, tn.available(b)) }); err != nil {
			t.Fatal(err)
		}
		blocks = append(blocks, b)
	}
	now += int64(5 * time.Second)
	tn.bqs.onCreate = func(*v1alpha1.BlockQuarantine) { now += int64(10 * time.Second) }
	if err := tn.isolate(t.Context(), 1, blocks, 3); err != nil {
		t.Fatal(err)
	}
	if len(tn.bqs.objs) != 4 {
		t.Fatalf("%d BlockQuarantines, want 4", len(tn.bqs.objs))
	}
	if n, sum := histogram(t, metrics.BlockStateSeconds, "Available", "Quarantined"); n != 4 || sum != 20 {
		t.Errorf("Available to Quarantined: %d observations of %v s in all, want 4 of 20 s", n, sum)
	}
}

// A block that state.db does not hold has no earlier state to observe.
func TestIsolationUnstoredBlock(t *testing.T) {
	metrics.BlockStateSeconds.Reset()
	tn := newTestNode(t)
	b := labBlock(t, 0)
	if err := tn.isolate(t.Context(), 1, []endpoint.Block{b}, 3); err != nil {
		t.Fatal(err)
	}
	if got, ok := tn.stored(t, endpoint.DeviceName(b)); !ok || got.State != "Quarantined" {
		t.Fatalf("block %+v, %v; want it stored Quarantined", got, ok)
	}
	if n := testutil.CollectAndCount(metrics.BlockStateSeconds); n != 0 {
		t.Errorf("%d block state series observed, want none", n)
	}
}
