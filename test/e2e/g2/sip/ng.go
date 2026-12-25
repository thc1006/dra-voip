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
	"cmp"
	"net/netip"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// ngString returns the string that NG message m has for key k.
func ngString(m ngstream.Message, k string) string {
	s, _ := m.Value[k].(string)
	return s
}

// requests is g2.KamailioRequests, but a datagram that is not an NG
// request loses only itself: err names the first one.
func requests(udps []capture.UDP, kam netip.Addr, gate netip.AddrPort, callID string) (reqs []ngstream.Message, err error) {
	udps = slices.DeleteFunc(slices.Clone(udps), func(u capture.UDP) bool {
		_, bad := g2.KamailioRequests([]capture.UDP{u}, kam, gate, callID)
		err = cmp.Or(err, bad)
		return bad != nil
	})
	reqs, _ = g2.KamailioRequests(udps, kam, gate, callID)
	return reqs, err
}

// sipMessage is a SIP message a capture saw.
type sipMessage struct {
	At time.Time
	sipmsg.Message
}

// firstSIP returns the first message of call callID from src to dst in
// udps that is takes, and false without one.
func firstSIP(udps []capture.UDP, src, dst netip.AddrPort, callID string, is func(sipmsg.Message) bool) (sipMessage, bool) {
	for _, u := range udps {
		if u.Src != src || u.Dst != dst {
			continue
		}
		if m, err := sipmsg.Parse(u.Payload); err == nil && m.CallID == callID && is(m) {
			return sipMessage{u.At, m}, true
		}
	}
	return sipMessage{}, false
}
