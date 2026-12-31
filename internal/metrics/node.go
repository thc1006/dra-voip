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
	"maps"
	"slices"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
)

const namespace = "dra_voip"

var (
	// Blocks is the number of blocks of the node's record in each state.
	Blocks = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: namespace, Subsystem: "node", Name: "blocks",
		Help: "Blocks of the node's record by state."}, []string{"state"})
	// QuarantinedBlocks is the number of Quarantined blocks by the reason
	// of their last quarantine event.
	QuarantinedBlocks = &ValueMap{kind: prometheus.GaugeValue, desc: prometheus.NewDesc(prometheus.BuildFQName(namespace, "node", "quarantined_blocks"),
		"Quarantined blocks of the node's record by the reason of their last quarantine event.", []string{"reason"}, nil)}
	// PrepareSeconds is the time Prepare took for each claim, by result:
	// ok, retry for an error the kubelet retries, or error.
	PrepareSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: namespace, Subsystem: "node", Name: "prepare_duration_seconds",
		Help: "Time Prepare took for one claim, by result.", Buckets: slices.Concat(prometheus.DefBuckets, []float64{20, 30})}, []string{"result"})
	// BlockStateSeconds is the time a block spent in state before it moved
	// to next, for a state entered in this boot.
	BlockStateSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: namespace, Subsystem: "node", Name: "block_state_duration_seconds",
		Help:    "Time a block spent in a state, entered in this boot, before it moved to the next state.",
		Buckets: []float64{0.01, 0.05, 0.1, 0.5, 1, 5, 10, 30, 60, 120, 300, 600, 1800, 3600}}, []string{"state", "next"})
	// CoolingReadToCASSeconds is the time from the last read of a cooled
	// block's media counter, under the external lock, to the CAS that
	// offers the block again.
	CoolingReadToCASSeconds = prometheus.NewHistogram(prometheus.HistogramOpts{Namespace: namespace, Subsystem: "node", Name: "cooling_read_to_cas_seconds",
		Help:    "Time from the last read of a cooled block's media counter to the CAS that offers it again.",
		Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 1.5, 3, 6}})
	// QuietWindowRestarts counts the quiet windows of Cleaning blocks that
	// started again, by reason: boot for a new boot, counter for a media
	// counter or table made again.
	QuietWindowRestarts = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: namespace, Subsystem: "node", Name: "quiet_window_restarts_total",
		Help: "Quiet windows of Cleaning blocks started again, by reason."}, []string{"reason"})
)

// MissingAccessRules is the number of counters of the access rules that no
// rule of the node's nftables table uses.
var MissingAccessRules = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: namespace, Subsystem: "node", Name: "missing_access_rules",
	Help: "Counters of the relays' access rules that no rule of the node's nftables table uses."})

// Node returns dra-voip-node's metrics.
func Node() []prometheus.Collector {
	return []prometheus.Collector{Blocks, QuarantinedBlocks, PrepareSeconds, BlockStateSeconds, CoolingReadToCASSeconds, QuietWindowRestarts,
		GateUnknown, JournalWriteSeconds, RTP, MissingAccessRules}
}

// ValueMap is a gauge or a counter with one label whose series are all set
// at once, so a scrape never sees some of them gone.
type ValueMap struct {
	desc *prometheus.Desc
	kind prometheus.ValueType

	mu     sync.Mutex
	values map[string]float64
}

// Set replaces every series with the values in m, by label value.
func (g *ValueMap) Set(m map[string]float64) {
	m = maps.Clone(m)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.values = m
}

// Describe implements prometheus.Collector.
func (g *ValueMap) Describe(ch chan<- *prometheus.Desc) {
	ch <- g.desc
}

// Collect implements prometheus.Collector.
func (g *ValueMap) Collect(ch chan<- prometheus.Metric) {
	g.mu.Lock()
	m := g.values
	g.mu.Unlock()
	for v, f := range m {
		ch <- prometheus.MustNewConstMetric(g.desc, g.kind, f, v)
	}
}
