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
	"os"
	"path/filepath"
	"slices"
	"strings"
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
		{"not sent", func(t *Through) { t.Unsent, t.Records = "no ngsend in the stage", nil }, "void"},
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

// ng03Dir writes the files of th's run.
func ng03Dir(t *testing.T, th Through) string {
	t.Helper()
	files := accessFiles(th.Access)
	for _, f := range []string{"ping-control.txt", "ping-foreign.txt", "echo.txt"} {
		delete(files, f)
	}
	files["ng03.json"] = map[string]string{"callID": th.CallID, "offerID": th.OfferID, "deleteID": th.DeleteID}
	files["ng03-unsent.txt"] = th.Unsent + "\n"
	dir := writeFiles(t, files)
	if th.Unsent == "" {
		var sent []byte
		for _, n := range []string{"offer", "delete"} {
			r, _ := json.Marshal(map[string]any{"name": n, "reply": th.Replies[n]})
			sent = append(append(sent, r...), '\n')
		}
		if err := os.WriteFile(filepath.Join(dir, "ngsend.jsonl"), sent, 0o644); err != nil {
			t.Fatal(err)
		}
		j, err := journal.Create(filepath.Join(dir, "ng.journal"), 1<<16)
		if err != nil {
			t.Fatal(err)
		}
		if err := j.Reserve(len(th.Records)); err != nil {
			t.Fatal(err)
		}
		for _, r := range th.Records {
			if err := j.Append(r); err != nil {
				t.Fatal(err)
			}
		}
		if err := j.Sync(); err != nil {
			t.Fatal(err)
		}
		_ = j.Close()
		fullSize(t, dir)
	}
	return dir
}

func TestNG03(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Through)
		want   []runjson.JudgmentResult
	}{
		{"as it should", func(*Through) {}, []runjson.JudgmentResult{"holds", "holds"}},
		{"no ngsend in the stage", func(t *Through) { t.Unsent, t.Records = "no ngsend in the stage", nil }, []runjson.JudgmentResult{"holds", "void"}},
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
	missing := func(name string) func(*testing.T, string) {
		return func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	empty := func(name string) func(*testing.T, string) {
		return func(t *testing.T, dir string) {
			if err := os.Truncate(filepath.Join(dir, name), 0); err != nil {
				t.Fatal(err)
			}
		}
	}
	offerRefused := func(t *Through) { t.Replies["offer"] = []byte("c1 d12:error-reason7:refused6:result5:errore") }
	journalRefused := func(t *Through) { t.Records[1].Result = "error" }
	for _, tc := range []struct {
		name   string
		change func(*Through)
		cut    func(*testing.T, string)
		want   []runjson.JudgmentResult
	}{
		{"the port-forward's record", func(*Through) {}, func(t *testing.T, dir string) { cutBytes(t, dir, "connect-port-forward.txt", 1) }, []runjson.JudgmentResult{"void", "holds"}},
		{"no Deployment of Kamailio", func(*Through) {}, missing("kamailio.json"), []runjson.JudgmentResult{"holds", "holds"}},
		{"no sockets, the offer refused", offerRefused, missing("kamailio-sockets.txt"), []runjson.JudgmentResult{"holds", "fail"}},
		{"no replies", func(*Through) {}, missing("ngsend.jsonl"), []runjson.JudgmentResult{"holds", "void"}},
		{"empty replies", func(*Through) {}, empty("ngsend.jsonl"), []runjson.JudgmentResult{"holds", "void"}},
		{"the delete's reply cut", func(*Through) {}, func(t *testing.T, dir string) { cutBytes(t, dir, "ngsend.jsonl", 9) }, []runjson.JudgmentResult{"holds", "void"}},
		{"the delete's reply cut, the offer refused", offerRefused, func(t *testing.T, dir string) { cutBytes(t, dir, "ngsend.jsonl", 9) }, []runjson.JudgmentResult{"holds", "fail"}},
		{"no replies, the offer refused in the journal", journalRefused, missing("ngsend.jsonl"), []runjson.JudgmentResult{"holds", "fail"}},
		{"no journal", func(*Through) {}, missing("ng.journal"), []runjson.JudgmentResult{"holds", "void"}},
		{"empty journal", func(*Through) {}, empty("ng.journal"), []runjson.JudgmentResult{"holds", "void"}},
		{"journal cut before the offer", func(*Through) {}, func(t *testing.T, dir string) { cutBytes(t, dir, "ng.journal", journal.Size-16) }, []runjson.JudgmentResult{"holds", "void"}},
		{"journal cut after the delete's reply", func(*Through) {}, func(t *testing.T, dir string) { cutBytes(t, dir, "ng.journal", journal.Size-1<<10) }, []runjson.JudgmentResult{"holds", "holds"}},
		{"no journal, the offer refused", offerRefused, missing("ng.journal"), []runjson.JudgmentResult{"holds", "fail"}},
		{"journal torn at the delete's reply", func(*Through) {}, tearLastRecord, []runjson.JudgmentResult{"holds", "void"}},
		{"journal torn at the delete", func(t *Through) { t.Records = t.Records[:3] }, tearLastRecord, []runjson.JudgmentResult{"holds", "void"}},
		{"journal torn after the delete's reply", func(t *Through) {
			t.Records = append(t.Records, journal.Record{Seq: 5, Kind: journal.Request, ID: "r9", CallID: "k9"})
		}, tearLastRecord, []runjson.JudgmentResult{"holds", "holds"}},
		{"journal torn, the offer refused in it", journalRefused, tearLastRecord, []runjson.JudgmentResult{"holds", "fail"}},
	} {
		th := throughRun()
		tc.change(&th)
		dir := ng03Dir(t, th)
		tc.cut(t, dir)
		obs, err := NG03(dir)
		if err != nil {
			t.Fatalf("%s: NG03() = %v", tc.name, err)
		}
		var got []runjson.JudgmentResult
		for _, o := range obs {
			got = append(got, o.Result)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: NG03() = %v %v, want %v", tc.name, got, obs, tc.want)
		}
		if strings.Contains(fmt.Sprint(obs), dir) {
			t.Errorf("%s: the reasons name the directory: %v", tc.name, obs)
		}
	}
}
