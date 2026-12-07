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

package reconcile

import (
	"errors"
	"reflect"
	"testing"

	"github.com/thc1006/dra-voip/internal/ids"
)

func TestBeginWritesIntent(t *testing.T) {
	l := &fakeLedger{rec: fakeRecord{local: 5, acked: 5}}
	r := New(Config{Ledger: l})
	body := Body{Block: "b-10-77-0-10-20000-20255", ToState: "Prepared", ClaimUID: "0d8a5f4e-1b2c-4d3e-8f9a-0b1c2d3e4f5a"}
	in, err := r.begin(AddBlock, body, GrantFiles{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.begin(AuthorizeStart, body, GrantFiles{}); err == nil {
		t.Fatal("a second intent while one is open")
	}
	rec := l.record()
	if in.TxnID == (ids.TxnID{}) || in.TargetGen != 6 || in.State != Written || in.Kind != AddBlock || in.Init || in.Body != body {
		t.Errorf("intent %+v", in)
	}
	if rec.local != 6 || rec.acked != 5 || len(rec.intents) != 1 || !reflect.DeepEqual(rec.intents[0], in) {
		t.Errorf("record %+v, want intent %+v", rec, in)
	}
	l = &fakeLedger{}
	if in, err := New(Config{Ledger: l}).begin(Init6, Body{}, GrantFiles{}); err != nil || !in.Init || in.TargetGen != 1 {
		t.Errorf("init6: intent %+v, %v", in, err)
	}
}

func TestBeginRefuses(t *testing.T) {
	open := Intent{TxnID: ids.TxnID{9}, Kind: AddBlock, TargetGen: 6}
	for _, c := range []struct {
		name string
		rec  fakeRecord
	}{
		{"tightening not synced", fakeRecord{local: 6, acked: 5}},
		{"open intent", fakeRecord{local: 6, acked: 6, intents: []Intent{open}}},
	} {
		l := &fakeLedger{rec: c.rec}
		_, err := New(Config{Ledger: l}).begin(AddBlock, Body{Block: "b"}, GrantFiles{})
		if !errors.Is(err, ErrRetry) {
			t.Errorf("%s: %v, want ErrRetry", c.name, err)
		}
		if rec := l.record(); rec.local != c.rec.local || len(rec.intents) != len(c.rec.intents) {
			t.Errorf("%s: record changed to %+v", c.name, rec)
		}
	}
	// An abandoned intent no longer stands in the way.
	open.Abandoned = true
	l := &fakeLedger{rec: fakeRecord{local: 6, acked: 6, intents: []Intent{open}}}
	if _, err := New(Config{Ledger: l}).begin(AddBlock, Body{Block: "b"}, GrantFiles{}); err != nil {
		t.Errorf("after an abandoned intent: %v", err)
	}
}

func TestBeginStoresGrantFiles(t *testing.T) {
	files := GrantFiles{Endpoint: []byte("{}\n"), CDI: []byte("{}\n")}
	l := &fakeLedger{}
	r := New(Config{Ledger: l})
	if _, err := r.begin(Grant, Body{Block: "b"}, GrantFiles{}); err == nil {
		t.Error("a grant without its files")
	}
	in, err := r.begin(Grant, Body{Block: "b"}, files)
	if err != nil {
		t.Fatal(err)
	}
	if got := l.record().files[in.TxnID]; !reflect.DeepEqual(got, files) {
		t.Errorf("files %+v, want %+v", got, files)
	}
}
