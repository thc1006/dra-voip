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
	for _, tc := range []struct {
		name    string
		records []journal.Record
		want    string // in the error; "" for none
	}{
		{name: "offered", records: []journal.Record{other, offer, reply, seal}},
		{name: "not sealed", records: []journal.Record{offer, reply}, want: "does not end with the seal"},
		{name: "empty", want: "does not end with the seal"},
		{name: "terminated", records: []journal.Record{offer, reply, {Kind: journal.Terminated, ID: epoch}}, want: "does not end with the seal"},
		{name: "other epoch", records: []journal.Record{offer, reply, {Kind: journal.Seal, ID: "f" + epoch[1:]}}, want: "does not end with the seal"},
		{name: "no request", records: []journal.Record{other, seal}, want: "no request of call c1"},
		{name: "to-tag", records: []journal.Record{reinvite, reply, seal}, want: `has to-tag "t"`},
		{name: "error", records: []journal.Record{offer, failed, seal}, want: `with "error"`},
		{name: "late", records: []journal.Record{offer, unknown, reply, seal}, want: "after the gate's deadline"},
		{name: "no reply", records: []journal.Record{offer, other, seal}, want: "no reply to the offer"},
		{name: "reply of another request", records: []journal.Record{offer, answered, seal}, want: "no reply to the offer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Offered(tc.records, epoch, "c1")
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Offered() = %v, want %q", err, tc.want)
			}
		})
	}
	if err := Offered([]journal.Record{offer, reply, seal}, "", "c1"); err == nil || !strings.Contains(err.Error(), "no epoch") {
		t.Errorf("Offered() without an epoch = %v, want an error", err)
	}
	if err := OfferedUnsealed([]journal.Record{offer, reply}, "c1"); err != nil {
		t.Errorf("OfferedUnsealed() of a journal not sealed = %v, want nil", err)
	}
	if err := OfferedUnsealed([]journal.Record{offer, failed}, "c1"); err == nil || !strings.Contains(err.Error(), `with "error"`) {
		t.Errorf("OfferedUnsealed() of a failed offer = %v, want %q", err, `with "error"`)
	}
}
