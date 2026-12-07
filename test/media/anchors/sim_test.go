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

package anchors_test

import (
	"math"
	"sort"

	"github.com/thc1006/dra-voip/test/media/anchors"
)

// model is a recording on a VM whose clock reads h + theta(h) at host time h,
// in ns. The bridge calls the recorder every 20 ms of the VM's clock; the
// recorder writes a batch in calls 13, 25 and so on, and the rest when it
// closes. wavpoll polls the size every 5 ms of the VM's clock.
type model struct {
	theta func(h float64) float64
	// cb holds the host time each callback ran, close that of the close.
	cb    []float64
	close float64
}

// newModel schedules n callbacks from VM time v0 and closes 1 s after them.
func newModel(theta func(float64) float64, n int, v0 float64) *model {
	m := &model{theta: theta}
	for i := range n {
		m.cb = append(m.cb, m.host(v0+float64(i)*20e6))
	}
	m.close = m.cb[n-1] + 1e9
	return m
}

func constant(theta float64) func(float64) float64 { return func(float64) float64 { return theta } }

// host returns the host time at which the VM's clock reads v; theta changes
// slowly enough for a few rounds to settle.
func (m *model) host(v float64) float64 {
	h := v
	for range 5 {
		h = v - m.theta(h)
	}
	return h
}

func (m *model) vm(h float64) int64 { return int64(math.Round(h + m.theta(h))) }

// delay runs callbacks from to to-1 d ns later.
func (m *model) delay(from, to int, d float64) {
	for i := from; i < to; i++ {
		m.cb[i] += d
	}
}

// stall holds back the callbacks due in [from, from+d), host ns. They run
// together at its end, as pjmedia's clock catches up.
func (m *model) stall(from, d float64) {
	for i, c := range m.cb {
		if c >= from && c < from+d {
			m.cb[i] = from + d
		}
	}
}

// size is the file's size at host time h. The file appears 100 ms before
// the first callback, its header still in stdio's buffer.
func (m *model) size(h float64) int64 {
	switch {
	case h >= m.close:
		return 44 + 320*int64(len(m.cb))
	case h < m.cb[0]-100e6:
		return -1
	}
	n := sort.Search((len(m.cb)-1)/12, func(k int) bool { return m.cb[12*(k+1)] > h })
	if n == 0 {
		return 0
	}
	return 44 + 3840*int64(n)
}

// polls returns wavpoll's record from VM time v0 to 50 ms after the close.
// Each poll takes 50 µs and stats the file halfway.
func (m *model) polls(v0 float64) []anchors.Read {
	var reads []anchors.Read
	for v := v0; ; v += 5e6 {
		h := m.host(v)
		if h > m.close+50e6 {
			return reads
		}
		reads = append(reads, anchors.Read{Start: m.vm(h), End: m.vm(h + 50e3), Size: m.size(h + 25e3)})
	}
}

// truth is the frames the recorder had taken in at host time h.
func (m *model) truth(h float64) int64 {
	return 160 * int64(sort.Search(len(m.cb), func(i int) bool { return m.cb[i] > h }))
}

func (m *model) frameCount() int64 { return 160 * int64(len(m.cb)) }
