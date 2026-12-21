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

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/journal"
)

func TestRun(t *testing.T) {
	dir := t.TempDir()
	j, err := journal.Create(filepath.Join(dir, "ng.journal"), 1<<16)
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range []string{"p-1@a", "p-2@a"} {
		for _, r := range []journal.Record{{Kind: journal.Request, ID: call, CallID: call}, {Kind: journal.Reply, ID: call, CallID: call, Result: "ok"}} {
			if j.Reserve(1) != nil || j.Append(r) != nil {
				t.Fatal("journal: cannot append", r)
			}
		}
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	// Second 101 has no call.
	log := "[100.5] INFO: [p-1@a]: [control] Received command 'offer' from 127.0.0.1:1\n" +
		"[102.5] INFO: [p-2@a]: [control] Received command 'offer' from 127.0.0.1:1\n"
	if err := os.WriteFile(filepath.Join(dir, "relay.log"), []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	// A log with call p-1's offer only.
	if err := os.WriteFile(filepath.Join(dir, "other.log"), []byte(log[:strings.Index(log, "[102.5]")]), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args         []string
		code         int
		stdout, errs string
	}{
		{args: []string{"-prefix", "p-", filepath.Join(dir, "ng.journal"), filepath.Join(dir, "relay.log")}, stdout: "100 1\n101 0\n102 1\n"},
		{args: []string{"-prefix", "q-", filepath.Join(dir, "ng.journal"), filepath.Join(dir, "relay.log")}},
		{args: []string{"-prefix", "p-", filepath.Join(dir, "none.journal"), filepath.Join(dir, "relay.log")}, code: 1, errs: "offers: "},
		{args: []string{"-prefix", "p-", filepath.Join(dir, "ng.journal"), filepath.Join(dir, "none.log")}, code: 1, errs: "none.log: no such file"},
		{args: []string{"-prefix", "p-", filepath.Join(dir, "ng.journal"), filepath.Join(dir, "other.log")}, code: 1, errs: "offers: the log has no offer of call p-2@a"},
		{args: []string{filepath.Join(dir, "ng.journal"), filepath.Join(dir, "relay.log")}, code: 2, errs: "usage: offers"},
		{args: []string{"-prefix", "p-", filepath.Join(dir, "ng.journal"), filepath.Join(dir, "relay.log"), "extra"}, code: 2, errs: "usage: offers"},
	} {
		var out, errOut bytes.Buffer
		if code := run(tc.args, &out, &errOut); code != tc.code || out.String() != tc.stdout || !strings.Contains(errOut.String(), tc.errs) {
			t.Errorf("offers %q = %d, %q, %q; want %d, %q, %q", tc.args, code, out.String(), errOut.String(), tc.code, tc.stdout, tc.errs)
		}
	}
}
