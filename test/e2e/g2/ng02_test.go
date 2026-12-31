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
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// badRun returns an NG02 run that holds: the bad offers as m18.sh sends
// them, each refused for its own reason, and the right offer and its
// delete journaled and forwarded.
func badRun() Bad {
	dra := func(id, proto, claim, epoch string) [][2]any {
		return [][2]any{{"dra-proto", proto}, {"dra-claim-uid", claim}, {"dra-relay-epoch", epoch}, {"dra-request-id", id}}
	}
	b := Bad{Keys: Keys{Entries: map[string][][2]any{}, Replies: map[string][]byte{}}}
	for name, x := range map[string]struct {
		keys   [][2]any
		reason string
	}{
		"1":  {dra("n1", "2", "u1", "e1")[:3], "no dra-request-id"},
		"2":  {slices.Delete(dra("n2", "2", "u1", "e1"), 1, 2), "claim <nil>, epoch e1 not this gate's"},
		"3":  {slices.Delete(dra("n3", "2", "u1", "e1"), 2, 3), "claim u1, epoch <nil> not this gate's"},
		"4":  {dra("n4", "2", "u1", "e1")[1:], "dra-proto <nil> not supported"},
		"5":  {append(dra("n5", "2", "u1", "e1"), [2]any{"dra-request-id", "again"}), `key "dra-request-id" repeated`},
		"6":  {append(dra("n6", "2", "u1", "e1"), [2]any{"dra-relay-epoch", "es"}), `key "dra-relay-epoch" repeated`},
		"7":  {append(dra("n7", "2", "u1", "e1"), [2]any{"call-id", "again"}), `key "call-id" repeated`},
		"8":  {dra("n8", "3", "u1", "e1"), "dra-proto 3 not supported"},
		"9":  {dra("n9", "2", "u1", "es"), "claim u1, epoch es not this gate's"},
		"11": {dra("n11", "2", "us", "es"), "claim us, epoch es not this gate's"},
	} {
		b.Entries[name] = append([][2]any{{"command", "offer"}, {"call-id", "n" + name}}, x.keys...)
		b.Replies[name] = errorReply(x.reason)
	}
	right := append([][2]any{{"command", "offer"}, {"call-id", "k1"}, {"sdp", "s1"}}, dra("r1", "2", "u1", "e1")...)
	reused := slices.Clone(right)
	reused[2][1] = "s2"
	b.Entries["offer"], b.Entries["reused"] = right, reused
	b.Entries["delete"] = append([][2]any{{"command", "delete"}, {"call-id", "k1"}}, dra("r2", "2", "u1", "e1")...)
	b.Replies["offer"], b.Replies["delete"] = []byte("c1 d6:result2:oke"), []byte("c1 d6:result2:oke")
	b.Replies["reused"] = errorReply(`request ID "r1" reused with other content`)
	b.Records = []journal.Record{{Seq: 1, Kind: journal.Request, ID: "r1", CallID: "k1"}, {Seq: 2, Kind: journal.Reply, ID: "r1", CallID: "k1", Result: "ok"},
		{Seq: 3, Kind: journal.Request, ID: "r2", CallID: "k1"}, {Seq: 4, Kind: journal.Reply, ID: "r2", CallID: "k1", Result: "ok"}}
	b.Backend = []ngstream.Message{toBackend("ping", "", ""), toBackend("offer", "k1", "s1"), toBackend("delete", "k1", "")}
	return b
}

// toBackend is a request of the gate to RTPengine, without its empty keys.
func toBackend(command, call, sdp string) ngstream.Message {
	v := map[string]any{"command": command, "call-id": call, "sdp": sdp}
	maps.DeleteFunc(v, func(_ string, x any) bool { return x == "" })
	return ngstream.Message{Value: v}
}

func TestBadRefused(t *testing.T) {
	journals := func(id, call string) func(*Bad) {
		return func(b *Bad) {
			b.Records = append(b.Records, journal.Record{Seq: 5, Kind: journal.Request, ID: id, CallID: call})
		}
	}
	unsent := func(b *Bad) { b.Unsent = "ngsend exited 1" }
	noJournal := func(b *Bad) { b.NoJournal = "cut" }
	okReply := func(name string) func(*Bad) {
		return func(b *Bad) { b.Replies[name] = []byte("c1 d6:result2:oke") }
	}
	for _, tc := range []struct {
		name    string
		changes []func(*Bad)
		want    runjson.JudgmentResult
	}{
		{"as it should", nil, "holds"},
		{"the sender failed", []func(*Bad){unsent}, "void"},
		{"no record of one", []func(*Bad){func(b *Bad) { delete(b.Replies, "6") }}, "void"},
		{"no record of what one asked", []func(*Bad){func(b *Bad) { delete(b.Entries, "6") }}, "void"},
		{"no reply to one", []func(*Bad){func(b *Bad) { b.Replies["6"] = nil }}, "fail"},
		{"no reply to the last of a sender that failed", []func(*Bad){unsent, func(b *Bad) { b.Replies["6"], b.Last = nil, "6" }}, "void"},
		{"one answered ok", []func(*Bad){okReply("9")}, "fail"},
		{"one answered ok, the sender failed", []func(*Bad){okReply("9"), unsent}, "fail"},
		{"the reused ID answered ok", []func(*Bad){okReply("reused")}, "fail"},
		{"the reused ID answered ok, the right offer refused", []func(*Bad){okReply("reused"), func(b *Bad) { b.Replies["offer"] = b.Replies["8"] }}, "void"},
		{"one refused for another reason", []func(*Bad){func(b *Bad) { b.Replies["4"] = b.Replies["8"] }}, "fail"},
		{"one journaled", []func(*Bad){journals("n9", "n9")}, "fail"},
		{"one journaled, the journal cut", []func(*Bad){journals("n9", "n9"), noJournal}, "fail"},
		{"the second call-id journaled", []func(*Bad){journals("n7", "again")}, "fail"},
		{"the reused ID journaled", []func(*Bad){journals("r1", "k1")}, "fail"},
		{"another call journaled", []func(*Bad){journals("o1", "o1")}, "holds"},
		{"the journal cut", []func(*Bad){noJournal}, "void"},
		{"no record in the journal", []func(*Bad){func(b *Bad) { b.Records = nil }}, "void"},
		{"another relay's journal", []func(*Bad){func(b *Bad) { b.Records = nil }, journals("o1", "o1")}, "void"},
		{"no right offer in the journal", []func(*Bad){func(b *Bad) { b.Records = b.Records[2:] }}, "void"},
		{"no delete in the journal", []func(*Bad){func(b *Bad) { b.Records = b.Records[:2] }}, "void"},
		{"one journaled, no delete in the journal", []func(*Bad){func(b *Bad) { b.Records = b.Records[:2] }, journals("n9", "n9")}, "fail"},
	} {
		b := badRun()
		for _, change := range tc.changes {
			change(&b)
		}
		if o := BadRefused(b); o.Result != tc.want {
			t.Errorf("%s: BadRefused = %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

func TestBadNotForwarded(t *testing.T) {
	forwards := func(command, call, sdp string) func(*Bad) {
		return func(b *Bad) { b.Backend = slices.Insert(b.Backend, 2, toBackend(command, call, sdp)) }
	}
	cut := func(b *Bad) { b.NoBackend = []string{"cut"} }
	for _, tc := range []struct {
		name    string
		changes []func(*Bad)
		want    runjson.JudgmentResult
	}{
		{"as it should", nil, "holds"},
		{"one forwarded", []func(*Bad){forwards("offer", "n3", "")}, "fail"},
		{"one forwarded, the capture cut", []func(*Bad){forwards("offer", "n3", ""), cut}, "fail"},
		{"the second call-id forwarded", []func(*Bad){forwards("offer", "again", "")}, "fail"},
		{"the reused ID forwarded", []func(*Bad){forwards("offer", "k1", "s2")}, "fail"},
		{"the reused ID forwarded, no right offer in the capture", []func(*Bad){forwards("offer", "k1", "s2"), func(b *Bad) { b.Backend = b.Backend[2:] }}, "fail"},
		{"the reused ID forwarded, no record of the replies", []func(*Bad){forwards("offer", "k1", "s2"), func(b *Bad) { b.Replies = nil }}, "fail"},
		{"the reused ID forwarded, the right offer refused", []func(*Bad){forwards("offer", "k1", "s2"),
			func(b *Bad) { b.Backend, b.Replies["offer"] = b.Backend[2:], b.Replies["8"] }}, "void"},
		{"another call forwarded", []func(*Bad){forwards("offer", "o1", "s1")}, "holds"},
		{"the capture cut", []func(*Bad){cut}, "void"},
		{"no right offer in the capture", []func(*Bad){func(b *Bad) { b.Backend = b.Backend[2:] }}, "void"},
		{"no delete in the capture", []func(*Bad){func(b *Bad) { b.Backend = b.Backend[:2] }}, "void"},
	} {
		b := badRun()
		for _, change := range tc.changes {
			change(&b)
		}
		if o := BadNotForwarded(b); o.Result != tc.want {
			t.Errorf("%s: BadNotForwarded = %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

// badDir writes the files of NG02's run b, whose gate sent RTPengine msgs.
func badDir(t *testing.T, b Bad, msgs ...string) string {
	t.Helper()
	var reqs, replies strings.Builder
	for _, n := range slices.Concat([]string{"offer"}, badOffers, []string{"reused", "delete"}) {
		r, _ := json.Marshal(map[string]any{"name": n, "entries": b.Entries[n]})
		s, _ := json.Marshal(map[string]any{"name": n, "reply": b.Replies[n]})
		_, _ = fmt.Fprintf(&reqs, "%s\n", r)
		_, _ = fmt.Fprintf(&replies, "%s\n", s)
	}
	dir := writeFiles(t, map[string]any{
		"ng02-requests.json": reqs.String(), "ngsend.jsonl": replies.String(), "ng02-unsent.txt": "\n",
		"relay-1-block.json":          `{"device": "b-1"}`,
		"endpointownerships.json":     `{"items": [{"spec": {"blocks": [{"name": "b-1", "relayBackend": {"port": 26001}}]}}]}`,
		"labcap.exit":                 "0\n",
		"capture/relay-worker-a.json": `{"Stop": {"Signaled": true, "DropsKnown": true}}`,
	})
	writeJournal(t, filepath.Join(dir, "ng.journal"), b.Records...)
	lo := netip.MustParseAddr("127.0.0.1")
	seg := capture.TCP{At: time.Unix(1, 0), Src: netip.AddrPortFrom(lo, 40000), Dst: netip.AddrPortFrom(lo, 26001), Seq: 100, SYN: true}
	segs := []capture.TCP{seg}
	seg.SYN, seg.ACK, seg.Seq = false, true, 101
	for _, m := range msgs {
		seg.Payload = []byte(m)
		segs = append(segs, seg)
		seg.Seq += uint32(len(m))
	}
	pcaptest.WriteTCP(t, filepath.Join(dir, "capture", "relay-worker-a.pcap"), segs)
	return dir
}

// The gate's messages to RTPengine: the right offer, offer 3 and the
// right call's delete.
const (
	cookie      = "bd84b48c13d892e0dfbd4010cffde4df"
	rightOffer  = cookie + "-1 d7:command5:offer7:call-id2:k13:sdp2:s1e"
	badOffer    = cookie + "-2 d7:command5:offer7:call-id2:n3e"
	rightDelete = cookie + "-3 d7:command6:delete7:call-id2:k1e"
)

func TestNG02(t *testing.T) {
	t.Parallel()
	remove := func(name string) func(string) error {
		return func(dir string) error { return os.Remove(filepath.Join(dir, name)) }
	}
	// keep leaves the first n lines of a file.
	keep := func(name string, n int) func(string) error {
		return func(dir string) error {
			b, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(dir, name), []byte(strings.Join(strings.SplitAfter(string(b), "\n")[:n], "")), 0o644)
		}
	}
	snap := func(dir string) error { // the capture's last frame
		file := filepath.Join(dir, "capture/relay-worker-a.pcap")
		b, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		return os.WriteFile(file, pcaptest.SnapLast(b), 0o600)
	}
	for _, tc := range []struct {
		name string
		msgs []string
		cut  func(dir string) error
		want string
	}{
		{"as it should", []string{rightOffer, rightDelete}, nil, "ng02-refused holds, ng02-not-forwarded holds"},
		{"one forwarded", []string{rightOffer, badOffer, rightDelete}, nil, "ng02-refused holds, ng02-not-forwarded fail"},
		{"one forwarded, labcap's exit missing", []string{rightOffer, badOffer, rightDelete}, remove("labcap.exit"), "ng02-refused holds, ng02-not-forwarded fail"},
		{"labcap's exit missing", []string{rightOffer, rightDelete}, remove("labcap.exit"), "ng02-refused holds, ng02-not-forwarded void"},
		{"no capture", nil, remove("capture/relay-worker-a.pcap"), "ng02-refused holds, ng02-not-forwarded void"},
		{"the capture ends inside a message", []string{rightOffer, rightDelete, cookie + "-4 d7:comm"}, nil, "ng02-refused holds, ng02-not-forwarded void"},
		{"one forwarded, the capture ends inside a message", []string{rightOffer, badOffer, rightDelete, cookie + "-4 d7:comm"}, nil, "ng02-refused holds, ng02-not-forwarded fail"},
		{"one forwarded after bytes of no message", []string{rightOffer, "xx", badOffer, rightDelete}, nil, "ng02-refused holds, ng02-not-forwarded fail"},
		{"one forwarded with a cookie of Kamailio's own", []string{rightOffer, "5_1" + strings.TrimPrefix(badOffer, cookie+"-2"), rightDelete}, nil, "ng02-refused holds, ng02-not-forwarded fail"},
		{"the delete with a cookie of Kamailio's own", []string{rightOffer, "5_1" + strings.TrimPrefix(rightDelete, cookie+"-3")}, nil, "ng02-refused holds, ng02-not-forwarded void"},
		{"one forwarded, a later segment cut", []string{rightOffer, badOffer, rightDelete}, snap, "ng02-refused holds, ng02-not-forwarded fail"},
		{"a segment cut", []string{rightOffer, rightDelete, rightDelete}, snap, "ng02-refused holds, ng02-not-forwarded void"},
		{"no record of ngsend", []string{rightOffer, rightDelete}, remove("ngsend.jsonl"), "ng02-refused void, ng02-not-forwarded holds"},
		{"no journal", []string{rightOffer, rightDelete}, remove("ng.journal"), "ng02-refused void, ng02-not-forwarded holds"},
		{"no word of how ngsend ended", []string{rightOffer, rightDelete}, keep("ng02-unsent.txt", 0), "ng02-refused void, ng02-not-forwarded holds"},
		{"no requests", []string{rightOffer, rightDelete}, keep("ng02-requests.json", 0), "ng02-refused void, ng02-not-forwarded void"},
		{"the right offer's request alone, one forwarded", []string{rightOffer, badOffer, rightDelete}, keep("ng02-requests.json", 1), "ng02-refused void, ng02-not-forwarded void"},
	} {
		dir := badDir(t, badRun(), tc.msgs...)
		if tc.cut != nil {
			if err := tc.cut(dir); err != nil {
				t.Fatal(err)
			}
		}
		obs, err := NG02(dir)
		if err != nil || len(obs) != 2 {
			t.Fatalf("%s: NG02() = %v, %v", tc.name, obs, err)
		}
		if got := fmt.Sprintf("%s %s, %s %s", obs[0].Kind, obs[0].Result, obs[1].Kind, obs[1].Result); got != tc.want {
			t.Errorf("%s: NG02() = %s, want %s: %v", tc.name, got, tc.want, obs)
		}
	}
}

// A run with offer 9 answered ok and offer 3 forwarded, without a file.
func TestNG02MissingFile(t *testing.T) {
	for file, want := range map[string][2]runjson.JudgmentResult{"relay-1-block.json": {"fail", "void"}, "ng02-unsent.txt": {"fail", "fail"},
		"ng02-requests.json": {"fail", "void"}} {
		b := badRun()
		b.Replies["9"] = []byte("c1 d6:result2:oke")
		dir := badDir(t, b, rightOffer, badOffer, rightDelete)
		if err := os.Remove(filepath.Join(dir, file)); err != nil {
			t.Fatal(err)
		}
		obs, err := NG02(dir)
		if err != nil || len(obs) != 2 || obs[0].Result != want[0] || obs[1].Result != want[1] {
			t.Errorf("without %s: NG02() = %v, %v, want %q", file, obs, err, want)
		}
	}
}
