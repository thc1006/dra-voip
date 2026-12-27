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

package sip

import (
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// m09P2Codes are the codes that ua-b answers M09's re-INVITEs with, by
// variant. The first offers PCMA only. In change the next goes back to PCMU.
// In refused each of the others offers PCMU and leaves the call on PCMA.
var m09P2Codes = map[string][]int{"change": {200, 200}, "refused": {200, 488, 491, 487}}

// M09P2 judges a run of variant of M09's codec change, as M13 does its own.
func M09P2(r Run, variant string, queries []Query) (obs []g1.Observation, notes []string) {
	codes := m09P2Codes[variant]
	codecs := slices.Repeat([]string{judge.PCMA}, len(codes))
	if variant == "change" {
		codecs[1] = judge.PCMU
	}
	return r.reinvited("m09", codes, codecs, queries, restored)
}

// payloadTypes are the RTP payload types of the codecs (RFC 3551 section 6).
var payloadTypes = map[string]uint8{judge.PCMU: 0, judge.PCMA: 8}

// sentCodecs returns why ua does not send the codec of codecs for each
// re-INVITE of cs, from a second after its final response, which ua sent if
// callee, to the next re-INVITE or BYE in its sip.log. lacks says where its
// logs do not show it.
func sentCodecs(ua UA, callee bool, cs []uint32, codecs []string) (fails, lacks []string) {
	for _, c := range cs {
		i := slices.IndexFunc(ua.SIP, func(l SIPLine) bool {
			return l.Sent == callee && l.Status >= 200 && l.Method == "INVITE" && l.CSeq == c
		})
		n := slices.IndexFunc(ua.SIP[i+1:], func(l SIPLine) bool {
			return l.Missing > 0 || l.Status == 0 && (l.Method == "BYE" || l.Method == "INVITE" && l.CSeq > c)
		})
		if i < 0 || n < 0 {
			lacks = append(lacks, fmt.Sprintf("%s's sip.log does not show when re-INVITE %d ended and what came next", ua.Name, c))
			continue
		}
		from, to := ua.SIP[i].At.Add(time.Second), ua.SIP[i+1+n].At
		sent := slices.DeleteFunc(slices.Clone(ua.Out), func(p Packet) bool { return p.At.Before(from) || !p.At.Before(to) })
		want := payloadTypes[codecs[nth(c, 2, len(codecs))]]
		if len(sent) == 0 {
			lacks = append(lacks, fmt.Sprintf("%s's rtp-out.tsv has no packet after re-INVITE %d", ua.Name, c))
		}
		if k := slices.IndexFunc(sent, func(p Packet) bool { return p.PT != want }); k >= 0 {
			fails = append(fails, fmt.Sprintf("%s sent payload type %d at %s, after re-INVITE %d, want %d", ua.Name, sent[k].PT, sent[k].At.Format("15:04:05.000"), c, want))
		}
	}
	return fails, lacks
}

// notOffered says which of M09's re-INVITEs cs of call callID, of n, udps do
// not show from ua-a, a, to Kamailio, kam, with the one codec it is to
// offer: PCMA first and then PCMU.
func notOffered(udps []capture.UDP, a, kam netip.AddrPort, callID string, cs []uint32, n int) []string {
	var voids []string
	for _, c := range cs {
		m, _ := firstSIP(udps, a, kam, callID, func(m sipmsg.Message) bool { return m.IsRequest && m.Method == "INVITE" && m.CSeqNum == c })
		want := payloadTypes[judge.PCMU]
		if nth(c, 2, n) == 0 {
			want = payloadTypes[judge.PCMA]
		}
		s, err := sipmsg.ParseSDP(m.Body)
		if err != nil || s.Audio == nil || !slices.Equal(s.Audio.PayloadTypes, []uint8{want}) {
			voids = append(voids, fmt.Sprintf("the bridge capture has no re-INVITE %d from ua-a that offers only payload type %d", c, want))
		}
	}
	return voids
}

// queryAfter returns the first of queries between ua-a's final response to
// re-INVITE cs[i] and its next one of cs, or its BYE after the last, by the
// call's SIP between ua-a and Kamailio, seen.
func queryAfter(queries []Query, seen []SIPLine, cs []uint32, i int) (Query, error) {
	end := final(seen, false, cs[i])
	next := slices.IndexFunc(seen, func(l SIPLine) bool {
		if i+1 < len(cs) {
			return l.Sent && l.Status == 0 && l.Method == "INVITE" && l.CSeq == cs[i+1]
		}
		return l.Sent && l.Status == 0 && l.Method == "BYE"
	})
	j := slices.IndexFunc(queries, func(q Query) bool {
		return end.Status != 0 && next >= 0 && q.At.After(end.At) && q.At.Before(seen[next].At)
	})
	if j < 0 {
		return Query{}, fmt.Errorf("no reply to a query between the end of re-INVITE %d and the next request", cs[i])
	}
	return queries[j], nil
}

// queriedCodecs returns why the reply to the query after each re-INVITE of
// cs does not name its codec of codecs, or is not as queried wants it for
// tags ft and tt and legs, nil if not known. lacks names the re-INVITEs
// without one. RTPengine names the codec with the most packets in the call
// so far.
func queriedCodecs(queries []Query, seen []SIPLine, cs []uint32, codecs []string, ft, tt string, legs *judge.Legs) (fails, lacks []string) {
	for i, cseq := range cs {
		got, err := queryAfter(queries, seen, cs, i)
		if err != nil {
			lacks = append(lacks, err.Error())
			continue
		}
		q, err := offline.ParseQuery(got.Reply)
		if err != nil {
			fails = append(fails, fmt.Sprintf("the reply after re-INVITE %d: %v", cseq, err))
			continue
		}
		if legs != nil {
			_, whys := queried(got.Reply, ft, tt, *legs)
			for _, why := range whys {
				fails = append(fails, fmt.Sprintf("after re-INVITE %d %s", cseq, why))
			}
		}
		want := codecs[nth(cseq, 2, len(codecs))]
		if i := slices.IndexFunc(q.Medias, func(m judge.QueryMedia) bool { return m.Codec != want }); i >= 0 {
			fails = append(fails, fmt.Sprintf("after re-INVITE %d the relay has codec %q, want %s", cseq, q.Medias[i].Codec, want))
		}
	}
	return fails, lacks
}
