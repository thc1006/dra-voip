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

// Node serves the RTP totals last set for each block, zeros included, and
// none for a block without them.
func TestNodeRTPMetrics(t *testing.T) {
	RTP.Set("b1", 800, 7, 12, 4)
	RTP.Set("b1", 1000, 8, 17, 5)
	RTP.Set("b2", 0, 0, 0, 0)
	RTP.Set("b3", 1, 1, 1, 1)
	RTP.Delete("b3")
	t.Cleanup(func() { RTP.Delete("b1"); RTP.Delete("b2") })
	want := `# HELP dra_voip_node_rtp_jitter_milliseconds Jitter that endpoints of the block's relay reported over RTCP, for the calls that have ended.
# TYPE dra_voip_node_rtp_jitter_milliseconds summary
dra_voip_node_rtp_jitter_milliseconds_sum{block="b1"} 17
dra_voip_node_rtp_jitter_milliseconds_count{block="b1"} 5
dra_voip_node_rtp_jitter_milliseconds_sum{block="b2"} 0
dra_voip_node_rtp_jitter_milliseconds_count{block="b2"} 0
# HELP dra_voip_node_rtp_packets_lost_total RTP packets that endpoints of the block's relay reported lost over RTCP, for the calls that have ended; too low when an endpoint heard several SSRCs, and gaps in the RTP it sent, near or after its last report, may count twice.
# TYPE dra_voip_node_rtp_packets_lost_total counter
dra_voip_node_rtp_packets_lost_total{block="b1"} 8
dra_voip_node_rtp_packets_lost_total{block="b2"} 0
# HELP dra_voip_node_rtp_packets_total RTP packets the block's relay received for the calls that have ended.
# TYPE dra_voip_node_rtp_packets_total counter
dra_voip_node_rtp_packets_total{block="b1"} 1000
dra_voip_node_rtp_packets_total{block="b2"} 0
`
	if err := testutil.GatherAndCompare(NewRegistry(Node()...), strings.NewReader(want), "dra_voip_node_rtp_packets_total",
		"dra_voip_node_rtp_packets_lost_total", "dra_voip_node_rtp_jitter_milliseconds"); err != nil {
		t.Error(err)
	}
}
