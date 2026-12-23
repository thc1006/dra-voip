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

// ExecutorClockOffsetSeconds is how far voip-kamailio-executor's clock is
// ahead of the API server's.
var ExecutorClockOffsetSeconds = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: namespace, Subsystem: "executor", Name: "clock_offset_seconds",
	Help: "How far the clock is ahead of the API server's, in whole seconds, from the Date of the last API response."})

// Executor returns voip-kamailio-executor's metrics.
func Executor() []prometheus.Collector {
	return []prometheus.Collector{ExecutorClockOffsetSeconds}
}
