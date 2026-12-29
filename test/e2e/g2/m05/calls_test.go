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

package m05

import (
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

var (
	testTopology = topology.G0a()
	testUA       = netip.MustParseAddrPort("10.77.0.21:5060")
	testGates    = map[string]netip.AddrPort{"R": netip.MustParseAddrPort("10.77.0.11:16450"), "R2": netip.MustParseAddrPort("10.77.0.12:16439")}
	testStart    = time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
)

// datagram returns a datagram from src to dst, i seconds into the run.
func datagram(i int, src, dst netip.AddrPort, payload string) capture.UDP {
	return capture.UDP{At: testStart.Add(time.Duration(i) * time.Second), Src: src, Dst: dst, Payload: []byte(payload)}
}

// sipDatagram returns a SIP message of call id, a request of method or,
// with status, its response, from the UA to Kamailio or back.
func sipDatagram(i int, method, id string, status int) capture.UDP {
	start := method + " sip:ua-b@10.77.0.22 SIP/2.0"
	kamailio := netip.AddrPortFrom(testTopology.Kamailio.IP, testTopology.SIPPort)
	src, dst := testUA, kamailio
	if status > 0 {
		start, src, dst = fmt.Sprintf("SIP/2.0 %d OK", status), kamailio, testUA
	}
	return datagram(i, src, dst, start+"\r\nCall-ID: "+id+"\r\nCSeq: 1 "+method+
		"\r\nFrom: <sip:ua-a@10.77.0.21>;tag=a\r\nTo: <sip:ua-b@10.77.0.22>\r\nContent-Length: 0\r\n\r\n")
}

// ngDatagram returns Kamailio's NG request command of call id to relay's gate.
func ngDatagram(i int, relay, cookie, command, id string) capture.UDP {
	return datagram(i, netip.AddrPortFrom(testTopology.Kamailio.IP, 40000), testGates[relay],
		fmt.Sprintf("%s d7:call-id%d:%s7:command%d:%se", cookie, len(id), id, len(command), command))
}

func TestM05Calls(t *testing.T) {
	udps := []capture.UDP{
		sipDatagram(1, "INVITE", "m05c1-a", 0),
		ngDatagram(2, "R", "1_1", "offer", "m05c1-a"),
		ngDatagram(3, "R", "1_1", "offer", "m05c1-a"),
		sipDatagram(4, "INVITE", "m05c1-a", 200),
		datagram(5, testUA, netip.AddrPortFrom(testTopology.Kamailio.IP, testTopology.SIPPort), "\r\n\r\n"),
		datagram(6, netip.MustParseAddrPort("10.77.0.21:4000"), netip.MustParseAddrPort("10.77.0.11:30000"), "\x80\x00 not SIP"),
		sipDatagram(7, "INVITE", "m05c3-a", 0),
		ngDatagram(8, "R2", "2_1", "offer", "m05c3-a"),
		sipDatagram(9, "INVITE", "m05c3-b", 0),
		ngDatagram(10, "R", "3_1", "offer", "m05c3-b"),
		sipDatagram(11, "INVITE", "m05c12-x", 0),
		sipDatagram(12, "INVITE", "other", 0),
		ngDatagram(13, "R", "4_1", "offer", "other"),
	}
	// A UA may send from a port other than Kamailio's.
	n1, n1OK := sipDatagram(14, "INVITE", "m05n1-a", 0), sipDatagram(16, "INVITE", "m05n1-a", 200)
	n1.Src = netip.MustParseAddrPort("10.77.0.23:5080")
	n1OK.Dst = n1.Src
	udps = append(udps, n1, ngDatagram(15, "R2", "5_1", "offer", "m05n1-a"), n1OK)
	got, err := calls(udps, testTopology, testGates)
	if err != nil {
		t.Fatal(err)
	}
	type summary struct {
		IDs   []string
		SIPAt []time.Duration
		NGOfR []string
		NGOf2 []string
	}
	sum := map[string]summary{}
	for name, c := range got {
		s := summary{IDs: c.ids}
		for _, p := range c.sip {
			s.SIPAt = append(s.SIPAt, p.at.Sub(testStart))
		}
		for _, m := range c.ng["R"] {
			s.NGOfR = append(s.NGOfR, m.Cookie)
		}
		for _, m := range c.ng["R2"] {
			s.NGOf2 = append(s.NGOf2, m.Cookie)
		}
		sum[name] = s
	}
	want := map[string]summary{
		"c1": {IDs: []string{"m05c1-a"}, SIPAt: []time.Duration{1 * time.Second, 4 * time.Second}, NGOfR: []string{"1_1"}},
		"c3": {IDs: []string{"m05c3-a", "m05c3-b"}, SIPAt: []time.Duration{7 * time.Second, 9 * time.Second}, NGOfR: []string{"3_1"}, NGOf2: []string{"2_1"}},
		"n1": {IDs: []string{"m05n1-a"}, SIPAt: []time.Duration{14 * time.Second, 16 * time.Second}, NGOf2: []string{"5_1"}},
	}
	if !reflect.DeepEqual(sum, want) {
		t.Errorf("calls = %+v, want %+v", sum, want)
	}
}

// The drain waits for a try that R or its RTPengine answered ok, or whose
// outcome R does not know.
func TestM05Owed(t *testing.T) {
	reply := func(relay, result string) []capture.UDP {
		return []capture.UDP{datagram(2, testGates[relay], netip.AddrPortFrom(testTopology.Kamailio.IP, 40000), "1_1 "+dict("result", result))}
	}
	c1 := call{ids: []string{"m05c1-0", "m05c1-a"}, ng: map[string][]ngstream.Message{"R": {{Cookie: "1_1", Value: map[string]any{"command": "offer", "call-id": "m05c1-a"}}}}}
	backend := func(result string) []ngstream.Direction {
		return []ngstream.Direction{{Messages: []ngstream.Message{{Cookie: "g-1", Value: map[string]any{"command": "offer", "call-id": "m05c1-a"}}}},
			{Messages: []ngstream.Message{{Cookie: "g-1", Value: map[string]any{"result": result}}}}}
	}
	for _, tc := range []struct {
		name string
		late gatefault.Late
		want []string
	}{
		{"nothing", gatefault.Late{Journal: []journal.Record{{Kind: journal.Request, ID: "r1", CallID: "m05c1-a"}}}, nil},
		{"accepted in the journal", gatefault.Late{Journal: []journal.Record{{Kind: journal.Reply, ID: "r1", CallID: "m05c1-a", Result: "ok"}}}, []string{"m05c1-a"}},
		{"refused in the journal", gatefault.Late{Journal: []journal.Record{{Kind: journal.Reply, ID: "r1", CallID: "m05c1-a", Result: "error"}}}, nil},
		{"unknown in the journal", gatefault.Late{Journal: []journal.Record{{Kind: journal.Unknown, ID: "r1", CallID: "m05c1-a"}}}, []string{"m05c1-a"}},
		{"accepted by RTPengine", gatefault.Late{Backend: backend("ok")}, []string{"m05c1-a"}},
		{"refused by RTPengine", gatefault.Late{Backend: backend("error")}, nil},
		{"not answered by RTPengine", gatefault.Late{Backend: backend("ok")[:1]}, []string{"m05c1-a"}},
		{"its answer maybe lost", gatefault.Late{Backend: backend("ok")[:1], BackendErr: errors.New("lost")}, nil},
		{"accepted by the gate", gatefault.Late{Gate: reply("R", "ok")}, []string{"m05c1-a"}},
		{"refused by the gate", gatefault.Late{Gate: reply("R", "error")}, nil},
		{"accepted by R2's gate", gatefault.Late{Gate: reply("R2", "ok")}, nil},
	} {
		if got := owed(c1, tc.late, testGates["R"]); !slices.Equal(got, tc.want) {
			t.Errorf("%s: owed = %q, want %q", tc.name, got, tc.want)
		}
	}
	c1.ng["R"][0].Value["command"] = "delete"
	if got := owed(c1, gatefault.Late{Gate: reply("R", "ok")}, testGates["R"]); got != nil {
		t.Errorf("only its delete accepted by the gate: owed = %q, want none", got)
	}
}

// Only a message first sent after the cutoff asks for a request after it:
// no response, no other method and no copy of an earlier message does.
func TestM05Asked(t *testing.T) {
	for _, tc := range []struct {
		command, method string
		status          int
		sent            []int
		want            float64 // 0 for never
	}{
		{"offer", "INVITE", 0, []int{41}, 41},
		{"offer", "INVITE", 0, []int{39}, 0},
		{"offer", "INVITE", 0, []int{39, 41}, 0},
		{"offer", "INVITE", 200, []int{41}, 0},
		{"answer", "INVITE", 200, []int{41}, 41},
		{"answer", "INVITE", 180, []int{41}, 0},
		{"answer", "BYE", 200, []int{41}, 0},
		{"delete", "BYE", 0, []int{41}, 41},
		{"delete", "BYE", 0, []int{39, 41}, 0},
		{"delete", "INVITE", 0, []int{41}, 0},
	} {
		var c call
		for _, at := range tc.sent {
			m, err := sipmsg.Parse(sipDatagram(at, tc.method, "m05c1-a", tc.status).Payload)
			if err != nil {
				t.Fatal(err)
			}
			c.sip = append(c.sip, sipPacket{sec(float64(at)), m})
		}
		var want time.Time
		if tc.want > 0 {
			want = sec(tc.want)
		}
		if got := c.asked(tc.command, sec(40)); !got.Equal(want) {
			t.Errorf("%s, %s %d at %v: asked = %v, want %v", tc.command, tc.method, tc.status, tc.sent, got, want)
		}
	}
}

func TestM05CallsUnhealthyCapture(t *testing.T) {
	good := []capture.UDP{sipDatagram(1, "INVITE", "m05c1-a", 0), ngDatagram(2, "R", "1_1", "offer", "m05c1-a")}
	for name, bad := range map[string]capture.UDP{
		"a SIP datagram that does not parse":   datagram(3, testUA, netip.AddrPortFrom(testTopology.Kamailio.IP, testTopology.SIPPort), "INVITE"),
		"a datagram to a gate, not NG request": datagram(3, netip.AddrPortFrom(testTopology.Kamailio.IP, 40000), testGates["R2"], "1_2 d7:command"),
	} {
		if got, err := calls(append(slices.Clone(good), bad), testTopology, testGates); err == nil || got != nil {
			t.Errorf("with %s: calls = %v, %v; want only an error", name, got, err)
		}
	}
}

func TestM05Backend(t *testing.T) {
	msg := func(i int, cookie string, v map[string]any) ngstream.Message {
		return ngstream.Message{At: testStart.Add(time.Duration(i) * time.Second), Cookie: cookie, Value: v}
	}
	dirs := []ngstream.Direction{
		{Messages: []ngstream.Message{
			msg(1, "a-1", map[string]any{"command": "offer", "call-id": "m05c1-a"}),
			msg(3, "c-1", map[string]any{"command": "list"}),
			msg(5, "b-1", map[string]any{"command": "delete", "call-id": "other"}),
		}},
		{Messages: []ngstream.Message{
			msg(2, "a-1", map[string]any{"result": "ok"}),
			msg(4, "c-1", map[string]any{"result": "ok", "calls": []any{"other", "m05c1-a"}}),
			msg(6, "b-1", map[string]any{"result": "ok"}),
		}},
	}
	var got []string
	for _, m := range backendOf(dirs, []string{"m05c1-x", "m05c1-a"}) {
		got = append(got, fmt.Sprintf("%s %v", m.Cookie, m.Value["command"]))
	}
	if want := []string{"a-1 offer", "a-1 <nil>", "c-1 list", "c-1 <nil>"}; !slices.Equal(got, want) {
		t.Errorf("backendOf(c1) = %q, want %q", got, want)
	}
	if got := backendOf(dirs, []string{"m05n1-a"}); got != nil {
		t.Errorf("backendOf(n1) = %v, want none", got)
	}
}
