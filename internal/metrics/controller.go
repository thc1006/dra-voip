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

// AllocationToReadySeconds is the time from a relay Pod's PodScheduled
// condition, set once the scheduler allocated its claim, to its Ready
// condition, observed when the Pod first turns Ready.
var AllocationToReadySeconds = prometheus.NewHistogram(prometheus.HistogramOpts{Namespace: namespace, Subsystem: "controller", Name: "allocation_to_ready_seconds",
	Help:    "Time from a relay Pod's PodScheduled condition to its Ready condition, when the Pod first turns Ready.",
	Buckets: []float64{1, 2, 5, 10, 15, 20, 30, 45, 60, 90, 120, 300}})

// RelayStartsTimedOut counts the aborts of relay Pods not prepared within
// the start deadline whose Relay status write voip-controller saw succeed.
var RelayStartsTimedOut = prometheus.NewCounter(prometheus.CounterOpts{Namespace: namespace, Subsystem: "controller", Name: "relay_starts_timed_out_total",
	Help: "Aborts of relay Pods not prepared within the start deadline, counted when the Relay's status write succeeds."})

// DrainSeconds is the time from voip-controller's write of a RelayEpoch's
// spec.drain to the first pass that finds the RelayEpoch Ended. The bucket
// 14734 is the drain deadline of the default call limit.
var DrainSeconds = prometheus.NewHistogram(prometheus.HistogramOpts{Namespace: namespace, Subsystem: "controller", Name: "drain_duration_seconds",
	Help:    "Time from the write of a RelayEpoch's spec.drain to the first pass that finds the RelayEpoch Ended.",
	Buckets: []float64{1, 5, 15, 30, 60, 300, 600, 1800, 3600, 7200, 14400, 14734, 18000}})

// ControllerClockOffsetSeconds is how far voip-controller's clock is ahead
// of the API server's.
var ControllerClockOffsetSeconds = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: namespace, Subsystem: "controller", Name: "clock_offset_seconds",
	Help: "How far the clock is ahead of the API server's, in whole seconds, from the Date of the last API response."})

// Controller returns voip-controller's metrics.
func Controller() []prometheus.Collector {
	return []prometheus.Collector{AllocationToReadySeconds, RelayStartsTimedOut, DrainSeconds, ControllerClockOffsetSeconds}
}
