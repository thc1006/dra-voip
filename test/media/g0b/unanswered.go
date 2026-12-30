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

package g0b

import (
	"bytes"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// unansweredJudgment judges that NG15's run r in dir shows the handshake that
// fails: the relay sent the caller a ClientHello after the refusal, which
// Kamailio passes on once the relay has rolled back, and the caller, which
// had the time to, did not answer it. Without that the run is void.
func unansweredJudgment(dir string, r runjson.Run) runjson.Judgment {
	s := srtpCheck{dir: dir, r: r}
	s.unanswered()
	return s.judgment("path-handshake")
}

func (s *srtpCheck) unanswered() {
	c, relay, sip, legs, ok := s.call()
	if !ok {
		return
	}
	sent, refused, err := s.refusal(c, sip)
	if err != nil {
		s.void(err)
		return
	}
	rejected, bye := rejection(sip, legs.Callee.Addr(), sent), hangup(sip, refused)
	if rejected.IsZero() || bye.IsZero() {
		s.void(fmt.Errorf("the capture at Kamailio lacks %s's refusal or a BYE after it", c.Callee))
		return
	}
	atRelay, _ := s.tap(relay.Name)
	atUA, _ := s.tap(c.Caller)
	way := time.Duration(FormalNetem.DelayMs+FormalNetem.JitterMs)*time.Millisecond + handshakeSlack
	early, hellos, answers := 0, 0, 0
	for _, u := range atRelay {
		kind, _ := handshakeType(u.Payload)
		switch {
		case kind != 1 || u.Src.Addr() != relay.IP || u.Dst.Addr() != legs.Caller.Addr() || u.At.Before(sent):
		case u.At.Before(rejected):
			early++
		case u.Src == legs.RelayForCaller && u.Dst == legs.Caller && u.At.After(refused) && !u.At.After(bye.Add(-2*way)) && arrived(u, atUA, way):
			hellos++
		}
	}
	for _, u := range slices.Concat(atRelay, atUA) {
		if _, ok := handshakeType(u.Payload); ok && u.Src.Addr() == legs.Caller.Addr() && u.Dst.Addr() == relay.IP && !u.At.Before(sent) {
			answers++
		}
	}
	if early > 0 {
		s.void(fmt.Errorf("%s sent %s a ClientHello before %s's refusal", relay.Name, c.Caller, c.Callee))
	}
	if hellos == 0 {
		s.void(fmt.Errorf("%s got no ClientHello of %s after the refusal in time to answer before the BYE", c.Caller, relay.Name))
	}
	if answers > 0 {
		s.void(fmt.Errorf("%s answered a handshake after the re-INVITE", c.Caller))
	}
	for _, ua := range []string{c.Caller, c.Callee} {
		// The setup has two, RTP's and RTCP's.
		if n, ok := s.logged(ua, "channel completed!"); ok && n > 2 {
			s.void(fmt.Errorf("%s completed %d handshakes, want the setup's 2", ua, n))
		}
	}
}

// arrived reports whether got has u at most way later.
func arrived(u capture.UDP, got []capture.UDP, way time.Duration) bool {
	return slices.ContainsFunc(got, func(g capture.UDP) bool {
		d := g.At.Sub(u.At)
		return g.Src == u.Src && g.Dst == u.Dst && d >= 0 && d <= way && bytes.Equal(g.Payload, u.Payload)
	})
}

// rejection returns when Kamailio got the refusal of an INVITE from the host
// ua after from, or zero.
func rejection(sip []capture.UDP, ua netip.Addr, from time.Time) time.Time {
	for _, u := range sip {
		if m, err := sipmsg.Parse(u.Payload); err == nil && !m.IsRequest && m.CSeqMethod == "INVITE" && m.Status >= 300 && u.Src.Addr() == ua && u.At.After(from) {
			return u.At
		}
	}
	return time.Time{}
}
