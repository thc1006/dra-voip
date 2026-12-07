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

package grid

// NegResult is a negative window of one direction: its participating
// cells, those with the peer's tone, and whether they are more than Q of
// them. Whether the window has the K cells it needs is the caller's
// injection precondition.
type NegResult struct {
	Participating, WithPeer int
	OverQ                   bool
}

// Negative counts the participating cells of a negative window that
// hold the peer's tone, freqs index peer. Cells that do not participate
// and subwindows count neither way.
func Negative(cells []Cell, l Levels, peer int, t Thresholds, q float64) NegResult {
	var r NegResult
	for i, c := range cells {
		if !c.Participates {
			continue
		}
		r.Participating++
		if l.Cells[i][peer] >= t.CellDb {
			r.WithPeer++
		}
	}
	r.OverQ = float64(r.WithPeer) > q*float64(r.Participating)
	return r
}
