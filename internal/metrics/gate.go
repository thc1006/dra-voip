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
	"sync"

	"github.com/prometheus/client_golang/prometheus"
)

var (
	// GateUnknown counts the NG requests of the node's relays' gates whose
	// outcome was unknown.
	GateUnknown = prometheus.NewCounter(prometheus.CounterOpts{Namespace: namespace, Subsystem: "node", Name: "gate_unknown_total",
		Help: "NG requests of the node's relay gates whose outcome was unknown."})
	// JournalWriteSeconds is the relays' gate journal write and sync times.
	JournalWriteSeconds = &JournalTimes{}
)

var journalWriteDesc = prometheus.NewDesc(namespace+"_node_journal_write_seconds",
	"Time the node's relay gate journals took to write or to sync records, by op.", []string{"op"}, nil)

// JournalTimes is a summary without quantiles, by op write or sync, that
// takes counts and times the relays have already added up.
type JournalTimes struct {
	mu                  sync.Mutex
	writes, syncs       uint64
	writeTime, syncTime float64
}

// Add adds writes and syncs that took writeTime and syncTime seconds in all.
func (j *JournalTimes) Add(writes uint64, writeTime float64, syncs uint64, syncTime float64) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.writes, j.writeTime = j.writes+writes, j.writeTime+writeTime
	j.syncs, j.syncTime = j.syncs+syncs, j.syncTime+syncTime
}

// Describe implements prometheus.Collector.
func (j *JournalTimes) Describe(ch chan<- *prometheus.Desc) { ch <- journalWriteDesc }

// Collect implements prometheus.Collector.
func (j *JournalTimes) Collect(ch chan<- prometheus.Metric) {
	j.mu.Lock()
	w, wt, s, st := j.writes, j.writeTime, j.syncs, j.syncTime
	j.mu.Unlock()
	ch <- prometheus.MustNewConstSummary(journalWriteDesc, w, wt, nil, "write")
	ch <- prometheus.MustNewConstSummary(journalWriteDesc, s, st, nil, "sync")
}
