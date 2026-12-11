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

import (
	"bufio"
	"errors"
	"io"
	"log/slog"
	"net"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/ids"
)

const testEpoch = "4f0c2a9d1e7b3c5a8d6e2f1a0b9c8d7e"

// withKey returns a copy of d with key set to v, or without key if v is nil.
func withKey(d dict, key string, v any) dict {
	d = slices.Clone(d)
	i := slices.IndexFunc(d, func(e entry) bool { return e.key == key })
	switch {
	case v == nil:
		return slices.Delete(d, i, i+1)
	case i < 0:
		return append(d, entry{key, v})
	}
	d[i].val = v
	return d
}

// refusal is the gate's reply under cookie to a request refused for reason.
func refusal(cookie, reason string) string {
	return string(encodeNG(cookie, errorReply(errors.New(reason))))
}

// startEpochGate runs an epochGate on a UDP socket it returns, with a fake
// RTPengine that puts each request on got.
func startEpochGate(t *testing.T) (*net.UDPConn, chan string) {
	t.Helper()
	g := udp(t)
	gateSide, backend := net.Pipe()
	got := make(chan string, 4)
	pipeBackend(t, backend, got)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	epoch, err := ids.ParseEpochID(testEpoch)
	if err != nil {
		t.Fatal(err)
	}
	eg := &epochGate{claim: claimUID, epoch: epoch, backend: ngBackend{gateSide, bufio.NewReader(gateSide), log}, done: map[string]result{}}
	go func() { _ = serveNG(g, log, eg.handle) }()
	return g, got
}

var testOffer = dict{{"command", "offer"}, {"call-id", "c1"}, {"from-tag", "f1"}, {"sdp", "v=0\r\n"},
	{"dra-proto", "2"}, {"dra-claim-uid", claimUID}, {"dra-relay-epoch", testEpoch}, {"dra-request-id", "r1"}}

func TestEpochGate(t *testing.T) {
	g, got := startEpochGate(t)
	k := udp(t)
	offer := testOffer
	refused := func(reason string) string { return refusal("k1", reason) }
	theirs := func(claim, epoch string) string {
		return refused("claim " + claim + ", epoch " + epoch + " not this gate's")
	}
	for _, c := range []struct {
		name string
		req  any
		want string
	}{
		{"ping", dict{{"command", "ping"}}, "k1 d6:result4:ponge"},
		{"cli", withKey(offer, "command", "cli"), refused(`command "cli" not allowed`)},
		{"list", withKey(offer, "command", "list"), refused(`command "list" not allowed`)},
		{"no command", withKey(offer, "command", nil), refused(`command "" not allowed`)},
		{"rtpp-flags", withKey(offer, "rtpp-flags", "replace-origin"), refused(`key "rtpp-flags" not allowed`)},
		{"unknown dra key", withKey(offer, "dra-x", "1"), refused(`key "dra-x" not allowed`)},
		{"repeated", append(slices.Clone(offer), entry{"dra-request-id", "r2"}), refused(`key "dra-request-id" repeated`)},
		{"not a dictionary", []any{"offer"}, refused("request is not a dictionary")},
		{"unknown version", withKey(offer, "dra-proto", "3"), refused("dra-proto 3 not supported")},
		{"no version", withKey(offer, "dra-proto", nil), refused("dra-proto <nil> not supported")},
		{"other claim", withKey(offer, "dra-claim-uid", "x"), theirs("x", testEpoch)},
		{"no claim", withKey(offer, "dra-claim-uid", nil), theirs("<nil>", testEpoch)},
		{"old epoch", withKey(offer, "dra-relay-epoch", "0f0c2a9d1e7b3c5a8d6e2f1a0b9c8d7e"), theirs(claimUID, "0f0c2a9d1e7b3c5a8d6e2f1a0b9c8d7e")},
		{"no epoch", withKey(offer, "dra-relay-epoch", nil), theirs(claimUID, "<nil>")},
		{"epoch an integer", withKey(offer, "dra-relay-epoch", int64(7)), theirs(claimUID, "7")},
		{"no request ID", withKey(offer, "dra-request-id", nil), refused("no dra-request-id")},
		{"empty request ID", withKey(offer, "dra-request-id", ""), refused("no dra-request-id")},
		{"no call-id", withKey(offer, "call-id", nil), refused("no call-id")},
		{"no from-tag", withKey(offer, "from-tag", nil), refused("no from-tag")},
	} {
		if reply := ask(t, k, g, string(encodeNG("k1", c.req))); reply != c.want {
			t.Errorf("%s: reply %q, want %q", c.name, reply, c.want)
		}
	}
	// Over 1024 bytes from Kamailio, but not once the dra-* keys are gone.
	big := withKey(withKey(offer, "sdp", strings.Repeat("x", 900)), "dra-request-id", "r3")
	if n := len(encodeNG("k2", big)); n <= maxRequest || n > maxIngress {
		t.Fatalf("big offer of %d bytes", n)
	}
	// None of those reached the backend. Requests that pass go there under
	// the gate's cookies and without their dra-* keys.
	del := withKey(withKey(offer, "command", "delete"), "dra-request-id", "r2")
	for i, req := range []dict{offer, del, big} {
		if reply := ask(t, k, g, string(encodeNG("k2", req))); reply != "k2 d6:result2:ok3:sdp10:v=0\r\ne=1\r\ne" {
			t.Errorf("%s: reply %q", req[0].val, reply)
		}
		if sent, want := <-got, string(encodeNG(testEpoch+"-"+strconv.Itoa(i+1), req[:4])); sent != want {
			t.Errorf("%s: backend got %q, want %q", req[0].val, sent, want)
		}
	}
}

// A request ID goes to RTPengine once; the gate answers it again from its
// result, and refuses it with other content.
func TestEpochGateRequestIDs(t *testing.T) {
	g, got := startEpochGate(t)
	k := udp(t)
	const ok = " d6:result2:ok3:sdp10:v=0\r\ne=1\r\ne"
	del := dict{{"command", "delete"}, {"call-id", "c1"}, {"from-tag", "f1"}, {"sip-message-type", "sip_request"},
		{"dra-proto", "2"}, {"dra-claim-uid", claimUID}, {"dra-relay-epoch", testEpoch}, {"dra-request-id", "r2"}}
	reordered := slices.Concat(testOffer[1:4], testOffer[:1], testOffer[4:])
	for _, c := range []struct {
		name string
		req  dict
		want string
	}{
		{"offer", testOffer, "k1" + ok},
		{"offer again", testOffer, "k2" + ok},
		{"offer, keys reordered", reordered, "k3" + ok},
		{"offer, other SDP", withKey(testOffer, "sdp", "v=1\r\n"), refusal("k4", `request ID "r1" reused with other content`)},
		{"delete", del, "k5" + ok},
		{"delete from a reply", withKey(del, "sip-message-type", "sip_reply"), "k6" + ok},
		{"delete, other from-tag", withKey(del, "from-tag", "f2"), refusal("k7", `request ID "r2" reused with other content`)},
	} {
		if reply := ask(t, k, g, string(encodeNG(c.want[:2], c.req))); reply != c.want {
			t.Errorf("%s: reply %q, want %q", c.name, reply, c.want)
		}
	}
	// RTPengine got the offer and the delete, once each.
	for _, want := range []string{"offer", "delete"} {
		if sent := <-got; !strings.Contains(sent, "7:command"+strconv.Itoa(len(want))+":"+want) {
			t.Errorf("backend got %q, want the %s", sent, want)
		}
	}
	if len(got) != 0 {
		t.Errorf("backend got %q too", <-got)
	}
}

func TestExchangeDropsOtherCookies(t *testing.T) {
	gateSide, backend := net.Pipe()
	t.Cleanup(func() { _ = backend.Close() })
	go func() {
		_, _ = backend.Read(make([]byte, 64))
		_, _ = io.WriteString(backend, "x1 d6:result2:oke"+"e1 d6:result4:ponge")
	}()
	b := ngBackend{gateSide, bufio.NewReader(gateSide), slog.New(slog.NewTextHandler(io.Discard, nil))}
	reply, err := b.exchange("e1", dict{{"command", "ping"}})
	if want := (dict{{"result", "pong"}}); err != nil || !reflect.DeepEqual(reply, want) {
		t.Errorf("reply %#v, %v; want %#v", reply, err, want)
	}
}
