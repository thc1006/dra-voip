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

func TestEpochGate(t *testing.T) {
	g, k := udp(t), udp(t)
	gateSide, backend := net.Pipe()
	got := make(chan string, 4)
	pipeBackend(t, backend, got)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	epoch, err := ids.ParseEpochID(testEpoch)
	if err != nil {
		t.Fatal(err)
	}
	eg := &epochGate{claim: claimUID, epoch: epoch, backend: ngBackend{gateSide, bufio.NewReader(gateSide), log}}
	go func() { _ = serveNG(g, log, eg.handle) }()

	offer := dict{{"command", "offer"}, {"call-id", "c1"}, {"from-tag", "f1"}, {"sdp", "v=0\r\n"},
		{"dra-proto", "2"}, {"dra-claim-uid", claimUID}, {"dra-relay-epoch", testEpoch}, {"dra-request-id", "r1"}}
	refused := func(reason string) string {
		return string(encodeNG("k1", dict{{"result", "error"}, {"error-reason", reason}}))
	}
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
	big := withKey(offer, "sdp", strings.Repeat("x", 900))
	if n := len(encodeNG("k2", big)); n <= maxRequest || n > maxIngress {
		t.Fatalf("big offer of %d bytes", n)
	}
	// None of those reached the backend. Requests that pass go there under
	// the gate's cookies and without their dra-* keys.
	for i, req := range []dict{offer, withKey(offer, "command", "delete"), big} {
		if reply := ask(t, k, g, string(encodeNG("k2", req))); reply != "k2 d6:result2:ok3:sdp10:v=0\r\ne=1\r\ne" {
			t.Errorf("%s: reply %q", req[0].val, reply)
		}
		if sent, want := <-got, string(encodeNG(testEpoch+"-"+strconv.Itoa(i+1), req[:4])); sent != want {
			t.Errorf("%s: backend got %q, want %q", req[0].val, sent, want)
		}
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
