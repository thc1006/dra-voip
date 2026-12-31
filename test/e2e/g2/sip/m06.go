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
	"bytes"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

const (
	// m06Length and m06HeldLength are how long the calls of M06's variants
	// long and hold last from t0.
	m06Length     = 3700 * time.Second
	m06HeldLength = 600 * time.Second
	// m06Expired is how long after the reply to a call's first offer its
	// entry in Kamailio's rtpengine module has expired, with a
	// hash_table_tout of 300 s: the module counts whole seconds.
	m06Expired = 301 * time.Second
	// m06Rows is the module's hash_table_size, which g2.cfg leaves alone.
	m06Rows = 256
)

// M06HoldRun is the evidence of M06's variant hold: the held call of Run,
// and a second call that drops the held call's expired entry.
type M06HoldRun struct {
	Run
	// Args are the arguments of Kamailio's container.
	Args []string
	// Second is the second call's Call-ID, and Totals the module's count
	// of entries before that call and after its delete. SceneUnread says
	// why any of the three could not be read.
	Second      string
	Totals      [2]int
	SceneUnread []string
}

// M06Row returns the row of Kamailio's rtpengine hash table that holds
// callID (str_hash in rtpengine_hash.c at tag 6.1.6), and false for a
// Call-ID that is not ASCII: the module adds each byte as a char, whose
// sign depends on the platform.
func M06Row(callID string) (row uint32, ok bool) {
	h := uint32(5381)
	for _, b := range []byte(callID) {
		if b > 127 {
			return 0, false
		}
		h = h<<5 + h + uint32(b)
	}
	return h % m06Rows, true
}

// replaced returns why it is not shown that the entry of the held call c
// was gone from Kamailio's table at its resume.
func (r M06HoldRun) replaced(c call) []string {
	voids := slices.Clone(r.SceneUnread)
	if i := slices.Index(r.Args, "HASH_TABLE_TOUT=300"); i < 1 || r.Args[i-1] != "-A" {
		voids = append(voids, "Kamailio is not known to have run with -A HASH_TABLE_TOUT=300")
	}
	held, ok := M06Row(c.ID)
	if second, ascii := M06Row(r.Second); !ok || !ascii || second != held {
		voids = append(voids, fmt.Sprintf("the second call's Call-ID %q is not in the row of the held call's %q", r.Second, c.ID))
	}
	if r.Totals != [2]int{1, 0} {
		voids = append(voids, fmt.Sprintf("the module had %d entries before the second call and %d after its delete, want 1 and 0", r.Totals[0], r.Totals[1]))
	}

	kam, a := r.kamailio(r.A.Name)
	gate := netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort)
	first, _ := requests(r.Bridge, kam.Addr(), gate, c.ID)
	var answered, offered time.Time
	if i := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool {
		return len(first) > 0 && u.Src == gate && bytes.HasPrefix(u.Payload, []byte(first[0].Cookie+" "))
	}); i >= 0 {
		answered = r.Bridge[i].At
	}
	for _, gate := range r.gates() {
		reqs, _ := requests(r.Bridge, kam.Addr(), gate, r.Second)
		if len(reqs) > 0 && (offered.IsZero() || reqs[0].At.Before(offered)) {
			offered = reqs[0].At
		}
	}
	invite, ok := firstSIP(r.Bridge, a, kam, c.ID, func(m sipmsg.Message) bool { return requestOf("INVITE")(m) && m.CSeqNum == m09Moved[1] })
	switch after := offered.Sub(answered); {
	case answered.IsZero() || offered.IsZero() || !ok:
		voids = append(voids, "the bridge capture lacks the reply to the held call's first offer, the second call's offer or the resume")
	case after < m06Expired:
		voids = append(voids, fmt.Sprintf("the second call's offer came %v after the reply to the held call's, want at least %v", after, m06Expired))
	case !offered.Before(invite.At):
		voids = append(voids, "the second call's offer came after the resume")
	}
	return voids
}

// elsewhere returns why call c did not stay on its relay: another relay's
// gate got a request of it.
func (r Run) elsewhere(c call) (fails, voids []string) {
	if c.Lacks != "" {
		return nil, []string{c.Lacks}
	}
	for _, relay := range r.Topology.Relays {
		if relay.Name == c.Relay.Name {
			continue
		}
		reqs, err := requests(r.Bridge, r.Topology.Kamailio.IP, netip.AddrPortFrom(relay.IP, relay.NGPort), c.ID)
		if err != nil {
			voids = append(voids, "the bridge capture: "+err.Error())
		}
		if len(reqs) > 0 {
			fails = append(fails, fmt.Sprintf("%s got a %s of the call, want only %s to", relay.Name, ngString(reqs[0], "command"), c.Relay.Name))
		}
	}
	return fails, voids
}

// crossings notes how long after ua-a's hold and resume of call c reached
// Kamailio it sent each on to ua-b, by the bridge capture.
func (r Run) crossings(c call) (notes []string) {
	kam, a := r.kamailio(r.A.Name)
	_, b := r.kamailio(r.B.Name)
	for i, what := range []string{"hold", "resume"} {
		is := func(m sipmsg.Message) bool { return requestOf("INVITE")(m) && m.CSeqNum == m09Moved[i] }
		in, ok := firstSIP(r.Bridge, a, kam, c.ID, is)
		out, sent := firstSIP(r.Bridge, kam, b, c.ID, is)
		if ok && sent {
			notes = append(notes, fmt.Sprintf("the %s went on to %s %v after %s sent it", what, r.B.Name, out.At.Sub(in.At), r.A.Name))
		}
	}
	return notes
}

// M06Hold judges a run of M06's variant hold: the held call's resume, with
// its entry gone from Kamailio's table, reaches the relay it was on and no
// other, and the media follows the hold to the call's end. A resume that
// went wrong fails whether or not the entry was gone. notes are what the
// case records and does not judge.
func M06Hold(r M06HoldRun) (obs []g1.Observation, notes []string) {
	r.Run = r.untilStop(m06HeldLength)
	t0, cs, c := r.setUp(m06HeldLength)
	resume, resumeVoids := r.moved(c, t0, m06HeldLength, r.besideLost(c))
	moved, movedVoids := r.elsewhere(c)
	resumeVoids = slices.Concat(resumeVoids, movedVoids, r.replaced(c))
	if len(cs) > len(m09Moved) {
		resumeVoids = append(resumeVoids, fmt.Sprintf("ua-a sent re-INVITEs %v, want a hold and a resume", cs))
	}
	media, mediaVoids, notes := r.heldMedia(c, t0, m06HeldLength)
	block, blockVoids := r.kept(c)
	return []g1.Observation{
		g1.NewObservation("m06-resume", append(resume, moved...), resumeVoids),
		g1.NewObservation("m06-media", media, mediaVoids),
		g1.NewObservation("m06-block", block, blockVoids),
	}, append(notes, r.crossings(c)...)
}

// M06Long judges a run of M06's variant long: the call is up, on its
// block, until it ends at 3,700 s. notes are as M06Hold's.
func M06Long(r Run) ([]g1.Observation, []string) { return r.m06Up(m06Length) }

// m06Up is M06Long for a call of length.
func (r Run) m06Up(length time.Duration) (obs []g1.Observation, notes []string) {
	r = r.untilStop(length)
	t0, _, c := r.setUp(length)
	media, mediaVoids, notes := r.callMedia(c, t0, length)
	media = append(media, r.wrongEnd(c, t0, length)...)
	block, blockVoids := r.kept(c)
	return []g1.Observation{
		g1.NewObservation("m06-media", media, mediaVoids),
		g1.NewObservation("m06-block", block, blockVoids),
	}, notes
}
