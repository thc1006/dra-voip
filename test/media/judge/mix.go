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

package judge

import (
	"github.com/thc1006/dra-voip/test/media/align"
	"github.com/thc1006/dra-voip/test/media/grid"
)

// Mix is what self-test 4a's recording shows around the point where the
// peer's file mixes in a third tone. Lo and Hi bound that point in the
// recording.
type Mix struct {
	Lo, Hi                                   int64
	NoneBefore, After, PeerBefore, PeerAfter bool
}

// Holds reports whether the third tone came in at that point, mixed into
// the peer's tone rather than replacing it.
func (m Mix) Holds() bool {
	return m.NoneBefore && m.After && m.PeerBefore && m.PeerAfter
}

// CheckMix places the frame at content from, where the third tone starts
// in the peer's file, and checks the cells wholly before and after it:
// before, no cell or subwindow may hold tone mixed; after, a cell must;
// and a cell on each side must hold tone peer. It is false if that frame
// is not in the recording.
func CheckMix(placed []align.Placed, from int64, cells []grid.Cell, l grid.Levels, t grid.Thresholds, peer, mixed int) (Mix, bool) {
	at := -1
	for i, p := range placed {
		if p.Content == from && p.Pos >= 0 {
			at = i
			break
		}
	}
	if at < 0 {
		return Mix{}, false
	}
	m := Mix{Lo: placed[at].Lo, Hi: placed[at].Hi, NoneBefore: true}
	for i, c := range cells {
		before, after := c.To <= m.Lo, c.From >= m.Hi
		if c.Participates {
			hasMixed, hasPeer := l.Cells[i][mixed] >= t.CellDb, l.Cells[i][peer] >= t.CellDb
			if before {
				m.NoneBefore = m.NoneBefore && !hasMixed
				m.PeerBefore = m.PeerBefore || hasPeer
			}
			if after {
				m.After = m.After || hasMixed
				m.PeerAfter = m.PeerAfter || hasPeer
			}
		}
		for k, s := range c.Subs {
			if s.To <= m.Lo && l.Subs[i][k][mixed] >= t.SubDb {
				m.NoneBefore = false
			}
		}
	}
	return m, true
}
