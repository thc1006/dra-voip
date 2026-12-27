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

package relay

// rtpStats sums RTPengine's figures of RTP streams. The lost packets and
// the jitter of a stream's entry are of the RTP its sender received, as
// its RTCP reports say; the entry has them once RTPengine knows the
// round-trip times to both endpoints.
type rtpStats struct {
	packets  uint64 // that RTPengine received
	lost     uint64 // that the streams' senders reported of the RTP they got, plus gaps RTPengine adds
	jitterMs uint64 // the sum over reports
	reports  uint64
}

// add adds the figures of each SSRC that a media received, in RTPengine's
// reply to a delete. The reply's SSRC dictionary has one entry of each SSRC,
// which may be the empty one that the other side's RTCP XR leaves.
func (s *rtpStats) add(reply any) {
	d, _ := reply.(dict)
	tags, _ := get(d, "tags").(dict)
	for _, t := range tags {
		tag, _ := t.val.(dict)
		medias, _ := get(tag, "medias").([]any)
		for _, m := range medias {
			media, _ := m.(dict)
			ssrcs, _ := get(media, "ingress SSRCs").([]any)
			s.addSSRCs(ssrcs)
		}
	}
}

func (s *rtpStats) addSSRCs(ssrcs []any) {
	for _, e := range ssrcs {
		ssrc, _ := e.(dict)
		s.packets += count(ssrc, "packets")
		// RTCP counts in 24 bits with a sign, which RTPengine drops: a
		// receiver of duplicates may have lost less than none.
		if lost := count(ssrc, "cumulative loss"); lost < 1<<23 {
			s.lost += lost
		}
		avg, _ := get(ssrc, "average MOS").(dict)
		n := count(avg, "samples")
		s.jitterMs += jitterSum(ssrc, count(avg, "jitter"), n)
		s.reports += n
	}
}

// jitterSum returns the summed jitter of a stream's n reports, whose mean
// RTPengine cut to avg: n times the mean of the reports it lists, within
// what avg allows. They are a sample if n is over about ten or the reports
// came unevenly.
func jitterSum(ssrc dict, avg, n uint64) uint64 {
	prog, _ := get(ssrc, "MOS progression").(dict)
	entries, _ := get(prog, "entries").([]any)
	var sum, listed uint64
	for _, e := range entries {
		// One without a MOS is not among the n.
		if r, _ := e.(dict); count(r, "MOS") > 0 {
			sum += count(r, "jitter")
			listed++
		}
	}
	return min(max(sum*n/max(listed, 1), avg*n), avg*n+n-1)
}

// count returns the integer value of key in d, or 0 for none or a negative one.
func count(d dict, key string) uint64 {
	n, _ := get(d, key).(int64)
	return uint64(max(n, 0))
}
