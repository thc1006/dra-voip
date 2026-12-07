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

package align

import (
	"errors"
	"fmt"

	"github.com/thc1006/dra-voip/test/media/g711"
	"github.com/thc1006/dra-voip/test/media/playfile"
)

// ErrRTPAnchor means the markers do not anchor the RTP timestamps to one
// play file.
var ErrRTPAnchor = errors.New("markers do not anchor the RTP timestamps")

// MinAnchors is how many markers must agree on the anchor.
const MinAnchors = 3

// ContentMap places a stream's packets in SourceUA's play file: the
// packet with timestamp TS0 carries the samples from Content0 on, and the
// timestamp counts samples.
type ContentMap struct {
	SourceUA string
	TS0      uint32
	Content0 int64
	// Anchors is how many markers agree on the map.
	Anchors int
}

// Content returns the play file position of the first sample of the
// packet with timestamp ts, within 2^31 samples of TS0.
func (m ContentMap) Content(ts uint32) int64 {
	return m.Content0 + int64(int32(ts-m.TS0))
}

type window struct {
	play    int // index in plays
	second  int // the marker's second
	content int64
}

// MapContent finds the play file a stream carries from its packets that
// carry marker samples: a payload equal to the table mu-law encoding of a
// play file at a position that overlaps a marker anchors the packet's
// timestamp there. Markers are seeded by UA, so one play file must have
// anchors from MinAnchors markers or more, all on one map, and no other
// play file that many.
func MapContent(s Stream, plays []playfile.Spec) (ContentMap, error) {
	index := map[string][]window{}
	for i, p := range plays {
		enc := g711.Encode(nil, playfile.Build(p))
		for sec := range p.Seconds {
			m := playfile.MarkerStart(p, sec)
			lo := max(m-playfile.MarkerSamples+1, 0)
			hi := min(m+playfile.MarkerSamples-1, int64(len(enc))-playfile.MarkerSamples)
			for c := lo; c <= hi; c++ {
				k := string(enc[c : c+playfile.MarkerSamples])
				index[k] = append(index[k], window{i, sec, c})
			}
		}
	}

	maps := make([]*ContentMap, len(plays))
	seconds := make([]map[int]bool, len(plays))
	for _, pk := range s.Pkts {
		ws := index[string(pk.Payload)]
		if len(ws) != 1 {
			// None, or a window that recurs and so anchors nothing.
			continue
		}
		w := ws[0]
		if maps[w.play] == nil {
			maps[w.play] = &ContentMap{SourceUA: plays[w.play].UA, TS0: pk.TS, Content0: w.content}
			seconds[w.play] = map[int]bool{}
		}
		if got := maps[w.play].Content(pk.TS); got != w.content {
			return ContentMap{}, fmt.Errorf("%w: %s's marker %d at timestamp %d is at %d, the earlier markers put it at %d",
				ErrRTPAnchor, plays[w.play].UA, w.second, pk.TS, w.content, got)
		}
		seconds[w.play][w.second] = true
	}

	var found []ContentMap
	for i, m := range maps {
		if m != nil && len(seconds[i]) >= MinAnchors {
			m.Anchors = len(seconds[i])
			found = append(found, *m)
		}
	}
	switch len(found) {
	case 0:
		return ContentMap{}, fmt.Errorf("%w: no play file has %d markers in the stream", ErrRTPAnchor, MinAnchors)
	case 1:
		return found[0], nil
	}
	return ContentMap{}, fmt.Errorf("%w: both %s and %s have %d markers or more in the stream", ErrRTPAnchor, found[0].SourceUA, found[1].SourceUA, MinAnchors)
}
