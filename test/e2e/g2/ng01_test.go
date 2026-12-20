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

package g2

import (
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// The call of the bridge capture fixture, a lab check run's, and where
// Kamailio sent its requests.
const lab5aCall = "PZODb5GaK8rBClTtsWhQaAj8GMOc.xyi"

var (
	lab5aKamailio = netip.MustParseAddr("10.77.0.10")
	lab5aGate     = netip.MustParseAddrPort("10.77.0.11:16450")
)

func lab5aUDP(t *testing.T) []capture.UDP {
	t.Helper()
	udps, _, err := capture.ReadUDP("../../media/g0b/testdata/g2-sip-ng.pcap")
	if err != nil {
		t.Fatal(err)
	}
	return udps
}

func TestKamailioRequests(t *testing.T) {
	udps := lab5aUDP(t)
	reqs, err := kamailioRequests(udps, lab5aKamailio, lab5aGate, lab5aCall)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range reqs {
		got = append(got, fmt.Sprint(r.Value["command"]))
	}
	if strings.Join(got, " ") != "offer answer delete" {
		t.Errorf("requests %v, want offer, answer and delete", got)
	}
	// Kamailio's retransmission keeps the cookie.
	i := slices.IndexFunc(udps, func(u capture.UDP) bool { return u.Dst == lab5aGate })
	again := append(slices.Clone(udps), udps[i])
	if reqs, err := kamailioRequests(again, lab5aKamailio, lab5aGate, lab5aCall); err != nil || len(reqs) != 3 {
		t.Errorf("with a retransmission: %d requests, error %v; want 3", len(reqs), err)
	}
	other := udps[i]
	other.Src, other.Payload = netip.MustParseAddrPort("10.77.0.21:40000"), append([]byte("q"), other.Payload...)
	if reqs, err := kamailioRequests(append(again, other), lab5aKamailio, lab5aGate, lab5aCall); err != nil || len(reqs) != 3 {
		t.Errorf("with a request from another host: %d requests, error %v; want 3", len(reqs), err)
	}
	for _, tc := range []struct {
		name string
		gate netip.AddrPort
		call string
		want int
	}{
		{"another gate", netip.MustParseAddrPort("10.77.0.12:16439"), lab5aCall, 0},
		{"another call", lab5aGate, "c2", 0},
	} {
		if reqs, err := kamailioRequests(udps, lab5aKamailio, tc.gate, tc.call); err != nil || len(reqs) != tc.want {
			t.Errorf("%s: %d requests, error %v; want %d", tc.name, len(reqs), err, tc.want)
		}
	}
	bad := udps[i]
	bad.Payload = []byte("0_1 d7:command5:offer")
	if _, err := kamailioRequests([]capture.UDP{bad}, lab5aKamailio, lab5aGate, lab5aCall); err == nil {
		t.Error("a request cut short: no error")
	}
}

// gateSent is what the gate sends RTPengine for reqs: each without its
// dra-* keys, under its own cookie.
func gateSent(reqs []ngstream.Message) []ngstream.Message {
	var sent []ngstream.Message
	for i, r := range reqs {
		v := maps.Clone(r.Value)
		maps.DeleteFunc(v, func(k string, _ any) bool { return strings.HasPrefix(k, "dra-") })
		sent = append(sent, ngstream.Message{At: r.At, Cookie: fmt.Sprintf("bd84b48c13d892e0dfbd4010cffde4df-%d", i+1), Value: v})
	}
	return sent
}

func TestForwarded(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(reqs, sent *[]ngstream.Message)
		want   string // results of offer, answer and delete
		notes  int
	}{
		{"holds", func(_, _ *[]ngstream.Message) {}, "holds holds holds", 0},
		{"the gate's own messages", func(_, sent *[]ngstream.Message) {
			*sent = append(*sent, ngstream.Message{Cookie: "c-9", Value: map[string]any{"command": "ping"}},
				ngstream.Message{Cookie: "c-10", Value: map[string]any{"command": "list"}})
		}, "holds holds holds", 2},
		{"an epoch left in the offer", func(reqs, sent *[]ngstream.Message) {
			(*sent)[0].Value["dra-relay-epoch"] = (*reqs)[0].Value["dra-relay-epoch"]
		}, "fail holds holds", 1},
		{"an entry changed", func(_, sent *[]ngstream.Message) { (*sent)[1].Value["sdp"] = "v=0" }, "holds fail holds", 1},
		{"an entry dropped", func(_, sent *[]ngstream.Message) { delete((*sent)[1].Value, "to-tag") }, "holds fail holds", 1},
		{"the delete not forwarded", func(_, sent *[]ngstream.Message) { *sent = (*sent)[:2] }, "holds holds fail", 0},
		{"the delete forwarded twice", func(_, sent *[]ngstream.Message) { *sent = append(*sent, (*sent)[2]) }, "holds holds fail", 0},
		{"no delete from Kamailio", func(reqs, sent *[]ngstream.Message) { *reqs, *sent = (*reqs)[:2], (*sent)[:2] }, "holds holds void", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reqs, err := kamailioRequests(lab5aUDP(t), lab5aKamailio, lab5aGate, lab5aCall)
			if err != nil {
				t.Fatal(err)
			}
			sent := gateSent(reqs)
			tc.change(&reqs, &sent)
			checks, notes := forwarded(reqs, sent)
			var got []string
			for i, c := range checks {
				r := "holds"
				switch {
				case c.void != nil && c.err == nil:
					r = "void"
				case c.void == nil && c.err != nil:
					r = "fail"
				case c.void != nil:
					r = "both"
				}
				if c.id != "ng01-"+ng01Commands[i] {
					t.Errorf("check %d is %s", i, c.id)
				}
				got = append(got, r)
			}
			if strings.Join(got, " ") != tc.want || len(notes) != tc.notes {
				t.Errorf("results %v, notes %q; want %s and %d notes", got, notes, tc.want, tc.notes)
			}
		})
	}
}

func TestDRAKeys(t *testing.T) {
	src, dst := netip.MustParseAddrPort("127.0.0.1:40000"), netip.MustParseAddrPort("127.0.0.1:27805")
	ok := ngstream.Message{Cookie: "e-1", Value: map[string]any{"command": "offer"}}
	left := ngstream.Message{Cookie: "e-2", Value: map[string]any{"command": "offer", "dra-claim-uid": "u", "dra-relay-epoch": "e"}}
	if err := draKeys([]ngstream.Direction{{Src: src, Dst: dst, Messages: []ngstream.Message{ok}}}); err != nil {
		t.Errorf("no dra-* key: %v", err)
	}
	err := draKeys([]ngstream.Direction{{Src: src, Dst: dst, Messages: []ngstream.Message{ok}}, {Src: dst, Dst: src, Messages: []ngstream.Message{left}}})
	if want := "127.0.0.1:27805 to 127.0.0.1:40000 under cookie e-2 has dra-claim-uid\n127.0.0.1:27805 to 127.0.0.1:40000 under cookie e-2 has dra-relay-epoch"; fmt.Sprint(err) != want {
		t.Errorf("error %q, want %q", err, want)
	}
}
