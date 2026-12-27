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
	"sync"

	"github.com/prometheus/client_golang/prometheus"
)

// RTP is the RTP figures of the relay of each block.
var RTP = &BlockRTP{blocks: map[string][3]prometheus.Metric{}}

var (
	rtpPacketsDesc = prometheus.NewDesc(namespace+"_node_rtp_packets_total",
		"RTP packets the block's relay received for the calls that have ended.", []string{"block"}, nil)
	rtpLostDesc = prometheus.NewDesc(namespace+"_node_rtp_packets_lost_total",
		"RTP packets that endpoints of the block's relay reported lost over RTCP, for the calls that have ended; too low when an endpoint heard several SSRCs, and gaps in the RTP it sent, near or after its last report, may count twice.", []string{"block"}, nil)
	rtpJitterDesc = prometheus.NewDesc(namespace+"_node_rtp_jitter_milliseconds",
		"Jitter that endpoints of the block's relay reported over RTCP, for the calls that have ended.", []string{"block"}, nil)
)

// BlockRTP serves the RTP totals last set for each block. The jitter is a
// summary without quantiles.
type BlockRTP struct {
	mu     sync.Mutex
	blocks map[string][3]prometheus.Metric
}

// Set sets block's totals; jitterMs is a sum over jitterReports.
func (r *BlockRTP) Set(block string, packets, lost, jitterMs, jitterReports uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.blocks[block] = [3]prometheus.Metric{
		prometheus.MustNewConstMetric(rtpPacketsDesc, prometheus.CounterValue, float64(packets), block),
		prometheus.MustNewConstMetric(rtpLostDesc, prometheus.CounterValue, float64(lost), block),
		prometheus.MustNewConstSummary(rtpJitterDesc, jitterReports, float64(jitterMs), nil, block),
	}
}

// Delete removes block's series, if any.
func (r *BlockRTP) Delete(block string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.blocks, block)
}

// Describe implements prometheus.Collector.
func (r *BlockRTP) Describe(ch chan<- *prometheus.Desc) {
	ch <- rtpPacketsDesc
	ch <- rtpLostDesc
	ch <- rtpJitterDesc
}

// Collect implements prometheus.Collector.
func (r *BlockRTP) Collect(ch chan<- prometheus.Metric) {
	r.mu.Lock()
	blocks := maps.Clone(r.blocks)
	r.mu.Unlock()
	for _, ms := range blocks {
		for _, m := range ms {
			ch <- m
		}
	}
}
