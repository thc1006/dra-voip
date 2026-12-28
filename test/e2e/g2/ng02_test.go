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
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/internal/journal"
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
	return b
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
