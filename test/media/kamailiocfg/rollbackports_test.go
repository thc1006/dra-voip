//go:build g0a && rtpengine263 && linux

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

package kamailiocfg_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// RTPengine 26.3 keeps the sockets of a rolled back offer until the call
// ends. With WITH_CODEC_CHANGE and WITH_ROLLBACK, 70 rejected codec
// changes, and 70 rejected holds to 0.0.0.0, are rolled back and leave
// the relay with the sockets of the call's last exchange. Kamailio refuses
// a new port or address itself.
func TestG2RollbackKeepsNoPorts(t *testing.T) {
	r := startRTPengine(t, g0a.RTPengine263Image)
	gate := startGate(t, r, "claim-1")
	cfg := append([]byte("#!define WITH_ROLLBACK\n#!define WITH_CODEC_CHANGE\n"), kamailio.G2...)
	k := startCfg(t, cfg, uaList, fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (1, 'udp:%s');\n", gate.LocalAddr()))
	k.open(map[int]string{1: "1:1:claim-1:" + gateEpoch})
	u := newUA(t, "callee", answerSDP)
	u.re.Store(488)
	const rejections = 70
	rolled := 0
	for n, tc := range []struct {
		name, sdp string
		rolled    bool
	}{
		{"codec", strings.Replace(offer, "RTP/AVP 0\r\na=rtpmap:0 PCMU", "RTP/AVP 8\r\na=rtpmap:8 PCMA", 1), true},
		{"hold0", strings.Replace(hold, "c=IN IP4 127.0.0.1", "c=IN IP4 0.0.0.0", 1), true},
		{"ports", strings.Replace(offer, "m=audio 40000", "m=audio 40002", 1), false},
		{"address", strings.Replace(offer, "c=IN IP4 127.0.0.1", "c=IN IP4 127.0.0.3", 1), false},
	} {
		c := k.dial("rollback-ports-"+tc.name, offer, u)
		// An RTP and an RTCP socket for each side of each call.
		before := 4 * (n + 1)
		if !eventually(func() bool { return r.sockets(t) == before }) {
			t.Fatalf("%s: %d media sockets after the call's setup, want %d", tc.name, r.sockets(t), before)
		}
		for i := range rejections {
			if _, m := c.send("INVITE", tc.sdp); m.Status != 488 {
				t.Fatalf("%s: re-INVITE %d: final response %d, want 488", tc.name, i+1, m.Status)
			}
		}
		if tc.rolled {
			rolled += rejections
		}
		if got := k.value("rbk1", 1); got != strconv.Itoa(rolled) {
			t.Errorf("%s: rollbacks of set 1: %s, want %d", tc.name, got, rolled)
		}
		if !eventually(func() bool { return r.sockets(t) == before }) {
			t.Errorf("%s: %d rolled back re-INVITEs left %d media sockets, want the %d of the call's last exchange",
				tc.name, rejections, r.sockets(t), before)
		}
	}
	if _, m := k.inviteSDP("rollback-ports-after", "callee@"+u.addr, offer); m.Status != 200 {
		t.Errorf("INVITE after the rejections: final response %d, want 200", m.Status)
	}
}
