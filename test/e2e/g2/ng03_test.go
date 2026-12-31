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
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// throughRun returns an NG03 run that holds: the offer and the delete
// of call k1 answered ok to the sender and journaled with ok replies,
// and backend-relay counted them.
func throughRun() Through {
	a := accessRun()
	ts := a.Tables["worker-a"]
	for i := range ts {
		ts[i].Counters = maps.Clone(ts[i].Counters)
	}
	ts[installed].Counters["backend-relay"] = NftCounter{Handle: 10}
	ts[tested].Counters["backend-relay"] = NftCounter{Handle: 10, Packets: 6}
	a.Tables["worker-a"] = ts
	return Through{Access: a, CallID: "k1", OfferID: "r1", DeleteID: "r2",
		Replies: map[string][]byte{"offer": []byte("c1 d6:result2:oke"), "delete": []byte("c2 d6:result2:oke")}, Records: []journal.Record{
			{Seq: 1, Kind: journal.Request, ID: "r1", CallID: "k1"}, {Seq: 2, Kind: journal.Reply, ID: "r1", CallID: "k1", Result: "ok"},
			{Seq: 3, Kind: journal.Request, ID: "r2", CallID: "k1"}, {Seq: 4, Kind: journal.Reply, ID: "r2", CallID: "k1", Result: "ok"}}}
}

func TestThroughGate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Through)
		want   runjson.JudgmentResult
	}{
		{"as it should", func(*Through) {}, "holds"},
		{"not sent", func(t *Through) { t.Unsent, t.Replies, t.Records = "no ngsend in the stage", nil, nil }, "void"},
		{"not sent, no packet counted", func(t *Through) {
			t.Unsent, t.Replies, t.Records = "no ngsend in the stage", nil, nil
			t.Tables["worker-a"][tested].Counters["backend-relay"] = NftCounter{Handle: 10}
		}, "void"},
		{"ended after a refused offer", func(t *Through) {
			t.Unsent, t.Replies = "ngsend exited 1", map[string][]byte{"offer": []byte("c1 d12:error-reason7:refused6:result5:errore")}
		}, "fail"},
		{"ended after an offer that was not journaled", func(t *Through) {
			t.Unsent, t.Records = "ngsend exited 1", nil
			delete(t.Replies, "delete")
		}, "fail"},
		{"ended after the offer", func(t *Through) {
			t.Unsent, t.Records, t.Last = "ngsend exited 1", t.Records[:2], "delete"
			t.Replies["delete"] = nil
		}, "void"},
		{"no reply to the offer, ended at the delete", func(t *Through) {
			t.Unsent, t.Records, t.Last = "ngsend exited 1", t.Records[:1], "delete"
			t.Replies = map[string][]byte{"offer": nil, "delete": nil}
		}, "fail"},
		{"ended at the offer, journaled as refused", func(t *Through) {
			t.Unsent, t.Records, t.Last = "ngsend exited 1", t.Records[:2], "offer"
			t.Records[1].Result = "error"
			t.Replies = map[string][]byte{"offer": nil}
		}, "fail"},
		{"ended at the offer, not journaled", func(t *Through) {
			t.Unsent, t.Records, t.Last = "ngsend exited 1", nil, "offer"
			t.Replies = map[string][]byte{"offer": nil}
		}, "void"},
		{"no journal", func(t *Through) { t.Records = nil }, "fail"},
		{"no reply to the delete", func(t *Through) { t.Replies["delete"] = nil }, "fail"},
		{"the offer refused", func(t *Through) { t.Replies["offer"] = []byte("c1 d12:error-reason7:refused6:result5:errore") }, "fail"},
		{"an ok reply cut short", func(t *Through) { t.Replies["offer"] = []byte("c1 d6:result2:ok") }, "fail"},
		{"delete not journaled", func(t *Through) { t.Records = t.Records[:2] }, "fail"},
		{"delete refused", func(t *Through) { t.Records[3].Result = "error" }, "fail"},
		{"reply of another request", func(t *Through) { t.Records[1].ID = "r9" }, "fail"},
		{"offer of another call", func(t *Through) { t.Records[0].CallID = "k9" }, "fail"},
		{"backend-relay still", func(t *Through) {
			ts := t.Tables["worker-a"]
			ts[tested].Counters["backend-relay"] = NftCounter{Handle: 10}
			t.Tables["worker-a"] = ts
		}, "fail"},
		{"backend-relay still, no rules after the requests", func(t *Through) { rulesLost(&t.Access) }, "void"},
		{"delete refused, no rules after the requests", func(t *Through) { rulesLost(&t.Access); t.Records[3].Result = "error" }, "fail"},
	} {
		th := throughRun()
		tc.change(&th)
		if o := ThroughGate(th); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

// ng03Dir writes the files of th's run, with the delete's record in
// ngsend.jsonl or the journal cut if th says so.
func ng03Dir(t *testing.T, th Through) string {
	t.Helper()
	files := accessFiles(th.Access)
	for _, f := range []string{"ping-control.txt", "ping-foreign.txt", "echo.txt"} {
		delete(files, f)
	}
	files["ng03.json"] = map[string]string{"callID": th.CallID, "offerID": th.OfferID, "deleteID": th.DeleteID}
	files["ng03-unsent.txt"] = th.Unsent + "\n"
	dir := writeFiles(t, files)
	if th.Unsent == "no ngsend in the stage" {
		return dir
	}
	var sent []byte
	for _, n := range []string{"offer", "delete"} {
		r, _ := json.Marshal(map[string]any{"name": n, "reply": th.Replies[n]})
		sent = append(append(sent, r...), '\n')
	}
	if th.Last == "cut" {
		sent = sent[:len(sent)-10]
	}
	if err := os.WriteFile(filepath.Join(dir, "ngsend.jsonl"), sent, 0o644); err != nil {
		t.Fatal(err)
	}
	writeJournal(t, filepath.Join(dir, "ng.journal"), th.Records...)
	if th.NoJournal != "" {
		if err := os.Truncate(filepath.Join(dir, "ng.journal"), 16); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestNG03(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*Through)
		want   []runjson.JudgmentResult
	}{
		{"as it should", func(*Through) {}, []runjson.JudgmentResult{"holds", "holds"}},
		{"no ngsend in the stage", func(t *Through) { t.Unsent, t.Records = "no ngsend in the stage", nil }, []runjson.JudgmentResult{"holds", "void"}},
		{"ended after a refused offer", func(t *Through) {
			t.Unsent, t.Replies["offer"], t.Replies["delete"] = "ngsend exited 1", []byte("c1 d6:result5:errore"), nil
		}, []runjson.JudgmentResult{"holds", "fail"}},
		{"ended at the delete after an offer in vain", func(t *Through) {
			t.Unsent, t.Records = "ngsend exited 1", nil
			t.Replies = map[string][]byte{"offer": nil, "delete": nil}
		}, []runjson.JudgmentResult{"holds", "fail"}},
		{"ended in the delete's record after an offer in vain", func(t *Through) {
			t.Unsent, t.Records, t.Last = "ngsend exited 1", nil, "cut"
			t.Replies["offer"] = nil
		}, []runjson.JudgmentResult{"holds", "fail"}},
		{"the delete's record cut", func(t *Through) { t.Last = "cut" }, []runjson.JudgmentResult{"holds", "void"}},
		{"the delete's record cut after a refused offer", func(t *Through) {
			t.Last, t.Replies["offer"] = "cut", []byte("c1 d6:result5:errore")
		}, []runjson.JudgmentResult{"holds", "fail"}},
		{"journal cut", func(t *Through) { t.NoJournal = "cut" }, []runjson.JudgmentResult{"holds", "void"}},
		{"delete refused", func(t *Through) { t.Records[3].Result = "error" }, []runjson.JudgmentResult{"holds", "fail"}},
		{"no reply to the sender's offer", func(t *Through) { t.Replies["offer"] = nil }, []runjson.JudgmentResult{"holds", "fail"}},
		{"the offer's reply journaled first", func(t *Through) { t.Records[0], t.Records[1] = t.Records[1], t.Records[0] }, []runjson.JudgmentResult{"holds", "fail"}},
		{"the delete journaled as a reply", func(t *Through) { t.Records[2].Kind, t.Records[2].Result = journal.Reply, "ok" }, []runjson.JudgmentResult{"holds", "fail"}},
		{"one packet to the backend", func(t *Through) {
			t.Tables["worker-a"][tested].Counters["backend-relay"] = NftCounter{Handle: 10, Packets: 1}
		}, []runjson.JudgmentResult{"holds", "holds"}},
		{"connected as nobody", func(t *Through) { t.Connects["nobody"] = "connected c1 d6:result4:ponge" }, []runjson.JudgmentResult{"fail", "holds"}},
		{"connected as nobody, no rules after the requests", func(t *Through) {
			rulesLost(&t.Access)
			t.Connects["nobody"] = "connected c1 d6:result4:ponge"
		}, []runjson.JudgmentResult{"void", "void"}},
	} {
		th := throughRun()
		tc.change(&th)
		obs, err := NG03(ng03Dir(t, th))
		if err != nil {
			t.Fatalf("%s: NG03() = %v", tc.name, err)
		}
		var got []runjson.JudgmentResult
		for _, o := range obs {
			got = append(got, o.Result)
		}
		if !slices.Equal(got, tc.want) || obs[0].Kind != "ng03-direct-blocked" {
			t.Errorf("%s: NG03() = %v %v, want %v", tc.name, got, obs, tc.want)
		}
	}
}

// NG03 without one of its files, or with it cut: what is left still
// fails the run when it shows a violation, and is else no reason to.
func TestNG03CutFile(t *testing.T) {
	missing := func(p string, _ int64) error { return os.Remove(p) }
	empty := func(p string, _ int64) error { return os.Truncate(p, 0) }
	offerOnly := func(p string, _ int64) error {
		b, err := os.ReadFile(p)
		return errors.Join(err, os.Truncate(p, int64(bytes.IndexByte(b, '\n')+1)))
	}
	short := func(p string, size int64) error { return os.Truncate(p, size-1) }
	offerRefused := func(t *Through) { t.Replies["offer"] = []byte("c1 d6:result5:errore") }
	journalRefused := func(t *Through) { t.Records[1].Result = "error" }
	for _, tc := range []struct {
		name, file string
		change     func(*Through)
		cut        func(path string, size int64) error
		want       []runjson.JudgmentResult
	}{
		{"cut", "connect-port-forward.txt", func(*Through) {}, short, []runjson.JudgmentResult{"void", "holds"}},
		{"missing", "kamailio.json", func(*Through) {}, missing, []runjson.JudgmentResult{"holds", "holds"}},
		{"missing, the offer refused", "kamailio-sockets.txt", offerRefused, missing, []runjson.JudgmentResult{"holds", "fail"}},
		{"missing", "ngsend.jsonl", func(*Through) {}, missing, []runjson.JudgmentResult{"holds", "void"}},
		{"missing, the offer refused in the journal", "ngsend.jsonl", journalRefused, missing, []runjson.JudgmentResult{"holds", "fail"}},
		{"empty", "ngsend.jsonl", func(*Through) {}, empty, []runjson.JudgmentResult{"holds", "void"}},
		{"without the delete", "ngsend.jsonl", func(*Through) {}, offerOnly, []runjson.JudgmentResult{"holds", "void"}},
		{"without the delete, the offer refused", "ngsend.jsonl", offerRefused, offerOnly, []runjson.JudgmentResult{"holds", "fail"}},
		{"cut after its records, the offer refused in it", "ng.journal", journalRefused, short, []runjson.JudgmentResult{"holds", "fail"}},
	} {
		th := throughRun()
		tc.change(&th)
		dir := ng03Dir(t, th)
		f := filepath.Join(dir, tc.file)
		fi, err := os.Stat(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := tc.cut(f, fi.Size()); err != nil {
			t.Fatal(err)
		}
		obs, err := NG03(dir)
		if err != nil {
			t.Fatalf("%s %s: NG03() = %v", tc.file, tc.name, err)
		}
		var got []runjson.JudgmentResult
		for _, o := range obs {
			got = append(got, o.Result)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s %s: NG03() = %v %v, want %v", tc.file, tc.name, got, obs, tc.want)
		}
	}
}
