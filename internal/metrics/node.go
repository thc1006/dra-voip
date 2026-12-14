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

import "github.com/prometheus/client_golang/prometheus"

const namespace = "dra_voip"

var (
	// Blocks is the number of blocks of the node's record in each state.
	Blocks = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: namespace, Subsystem: "node", Name: "blocks",
		Help: "Blocks of the node's record by state."}, []string{"state"})
	// QuarantinedBlocks is the number of Quarantined blocks by the reason
	// of their last quarantine event.
	QuarantinedBlocks = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: namespace, Subsystem: "node", Name: "quarantined_blocks",
		Help: "Quarantined blocks of the node's record by the reason of their last quarantine event."}, []string{"reason"})
	// PrepareSeconds is the time Prepare took for each claim, by result:
	// ok, retry for an error the kubelet retries, or error.
	PrepareSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: namespace, Subsystem: "node", Name: "prepare_duration_seconds",
		Help: "Time Prepare took for one claim, by result.", Buckets: prometheus.DefBuckets}, []string{"result"})
	// BlockStateSeconds is the time a block spent in state before it moved
	// to next, for a state entered in this boot.
	BlockStateSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: namespace, Subsystem: "node", Name: "block_state_duration_seconds",
		Help:    "Time a block spent in a state, entered in this boot, before it moved to the next state.",
		Buckets: []float64{0.01, 0.05, 0.1, 0.5, 1, 5, 10, 30, 60, 120, 300, 600, 1800, 3600}}, []string{"state", "next"})
)

// Node returns dra-voip-node's metrics.
func Node() []prometheus.Collector {
	return []prometheus.Collector{Blocks, QuarantinedBlocks, PrepareSeconds, BlockStateSeconds}
}
