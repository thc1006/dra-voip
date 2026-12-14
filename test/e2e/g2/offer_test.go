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
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/journal"
)

func TestOffered(t *testing.T) {
	const epoch = "0123456789abcdef0123456789abcdef"
	offer := journal.Record{Kind: journal.Request, ID: "r1", CallID: "c1", FromTag: "f"}
	reply := journal.Record{Kind: journal.Reply, ID: "r1", CallID: "c1", FromTag: "f", Result: "ok"}
	seal := journal.Record{Kind: journal.Seal, ID: epoch}
	other := journal.Record{Kind: journal.Request, ID: "r0", CallID: "c0", FromTag: "f"}
	reinvite := offer
	reinvite.ToTag = "t"
	failed := reply
	failed.Result = "error"
	unknown := offer
	unknown.Kind = journal.Unknown
	answered := reply
	answered.ID = "r2"
	notSent := journal.Record{Kind: journal.NotSent, ID: "r5", CallID: "c1", FromTag: "f"}
	for _, tc := range []struct {
		name    string
		records []journal.Record
		want    string // in the error; "" for none
	}{
		{"offered", []journal.Record{other, offer, reply, seal}, ""},
		{"a delete not sent first", []journal.Record{notSent, offer, reply, seal}, ""},
		{"not sealed", []journal.Record{offer, reply}, "does not end with the seal"},
		{"other epoch", []journal.Record{offer, reply, {Kind: journal.Seal, ID: "f" + epoch[1:]}}, "does not end with the seal"},
		{"no request", []journal.Record{other, seal}, "no request of call c1"},
		{"to-tag", []journal.Record{reinvite, reply, seal}, `has to-tag "t"`},
		{"error", []journal.Record{offer, failed, seal}, `with "error"`},
		{"late", []journal.Record{offer, unknown, reply, seal}, "after the gate's deadline"},
		{"no reply", []journal.Record{offer, other, seal}, "no reply to the offer"},
		{"reply of another request", []journal.Record{offer, answered, seal}, "no reply to the offer"},
	} {
		err := Offered(tc.records, epoch, "c1")
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}
