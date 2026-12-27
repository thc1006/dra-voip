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
	"bytes"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/rtp"
)

// The codecs of the calls judged here, as rtpengine's query names them.
const (
	PCMU = "PCMU/8000"
	PCMA = "PCMA/8000"
)

// Query is the relay's reply to a query during a call, sent at At. It has
// no Medias if no reply came.
type Query struct {
	At     time.Time
	Medias []QueryMedia
}

// QueryMedia is one media of a query reply.
type QueryMedia struct {
	Codec string
	Flags []string
}

// Transcoding judges that the relay did not transcode direction d. The
// packets sent to up, the relay's address for the sender, and those sent
// to down, the receiver's address, as capture point point saw both, must
// carry the same payload when they pair as DirTransit pairs them; and each
// media of the query must have codec, the one the UAs agreed on by then,
// and no transcoding flag. Equal bytes alone do not show
// that no transcoding took place, so all three are checked and each that
// fails is a reason. Without media in the query the judgment is void,
// unless a payload already differs.
func Transcoding(d Direction, legs []rtp.Leg, point string, up, down netip.AddrPort, codec string, q Query, capture, query string) Judgment {
	j := Judgment{Direction: d, Kind: NoTranscoding, Result: Holds, Evidence: []string{capture, query},
		EvidenceFrom: q.At, EvidenceTo: q.At}
	sent, received := firstSeen(legs, point, up), firstSeen(legs, point, down)
	for _, id := range sent.order {
		r, ok := received.first[id]
		if !ok {
			continue
		}
		s := sent.first[id]
		if j.EvidenceFrom.IsZero() || s.At.Before(j.EvidenceFrom) {
			j.EvidenceFrom = s.At
		}
		j.EvidenceTo = latest(j.EvidenceTo, r.At)
		if !bytes.Equal(s.Payload, r.Payload) && j.Result == Holds {
			j.Result = Fail
			j.Reasons = append(j.Reasons, Content(NoTranscoding).Reason(fmt.Sprintf("payload of sequence number %d differs past the relay", id.seq)))
		}
	}
	if len(q.Medias) == 0 {
		if j.Result == Fail {
			j.Notes = append(j.Notes, "no query reply with media")
			return j
		}
		j.Result = Void
		j.Reasons = []string{ObservationNGQuery.Reason("no query reply with media")}
		return j
	}
	for i, m := range q.Medias {
		if m.Codec != codec {
			j.Result = Fail
			j.Reasons = append(j.Reasons, Content(NoTranscoding).Reason(fmt.Sprintf("codec of media %d is %q, want %q", i, m.Codec, codec)))
		}
	}
	for i, m := range q.Medias {
		if slices.Contains(m.Flags, "transcoding") {
			j.Result = Fail
			j.Reasons = append(j.Reasons, Content(NoTranscoding).Reason(fmt.Sprintf("flags of media %d have transcoding", i)))
		}
	}
	return j
}
