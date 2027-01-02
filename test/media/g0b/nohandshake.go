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
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// noHandshakeJudgment judges that NG15's run r in dir has no DTLS handshake
// after the setup's: from the refused re-INVITE to the BYE neither the relay
// nor a UA sent a handshake message in the clear to the other, and no UA
// completed more than the setup's two.
func noHandshakeJudgment(dir string, r runjson.Run) runjson.Judgment {
	s := srtpCheck{dir: dir, r: r}
	s.noHandshake()
	return s.judgment("path-no-handshake")
}

func (s *srtpCheck) noHandshake() {
	c, relay, sip, legs, ok := s.call()
	if !ok {
		return
	}
	sent, refused, err := s.refusal(c, sip)
	if err != nil {
		s.void(err)
		return
	}
	bye := hangup(sip, refused)
	if bye.IsZero() {
		s.void(fmt.Errorf("the capture at Kamailio lacks a BYE after %s's refusal", c.Callee))
		return
	}
	atRelay, _ := s.tap(relay.Name)
	uas := []netip.Addr{legs.Caller.Addr(), legs.Callee.Addr()}
	for _, u := range atRelay {
		kind, ok := handshakeType(u.Payload)
		if !ok || u.At.Before(sent) || u.At.After(bye) {
			continue
		}
		if u.Src.Addr() == relay.IP && slices.Contains(uas, u.Dst.Addr()) || u.Dst.Addr() == relay.IP && slices.Contains(uas, u.Src.Addr()) {
			s.fail("%v sent %v a handshake message of type %d, %v after the re-INVITE", u.Src, u.Dst, kind, u.At.Sub(sent).Round(time.Millisecond))
			break
		}
	}
	for _, ua := range []string{c.Caller, c.Callee} {
		// The setup has two, RTP's and RTCP's.
		if n, ok := s.logged(ua, "channel completed!"); ok && n > 2 {
			s.fail("%s completed %d handshakes, want the setup's 2", ua, n)
		}
	}
}
