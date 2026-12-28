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
	"maps"
	"math"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/metrics"
	"github.com/thc1006/dra-voip/internal/proc"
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
	r := startRun(t, tn)
	available := metrics.Blocks.WithLabelValues("Available")
	for deadline := time.Now().Add(publishWait); testutil.ToFloat64(available) != 1; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("Available blocks %v after %v, want 1; %s", testutil.ToFloat64(available), publishWait, r.publications())
		}
	}
	t.Logf("counted at %s", r.at(time.Since(r.epoch)))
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

// A Prepare that took all of reconcile.R is under the last bound.
func TestPrepareSecondsBuckets(t *testing.T) {
	metrics.PrepareSeconds.Reset()
	observePrepare(time.Now().Add(-reconcile.R), nil)
	var m dto.Metric
	if err := metrics.PrepareSeconds.WithLabelValues("ok").(prometheus.Metric).Write(&m); err != nil {
		t.Fatal(err)
	}
	b := m.GetHistogram().GetBucket()
	if last := b[len(b)-1]; last.GetCumulativeCount() != 1 {
		t.Errorf("Prepares of %v up to the last bound, %v s: %d, want 1", reconcile.R, last.GetUpperBound(), last.GetCumulativeCount())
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

// reportStats sends ReportStats of epoch with totals s on testUID's socket from pid.
func (tn *testNode) reportStats(pid int, epoch ids.EpochID, s authority.Stats) authority.Reply {
	return claimSocket{tn.Node, testUID}.ReportStats(context.Background(), authority.Caller{PID: pid}, authority.Request{Epoch: epoch.String(), Stats: s})
}

// gateMetrics returns metrics.GateUnknown and the count and sum of each
// op of metrics.JournalWriteSeconds.
func gateMetrics(t *testing.T) [5]float64 {
	t.Helper()
	ch := make(chan prometheus.Metric, 2)
	metrics.JournalWriteSeconds.Collect(ch)
	close(ch)
	got := [5]float64{testutil.ToFloat64(metrics.GateUnknown)}
	for m := range ch {
		var d dto.Metric
		if err := m.Write(&d); err != nil {
			t.Fatal(err)
		}
		i := 1
		if d.GetLabel()[0].GetValue() == "sync" {
			i = 3
		}
		got[i], got[i+1] = float64(d.GetSummary().GetSampleCount()), d.GetSummary().GetSampleSum()
	}
	return got
}

// ReportStats adds what the relay's totals grew by, so that a report sent
// again adds nothing; one that comes late, with lower totals, adds nothing
// either, and the next one adds only what is new. Only the epoch's relay
// may report, and only under protocol 2.
func TestReportStats(t *testing.T) {
	tn := newTestNode(t)
	alive := true
	epoch := tn.started(t, &alive)
	before := gateMetrics(t)
	if r := tn.reportStats(os.Getpid(), epoch, authority.Stats{Unknown: 9}); r.Result != authority.BadRequest {
		t.Errorf("protocol 1: reply %+v, want BadRequest", r)
	}
	tn.setProto(t, epoch, 2)
	if r := tn.reportStats(os.Getpid()+1, epoch, authority.Stats{Unknown: 9}); r.Result != authority.CallerRejected {
		t.Errorf("another process: reply %+v, want CallerRejected", r)
	}
	for i, s := range []authority.Stats{
		{Unknown: 1, Writes: 3, WriteNs: 3e6, Syncs: 1, SyncNs: 5e8},
		{Unknown: 1, Writes: 3, WriteNs: 3e6, Syncs: 1, SyncNs: 5e8},
		{Unknown: 0, Writes: 4, WriteNs: 4e6, Syncs: 2, SyncNs: 1e9},
		// The second again, late from a connection the relay gave up.
		{Unknown: 1, Writes: 3, WriteNs: 3e6, Syncs: 1, SyncNs: 5e8},
		{Unknown: 1, Writes: 4, WriteNs: 4e6, Syncs: 2, SyncNs: 1e9},
	} {
		if r := tn.reportStats(os.Getpid(), epoch, s); r.Result != authority.OK {
			t.Fatalf("report %d: reply %+v", i, r)
		}
	}
	got := gateMetrics(t)
	for i, want := range [5]float64{1, 4, 0.004, 2, 1} {
		if d := got[i] - before[i]; math.Abs(d-want) > 1e-9 {
			t.Errorf("gate metric %d grew by %v, want %v", i, d, want)
		}
	}
	alive = false
	if err := tn.WatchEpochs(context.Background()); err != nil || tn.stats[epoch] != (authority.Stats{}) {
		t.Errorf("after the relay ended: %v, stats kept %+v; want none", err, tn.stats[epoch])
	}
	// A report that passed its checks just before the relay ended.
	tn.addStats(epoch, authority.Stats{Unknown: 9})
	if _, ok := tn.stats[epoch]; ok || gateMetrics(t) != got {
		t.Errorf("report after the relay ended: stats kept %v, metrics %v; want none kept and %v", ok, gateMetrics(t), got)
	}
}

// rtpMetrics returns the packets, lost packets, jitter sum and jitter
// count of each block that metrics.RTP serves.
func rtpMetrics(t *testing.T) map[string][4]float64 {
	t.Helper()
	reg := prometheus.NewRegistry()
	reg.MustRegister(metrics.RTP)
	fs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][4]float64{}
	for _, f := range fs {
		for _, m := range f.GetMetric() {
			v := got[m.GetLabel()[0].GetValue()]
			switch f.GetName() {
			case "dra_voip_node_rtp_packets_total":
				v[0] = m.GetCounter().GetValue()
			case "dra_voip_node_rtp_packets_lost_total":
				v[1] = m.GetCounter().GetValue()
			case "dra_voip_node_rtp_jitter_milliseconds":
				v[2], v[3] = m.GetSummary().GetSampleSum(), float64(m.GetSummary().GetSampleCount())
			}
			got[m.GetLabel()[0].GetValue()] = v
		}
	}
	return got
}

// wantRTP checks what metrics.RTP serves.
func wantRTP(t *testing.T, when string, want map[string][4]float64) {
	t.Helper()
	if got := rtpMetrics(t); !maps.Equal(got, want) {
		t.Errorf("%s: RTP metrics %v, want %v", when, got, want)
	}
}

// relayOn has block served by the relay of a new epoch of protocol 2.
func (tn *testNode) relayOn(t *testing.T, block string, epoch ids.EpochID) {
	t.Helper()
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		e := state.Epoch{Block: block, ClaimUID: testUID, CallerPID: uint32(os.Getpid()), CallerStart: 7, BootID: tn.BootID, Proto: 2}
		return errors.Join(tx.AddEpoch(testRecord, epoch, e),
			tx.ChangeBlock(testRecord, block, func(b *state.BlockRecord) error { b.Epoch = epoch; return nil }))
	})
	if err != nil {
		t.Fatal(err)
	}
	tn.watch(block, epoch, proc.Identity{PID: os.Getpid(), StartTicks: 7, BootID: tn.BootID})
}

// rtpNode is newTestNode with its RTP metrics removed at the end.
func rtpNode(t *testing.T) *testNode {
	tn := newTestNode(t)
	t.Cleanup(func() {
		for block := range tn.rtp {
			metrics.RTP.Delete(block)
		}
	})
	return tn
}

// mustReport reports the RTP totals s, nil for a relay without them, of epoch.
func (tn *testNode) mustReport(t *testing.T, epoch ids.EpochID, s *authority.RTPStats) {
	t.Helper()
	if r := tn.reportStats(os.Getpid(), epoch, authority.Stats{Writes: 1, RTP: s}); r.Result != authority.OK {
		t.Fatalf("ReportStats of %v: %+v", s, r)
	}
}

// Each block has the totals of its own relay, from the first report that
// has them; a relay that reports none has no series.
func TestReportStatsRTP(t *testing.T) {
	tn := rtpNode(t)
	other, old := addBlockOf(t, tn, endpoint.BuildAuthority, 2), addBlockOf(t, tn, endpoint.BuildAuthority, 3)
	alive := true
	epoch := tn.started(t, &alive)
	tn.setProto(t, epoch, 2)
	tn.relayOn(t, other, ids.EpochID{4})
	tn.relayOn(t, old, ids.EpochID{5})
	wantRTP(t, "before a report", map[string][4]float64{})

	tn.mustReport(t, epoch, &authority.RTPStats{})
	tn.mustReport(t, ids.EpochID{5}, nil)
	wantRTP(t, "before a call ended", map[string][4]float64{testBlock: {}})

	tn.mustReport(t, epoch, &authority.RTPStats{Packets: 1000, Lost: 8, JitterMs: 17, JitterReports: 5})
	// An earlier one, late from a connection the relay gave up.
	tn.mustReport(t, epoch, &authority.RTPStats{Packets: 800, Lost: 7, JitterMs: 12, JitterReports: 4})
	tn.mustReport(t, ids.EpochID{4}, &authority.RTPStats{Packets: 50, Lost: 1, JitterMs: 2, JitterReports: 3})
	wantRTP(t, "after calls", map[string][4]float64{testBlock: {1000, 8, 17, 5}, other: {50, 1, 2, 3}})
}

// A block's totals start again with its next relay, and a late report of
// the one before does not reach them.
func TestRTPNextRelay(t *testing.T) {
	tn := rtpNode(t)
	alive := true
	epoch := tn.started(t, &alive)
	tn.setProto(t, epoch, 2)
	tn.mustReport(t, epoch, &authority.RTPStats{Packets: 1000, Lost: 8, JitterMs: 17, JitterReports: 5})
	alive = false
	if err := tn.WatchEpochs(t.Context()); err != nil {
		t.Fatal(err)
	}
	alive = true
	tn.relayOn(t, testBlock, ids.EpochID{4})
	wantRTP(t, "before its report", map[string][4]float64{})
	tn.mustReport(t, ids.EpochID{4}, &authority.RTPStats{})
	tn.mustReport(t, epoch, &authority.RTPStats{Packets: 2000, Lost: 9, JitterMs: 18, JitterReports: 6})
	wantRTP(t, "next relay", map[string][4]float64{testBlock: {}})
	tn.mustReport(t, ids.EpochID{4}, &authority.RTPStats{Packets: 60})
	wantRTP(t, "its first call", map[string][4]float64{testBlock: {60, 0, 0, 0}})
}

// The totals of a relay that ended stay for rtpKeep, without what a late
// report has.
func TestRTPKept(t *testing.T) {
	tn := rtpNode(t)
	now := int64(42)
	tn.Boottime = func() int64 { return now }
	alive := true
	epoch := tn.started(t, &alive)
	tn.setProto(t, epoch, 2)
	tn.mustReport(t, epoch, &authority.RTPStats{Packets: 1000, Lost: 8, JitterMs: 17, JitterReports: 5})
	alive = false
	watch := func() {
		if err := tn.WatchEpochs(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	watch()
	alive = true
	tn.mustReport(t, epoch, &authority.RTPStats{Packets: 2000})
	now += int64(rtpKeep) - 1
	watch()
	wantRTP(t, "before rtpKeep", map[string][4]float64{testBlock: {1000, 8, 17, 5}})
	now++
	watch()
	wantRTP(t, "after rtpKeep", map[string][4]float64{})
}

// However many relays the blocks have had, each block has the series of
// one: a relay replaced at once, within rtpKeep or after it leaves none.
func TestRTPSeriesBound(t *testing.T) {
	tn := rtpNode(t)
	now := int64(42)
	tn.Boottime = func() int64 { return now }
	alive := true
	tn.Alive = func(proc.Identity) (bool, error) { return alive, nil }
	blocks := []string{testBlock, addBlockOf(t, tn, endpoint.BuildAuthority, 2), addBlockOf(t, tn, endpoint.BuildAuthority, 3)}
	watch := func() {
		if err := tn.WatchEpochs(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 30 {
		want := map[string][4]float64{}
		for j, block := range blocks {
			epoch := ids.EpochID{1, byte(i), byte(j)}
			tn.relayOn(t, block, epoch)
			tn.mustReport(t, epoch, &authority.RTPStats{Packets: uint64(100 - i)})
			want[block] = [4]float64{float64(100 - i)}
		}
		wantRTP(t, "relays run", want)
		alive = false
		watch()
		alive = true
		wantRTP(t, "relays ended", want)
		now += int64(rtpKeep) / 2 * int64(i%3)
		watch()
		if i%3 == 2 {
			clear(want)
		}
		wantRTP(t, "later", want)
	}
}

// After a restart of the node a block has no series until its relay
// reports, and then the relay's totals, not those added to the ones before.
func TestRTPNodeRestart(t *testing.T) {
	tn := rtpNode(t)
	alive := true
	epoch := tn.started(t, &alive)
	tn.setProto(t, epoch, 2)
	tn.mustReport(t, epoch, &authority.RTPStats{Packets: 1000, Lost: 8, JitterMs: 17, JitterReports: 5})
	// A new process has none of these.
	tn.relays, tn.stats, tn.rtp = nil, nil, nil
	metrics.RTP.Delete(testBlock)
	if err := tn.rewatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantRTP(t, "after the restart", map[string][4]float64{})
	tn.mustReport(t, epoch, &authority.RTPStats{Packets: 1100, Lost: 8, JitterMs: 17, JitterReports: 5})
	wantRTP(t, "after the next report", map[string][4]float64{testBlock: {1100, 8, 17, 5}})
}

// A restart of the node within rtpKeep loses the totals of a relay that
// ended, and its late report does not bring them back.
func TestRTPNodeRestartKept(t *testing.T) {
	tn := rtpNode(t)
	alive := true
	epoch := tn.started(t, &alive)
	tn.setProto(t, epoch, 2)
	tn.mustReport(t, epoch, &authority.RTPStats{Packets: 1000})
	alive = false
	if err := tn.WatchEpochs(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantRTP(t, "after the relay ended", map[string][4]float64{testBlock: {1000, 0, 0, 0}})
	tn.relays, tn.stats, tn.rtp = nil, nil, nil
	metrics.RTP.Delete(testBlock)
	alive = true
	if err := tn.rewatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	tn.mustReport(t, epoch, &authority.RTPStats{Packets: 1000})
	wantRTP(t, "after the restart", map[string][4]float64{})
}

// A start whose rewatch failed for one relay runs it again in the next
// round; the totals that another relay reported in between stay.
func TestRTPRewatchAgain(t *testing.T) {
	tn := rtpNode(t)
	other := addBlockOf(t, tn, endpoint.BuildAuthority, 2)
	alive := true
	epoch := tn.started(t, &alive)
	tn.setProto(t, epoch, 2)
	// The relay of an earlier boot on other, whose BlockQuarantine fails.
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		e := state.Epoch{Block: other, ClaimUID: otherUID, CallerPID: 1, CallerStart: 7, BootID: otherUID, Proto: 2}
		return errors.Join(tx.AddEpoch(testRecord, ids.EpochID{4}, e),
			tx.ChangeBlock(testRecord, other, func(b *state.BlockRecord) error {
				b.State, b.ClaimUID, b.Epoch = "Starting", otherUID, ids.EpochID{4}
				return nil
			}))
	})
	if err != nil {
		t.Fatal(err)
	}
	tn.bqs.err = errors.New("refused")
	tn.relays, tn.stats, tn.rtp = nil, nil, nil
	if err := tn.rewatch(t.Context()); !errors.Is(err, reconcile.ErrRetry) {
		t.Fatalf("rewatch = %v, want a retry", err)
	}
	tn.mustReport(t, epoch, &authority.RTPStats{Packets: 1000})
	tn.bqs.err = nil
	if err := tn.rewatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantRTP(t, "watched again", map[string][4]float64{testBlock: {1000}})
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
	if err := tn.isolate(t.Context(), new(testEO()), blocks, 3); err != nil {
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
	if err := tn.isolate(t.Context(), new(testEO()), []endpoint.Block{b}, 3); err != nil {
		t.Fatal(err)
	}
	if got, ok := tn.stored(t, endpoint.DeviceName(b)); !ok || got.State != "Quarantined" {
		t.Fatalf("block %+v, %v; want it stored Quarantined", got, ok)
	}
	if n := testutil.CollectAndCount(metrics.BlockStateSeconds); n != 0 {
		t.Errorf("%d block state series observed, want none", n)
	}
}
