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
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// m09P2Codes are the codes that ua-b answers M09's re-INVITEs with, by
// variant. The first offers PCMA only. In change the next goes back to PCMU.
// In refused and restart each of the others offers PCMU and leaves the call on
// PCMA.
var m09P2Codes = map[string][]int{"change": {200, 200}, "refused": {200, 488, 491, 487}, "restart": {200, 488}}

// m09RestartLength is how long the call of M09's variant restart lasts from t0.
const m09RestartLength = 90 * time.Second

// M09P2 judges a run of variant of M09's codec change, as M13 does its own.
func M09P2(r Run, variant string, queries []Query) (obs []g1.Observation, notes []string) {
	codes := m09P2Codes[variant]
	codecs := slices.Repeat([]string{judge.PCMA}, len(codes))
	if variant == "change" {
		codecs[1] = judge.PCMU
	}
	length := m13Length
	if variant == "restart" {
		length = m09RestartLength
	}
	return r.reinvited("m09", length, codes, codecs, queries, restored)
}

// restart is the restart.json of a driver that restarted Kamailio: its
// incarnation before From, when the driver stopped it, and at To, when it was
// open again with every set. Without To, the driver did not see that.
type restart struct {
	Before, After string
	From, To      time.Time
}

// restarted judges, as m09-restart, whether Kamailio restarted between the
// end of ua-a's first re-INVITE and its second one. If not, r says nothing of
// a restart and is void.
func (r Run) restarted(x restart) g1.Observation {
	const clock = "15:04:05.000"
	voids := r.unread("restart.json", "topology.json", "capture/bridge.pcap")
	if voids != nil {
		return g1.NewObservation("m09-restart", nil, voids)
	}
	if x.Before == "" || x.After == "" || x.Before == x.After || x.To.IsZero() {
		voids = append(voids, fmt.Sprintf("Kamailio's incarnation was %q before the restart and %q after it", x.Before, x.After))
	}
	seen := r.onBridge(r.callID())
	if end := final(seen, false, 2); end.Status == 0 || !end.At.Before(x.From) {
		voids = append(voids, fmt.Sprintf("the bridge capture has no end of re-INVITE 2 before the restart at %s", x.From.Format(clock)))
	}
	next := slices.IndexFunc(seen, func(l SIPLine) bool { return l.Sent && l.Status == 0 && l.Method == "INVITE" && l.CSeq == 3 })
	if next < 0 || !x.To.Before(seen[next].At) {
		voids = append(voids, fmt.Sprintf("the bridge capture has no re-INVITE 3 after the restart ended at %s", x.To.Format(clock)))
	}
	return g1.NewObservation("m09-restart", nil, voids)
}

// bootValue is the value that kamcmd htable.get prints of a key. Without its
// newline it may be cut.
var bootValue = regexp.MustCompile(`(?m)^\s*value: (\S+)\n`)

// boot returns a reader of Kamailio's incarnation into inc, from what
// kamcmd htable.get printed of the key boot of its table tok.
func boot(inc *string) func(path string) error {
	return func(path string) error {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		m := bootValue.FindSubmatch(b)
		if m == nil {
			return fmt.Errorf("no incarnation of Kamailio in %q", b)
		}
		*inc = string(m[1])
		return nil
	}
}

// restarts returns a reader of Kamailio's Pods into n, the restarts of the
// container kamailio by Pod UID.
func restarts(n *map[string]int32) func(path string) error {
	return func(path string) error {
		var pods corev1.PodList
		if err := parse(&pods)(path); err != nil {
			return err
		}
		if len(pods.Items) == 0 {
			return errors.New("no Pod of Kamailio")
		}
		got := map[string]int32{}
		for _, p := range pods.Items {
			i := slices.IndexFunc(p.Status.ContainerStatuses, func(s corev1.ContainerStatus) bool { return s.Name == "kamailio" })
			if i < 0 {
				return fmt.Errorf("no status of the container kamailio in Pod %s", p.Name)
			}
			got[string(p.UID)] = p.Status.ContainerStatuses[i].RestartCount
		}
		*n = got
		return nil
	}
}

// unrestarted judges, as m09-incarnation, whether Kamailio kept its
// incarnation through each of spans, given as the one at its start and the
// one at its end, or "" if not known, and whether its container restarted from
// before the call to after it only as planned, once by the driver or not at all.
// Without the planned restart it is void.
func (r Run) unrestarted(before, after map[string]int32, planned bool, spans ...[2]string) g1.Observation {
	var fails []string
	voids := r.unread("kamailio-boot-before.txt", "kamailio-boot-after.txt", "kamailio-pods-before.json", "kamailio-pods-after.json", "restart.json")
	want := maps.Clone(before)
	if planned {
		for uid := range want {
			want[uid]++
		}
	}
	switch {
	case before == nil || after == nil || maps.Equal(after, want): // voids has why one is not known
	case maps.Equal(after, before):
		voids = append(voids, "Kamailio's container did not restart for the driver")
	default:
		fails = append(fails, fmt.Sprintf("the restarts of Kamailio's container by Pod UID went from %v to %v, want %v", before, after, want))
	}
	for _, s := range spans {
		why := fmt.Sprintf("Kamailio's incarnation was %q and then %q, with no restart by the driver between", s[0], s[1])
		switch {
		case s[0] == "" || s[1] == "":
			voids = append(voids, why)
		case s[0] != s[1]:
			fails = append(fails, why)
		}
	}
	return g1.NewObservation("m09-incarnation", fails, voids)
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
