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

package m04

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/journal"
)

// An offer that RTPengine refused fails the check, and one that it did not
// answer in time voids it, as Kamailio then tries another relay.
func TestTookOffers(t *testing.T) {
	record := func(k journal.Kind, id, result string) journal.Record {
		return journal.Record{Kind: k, ID: id, CallID: "c" + id, Result: result}
	}
	first := []journal.Record{record(journal.Request, "1", "offer"), record(journal.Reply, "1", "ok")}
	for _, tc := range []struct {
		name string
		more []journal.Record
		fail bool
		want string // "" for no error
	}{
		{name: "one offer, taken"},
		{name: "a second, refused", more: []journal.Record{record(journal.Request, "2", "offer"), record(journal.Reply, "2", "error")},
			fail: true, want: `answered the offer of call c2 with "error"`},
		{name: "a second, answered late", more: []journal.Record{record(journal.Request, "2", "offer"), record(journal.Unknown, "2", ""), record(journal.Reply, "2", "ok")},
			want: "did not answer the offer of call c2 in time"},
		{name: "a second, answered late with an error", more: []journal.Record{record(journal.Request, "2", "offer"), record(journal.Unknown, "2", ""),
			record(journal.Reply, "2", "error")}, fail: true, want: `answered the offer of call c2 with "error"`},
		{name: "a delete refused", more: []journal.Record{record(journal.Request, "2", "delete"), record(journal.Reply, "2", "error")}},
	} {
		dir := t.TempDir()
		if err := os.CopyFS(dir, os.DirFS("testdata/run")); err != nil {
			t.Fatal(err)
		}
		err := tookOffers(dir, append(first[:2:2], tc.more...))
		if (err == nil) != (tc.want == "") || err != nil && errors.Is(err, ErrVoid) == tc.fail || !strings.Contains(fmt.Sprint(err), tc.want) {
			t.Errorf("%s: %v; want %q, a failure %t", tc.name, err, tc.want, tc.fail)
		}
	}
}
