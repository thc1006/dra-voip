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
		{"stale keys answered ok", func(k *Keys) { k.Replies["stale"] = []byte("c1 d6:result2:oke") }, "fail"},
		{"no reply to the repeated key", func(k *Keys) { k.Replies["repeated"] = nil }, "void"},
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
	j, err := journal.Create(filepath.Join(dir, "ng.journal"), 1<<16)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Reserve(1); err != nil {
		t.Fatal(err)
	}
	if err := j.Append(journal.Record{Kind: journal.Request, ID: "r0", CallID: call}); err != nil {
		t.Fatal(err)
	}
	if err := j.Sync(); err != nil {
		t.Fatal(err)
	}
	_ = j.Close()
	fullSize(t, dir)
	return dir
}

// fullSize makes ng.journal in dir as long as a gate's.
func fullSize(t *testing.T, dir string) {
	t.Helper()
	if err := os.Truncate(filepath.Join(dir, "ng.journal"), journal.Size); err != nil {
		t.Fatal(err)
	}
}

// cutBytes removes the last n bytes of the file name in dir.
func cutBytes(t *testing.T, dir, name string, n int) {
	t.Helper()
	f := filepath.Join(dir, name)
	fi, err := os.Stat(f)
	if err == nil {
		err = os.Truncate(f, fi.Size()-int64(n))
	}
	if err != nil {
		t.Fatal(err)
	}
}

// tearLastRecord zeroes the end of the last record of ng.journal in dir.
func tearLastRecord(t *testing.T, dir string) {
	t.Helper()
	f := filepath.Join(dir, "ng.journal")
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	end := int64(len(bytes.TrimRight(b, "\x00"))) - 4
	if err := errors.Join(os.Truncate(f, end), os.Truncate(f, journal.Size)); err != nil {
		t.Fatal(err)
	}
}

// The keys variant without its replies or journal, or with them cut.
func TestM18KeysCut(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		cut        int // bytes, or -1 for the whole file
		answered   bool
		call       string
		want       string
	}{
		{"no replies", "ngsend.jsonl", -1, false, "other", "void"},
		{"no replies, the stale offer journaled", "ngsend.jsonl", -1, false, "keys-stale", "fail"},
		{"the last reply cut", "ngsend.jsonl", 9, false, "other", "void"},
		{"the last reply cut, the missing key answered ok", "ngsend.jsonl", 9, true, "other", "fail"},
		{"no journal", "ng.journal", -1, false, "other", "void"},
		{"no journal, the missing key answered ok", "ng.journal", -1, true, "other", "fail"},
		{"empty journal", "ng.journal", journal.Size, false, "other", "void"},
		{"journal cut before the stale offer", "ng.journal", journal.Size - 16, false, "keys-stale", "void"},
		{"journal cut after the stale offer", "ng.journal", journal.Size - 1<<10, false, "keys-stale", "fail"},
	} {
		k := keysRun()
		if tc.answered {
			k.Replies["missing"] = []byte("c1 d6:result2:oke")
		}
		dir := keysDir(t, k, "", tc.call)
		if tc.cut >= 0 {
			cutBytes(t, dir, tc.file, tc.cut)
		} else if err := os.Remove(filepath.Join(dir, tc.file)); err != nil {
			t.Fatal(err)
		}
		obs, err := M18(dir)
		if err != nil {
			t.Fatalf("%s: M18() = %v", tc.name, err)
		}
		if o := obs[len(obs)-1]; o.Kind != "m18-keys" || string(o.Result) != tc.want {
			t.Errorf("%s: got %s %s %v, want m18-keys %s", tc.name, o.Kind, o.Result, o.Reasons, tc.want)
		}
	}
}

func TestM18Keys(t *testing.T) {
	for _, tc := range []struct {
		name, unsent, call string
		want               string
	}{
		{"as it should", "", "other", "m18-keys holds"},
		{"the journal holds the stale offer", "", "keys-stale", "m18-keys fail"},
		{"not sent, no ngsend records", "no ngsend in the stage", "other", "m18-keys void"},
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
