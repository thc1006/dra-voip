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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// keysRun returns a keys run that holds: each offer was refused for its
// broken key, and the journal holds only another call.
func keysRun() Keys {
	k := Keys{Entries: map[string][][2]any{}, Replies: map[string][]byte{},
		Records: []journal.Record{{Seq: 1, Kind: journal.Request, ID: "r0", CallID: "other"}}}
	for n, dra := range map[string][][2]any{
		"missing":  {{"dra-proto", "2"}, {"dra-claim-uid", "uid-1"}, {"dra-relay-epoch", "e1"}},
		"repeated": {{"dra-proto", "2"}, {"dra-claim-uid", "uid-1"}, {"dra-relay-epoch", "e1"}, {"dra-request-id", "k1"}, {"dra-request-id", "k2"}},
		"proto":    {{"dra-proto", "3"}, {"dra-claim-uid", "uid-1"}, {"dra-relay-epoch", "e1"}, {"dra-request-id", "k3"}},
		"forged":   {{"dra-proto", "2"}, {"dra-claim-uid", "u-forged"}, {"dra-relay-epoch", "e1"}, {"dra-request-id", "k4"}},
		"stale":    {{"dra-proto", "2"}, {"dra-claim-uid", "uid-s"}, {"dra-relay-epoch", "es"}, {"dra-request-id", "k5"}},
	} {
		k.Entries[n] = append([][2]any{{"command", "offer"}, {"call-id", "keys-" + n}}, dra...)
	}
	k.Replies["missing"] = errorReply("no dra-request-id")
	k.Replies["repeated"] = errorReply(`key "dra-request-id" repeated`)
	k.Replies["proto"] = errorReply("dra-proto 3 not supported")
	k.Replies["forged"] = errorReply("claim u-forged, epoch e1 not this gate's")
	k.Replies["stale"] = errorReply("claim uid-s, epoch es not this gate's")
	return k
}

// errorReply is the gate's NG reply that refuses a request for reason.
func errorReply(reason string) []byte {
	return fmt.Appendf(nil, "c1 d12:error-reason%d:%s6:result5:errore", len(reason), reason)
}

func TestKeysRefused(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Keys)
		want   runjson.JudgmentResult
	}{
		{"as it should", func(*Keys) {}, "holds"},
		{"not sent", func(k *Keys) { k.Unsent = "no ngsend in the stage" }, "void"},
		{"ended after it journaled the forged offer", func(k *Keys) {
			k.Unsent, k.Replies = "ngsend exited 1", nil
			k.Records = append(k.Records, journal.Record{Seq: 2, Kind: journal.Request, ID: "k4", CallID: "keys-forged"})
		}, "fail"},
		{"ended after the forged offer got ok", func(k *Keys) {
			k.Unsent, k.Replies["forged"], k.Replies["stale"] = "ngsend exited 1", []byte("c1 d6:result2:oke"), nil
		}, "fail"},
		{"ended in the last offer", func(k *Keys) { k.Unsent, k.Replies["stale"], k.Last = "ngsend exited 1", nil, "stale" }, "void"},
		{"ended before the last offer", func(k *Keys) { k.Unsent, k.Last = "ngsend exited 1", "forged"; delete(k.Replies, "stale") }, "void"},
		{"ended after the forged offer got no reply", func(k *Keys) {
			k.Unsent, k.Replies["forged"], k.Last = "ngsend exited 1", nil, "stale"
		}, "fail"},
		{"stale keys answered ok", func(k *Keys) { k.Replies["stale"] = []byte("c1 d6:result2:oke") }, "fail"},
		{"no reply to the repeated key", func(k *Keys) { k.Replies["repeated"] = nil }, "fail"},
		{"no reply to the last offer", func(k *Keys) { k.Replies["stale"], k.Last = nil, "stale" }, "fail"},
		{"no record of the proto offer", func(k *Keys) { delete(k.Replies, "proto") }, "void"},
		{"no reply to a journaled offer", func(k *Keys) {
			k.Replies["forged"] = nil
			k.Records = append(k.Records, journal.Record{Seq: 2, Kind: journal.Request, ID: "k4", CallID: "keys-forged"})
		}, "fail"},
		{"missing refused for its claim", func(k *Keys) { k.Replies["missing"] = errorReply("claim uid-1, epoch e1 not this gate's") }, "fail"},
		{"proto refused for a missing request ID", func(k *Keys) { k.Replies["proto"] = errorReply("no dra-request-id") }, "fail"},
		{"stale refused with the forged claim", func(k *Keys) { k.Replies["stale"] = errorReply("claim u-forged, epoch e1 not this gate's") }, "fail"},
		{"repeated refused for another key", func(k *Keys) { k.Replies["repeated"] = errorReply(`key "call-id" repeated`) }, "fail"},
		{"an error without its reason", func(k *Keys) { k.Replies["forged"] = []byte("c1 d6:result5:errore") }, "fail"},
		{"the reason in an ok reply", func(k *Keys) {
			k.Replies["missing"] = []byte("c1 d12:error-reason17:no dra-request-id6:result2:oke")
		}, "fail"},
		{"forged offer journaled", func(k *Keys) {
			k.Records = append(k.Records, journal.Record{Seq: 2, Kind: journal.Request, ID: "k4", CallID: "keys-forged"})
		}, "fail"},
	} {
		k := keysRun()
		tc.change(&k)
		if o := KeysRefused(k); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

// keysDir writes the files of a keys run of k, its journal holding a
// request of call, with ngsend's records unless the offers were unsent.
func keysDir(t *testing.T, k Keys, unsent, call string) string {
	t.Helper()
	files := accessFiles(accessRun())
	for _, f := range []string{"ping-control.txt", "ping-foreign.txt", "echo.txt", "connect-root.txt", "connect-nobody.txt", "connect-port-forward.txt"} {
		delete(files, f)
	}
	var reqs, sent strings.Builder
	for _, n := range keyOffers {
		r, _ := json.Marshal(map[string]any{"name": n, "entries": k.Entries[n]})
		s, _ := json.Marshal(map[string]any{"name": n, "reply": k.Replies[n]})
		reqs.Write(append(r, '\n'))
		sent.Write(append(s, '\n'))
	}
	files["keys-requests.json"], files["keys-unsent.txt"] = reqs.String(), unsent+"\n"
	if unsent == "" {
		files["ngsend.jsonl"] = sent.String()
	}
	dir := variantDir(t, "keys", files)
	writeJournal(t, filepath.Join(dir, "ng.journal"), journal.Record{Kind: journal.Request, ID: "r0", CallID: call})
	return dir
}

func TestM18Keys(t *testing.T) {
	for _, tc := range []struct {
		name, unsent, call string
		want               string
	}{
		{"as it should", "", "other", "m18-keys holds"},
		{"the journal holds the stale offer", "", "keys-stale", "m18-keys fail"},
		{"not sent, no ngsend records", "no ngsend in the stage", "other", "m18-keys void"},
		{"not all sent, the journal holds the forged offer", "ngsend exited 1", "keys-forged", "m18-keys fail"},
	} {
		obs, err := M18(keysDir(t, keysRun(), tc.unsent, tc.call))
		if err != nil {
			t.Fatalf("%s: M18() = %v", tc.name, err)
		}
		var got []string
		for _, o := range obs {
			got = append(got, o.Kind+" "+string(o.Result))
		}
		if want := []string{"m18-setup holds", tc.want}; !slices.Equal(got, want) {
			t.Errorf("%s: M18() = %v %v, want %v", tc.name, got, obs, want)
		}
	}
}

// ngsend ended early: its records end inside the last offer's or right
// after it, or there are none.
func TestM18KeysEndedEarly(t *testing.T) {
	ok, unanswered := keysRun(), keysRun()
	ok.Replies["forged"], unanswered.Replies["stale"] = []byte("c1 d6:result2:oke"), nil
	for _, tc := range []struct {
		name string
		k    Keys
		cut  func(path string, size int64) error
		want runjson.JudgmentResult
		sent bool // ngsend did not say it failed
	}{
		{"after the forged offer got ok", ok, func(p string, n int64) error { return os.Truncate(p, n-10) }, "fail", false},
		{"cut after the forged offer got ok", ok, func(p string, n int64) error { return os.Truncate(p, n-10) }, "fail", true},
		{"after four refusals", keysRun(), func(p string, n int64) error { return os.Truncate(p, n-10) }, "void", false},
		{"in the last offer", unanswered, func(string, int64) error { return nil }, "void", false},
		{"with no records", ok, func(p string, _ int64) error { return os.Remove(p) }, "void", false},
		{"its records missing", ok, func(p string, _ int64) error { return os.Remove(p) }, "void", true},
		{"its records empty", ok, func(p string, _ int64) error { return os.Truncate(p, 0) }, "void", true},
	} {
		dir := keysDir(t, tc.k, "", "other")
		sent := filepath.Join(dir, "ngsend.jsonl")
		fi, err := os.Stat(sent)
		if err != nil {
			t.Fatal(err)
		}
		unsent := "ngsend exited 1\n"
		if tc.sent {
			unsent = "\n"
		}
		if err := errors.Join(tc.cut(sent, fi.Size()), os.WriteFile(filepath.Join(dir, "keys-unsent.txt"), []byte(unsent), 0o644)); err != nil {
			t.Fatal(err)
		}
		if obs, err := M18(dir); err != nil || len(obs) != 2 || obs[1].Result != tc.want {
			t.Errorf("%s: M18() = %v, %v; want m18-keys %s", tc.name, obs, err, tc.want)
		}
	}
}

// Without keys-unsent.txt m18-keys is void, unless the gate took an offer.
func TestM18KeysNoUnsent(t *testing.T) {
	got := keysRun()
	got.Replies["forged"] = []byte("c1 d6:result2:oke")
	for want, k := range map[runjson.JudgmentResult]Keys{"void": keysRun(), "fail": got} {
		dir := keysDir(t, k, "", "other")
		if err := os.Remove(filepath.Join(dir, "keys-unsent.txt")); err != nil {
			t.Fatal(err)
		}
		if obs, err := M18(dir); err != nil || len(obs) != 2 || obs[1].Result != want {
			t.Errorf("M18() = %v, %v; want m18-keys %s", obs, err, want)
		}
	}
}

// A run whose requests or unsent file is cut is void, unless an offer was
// answered ok.
func TestM18KeysCutFile(t *testing.T) {
	got := keysRun()
	got.Replies["forged"] = []byte("c1 d6:result2:oke")
	empty := func(p string) error { return os.Truncate(p, 0) }
	for _, tc := range []struct {
		name, file string
		cut        func(path string) error
	}{
		{"no requests", "keys-requests.json", os.Remove},
		{"empty requests", "keys-requests.json", empty},
		{"requests cut inside the first", "keys-requests.json", func(p string) error { return os.Truncate(p, 20) }},
		{"empty unsent", "keys-unsent.txt", empty},
	} {
		for want, k := range map[runjson.JudgmentResult]Keys{"void": keysRun(), "fail": got} {
			dir := keysDir(t, k, "", "other")
			if err := tc.cut(filepath.Join(dir, tc.file)); err != nil {
				t.Fatal(err)
			}
			if obs, err := M18(dir); err != nil || len(obs) != 2 || obs[1].Result != want {
				t.Errorf("%s: M18() = %v, %v; want m18-keys %s", tc.name, obs, err, want)
			}
		}
	}
}

func TestM18KeysCutJournal(t *testing.T) {
	for name, cut := range journalCuts {
		dir := keysDir(t, keysRun(), "", "other")
		if err := cut(filepath.Join(dir, "ng.journal")); err != nil {
			t.Fatal(err)
		}
		if obs, err := M18(dir); err != nil || len(obs) != 2 || obs[1].Result != "void" {
			t.Errorf("%s: M18() = %v, %v; want m18-keys void", name, obs, err)
		}
	}
}
