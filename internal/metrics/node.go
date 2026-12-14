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
)

// Node returns dra-voip-node's metrics.
func Node() []prometheus.Collector {
	return []prometheus.Collector{Blocks, QuarantinedBlocks}
}
