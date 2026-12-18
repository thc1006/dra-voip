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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestGuard(t *testing.T) {
	g := guard{claim: "u1", epoch: epoch, known: []string{"c1"}}
	keyed := func(cmd, call string, more ...entry) request {
		return request{name: cmd, entries: append([]entry{{"command", cmd}, {"call-id", call}, {"from-tag", "f"},
			{"dra-proto", "2"}, {"dra-claim-uid", "u1"}, {"dra-relay-epoch", epoch}, {"dra-request-id", "r"}}, more...)}
	}
	without := func(r request, key string) request {
		r.entries = slices.DeleteFunc(r.entries, func(e entry) bool { return e.key == key })
		return r
	}
	set := func(r request, key, val string) request {
		return request{entries: append(without(r, key).entries, entry{key, val})}
	}
	for _, tc := range []struct {
		name    string
		r       request
		refused bool
	}{
		{"query of a new call", keyed("query", "c2"), true},
		{"answer of a new call", keyed("answer", "c2"), true},
		{"query of a call offered", keyed("query", "c1"), false},
		{"offer of a new call", keyed("offer", "c2"), false},
		{"repeated key", keyed("query", "c2", entry{"call-id", "c2"}), false},
		{"no from-tag", without(keyed("query", "c2"), "from-tag"), false},
		{"no request ID", without(keyed("query", "c2"), "dra-request-id"), false},
		{"other version", set(keyed("query", "c2"), "dra-proto", "3"), false},
		{"another gate's epoch", set(keyed("query", "c2"), "dra-relay-epoch", "e2"), false},
		{"another gate's claim", set(keyed("query", "c2"), "dra-claim-uid", "u2"), false},
	} {
		if err := g.check(tc.r); (err != nil) != tc.refused {
			t.Errorf("%s: check = %v, want refused %v", tc.name, err, tc.refused)
		}
	}
}

func TestGuardSendsNothing(t *testing.T) {
	var got atomic.Int32
	addr := gate(t, func(string) []string { got.Add(1); return nil })
	file := filepath.Join(t.TempDir(), "requests.jsonl")
	reqs := `{"name": "ok", "entries": [["command", "ping"]]}
{"name": "lost", "entries": [["command", "query"], ["call-id", "c2"], ["from-tag", "f"], ["dra-proto", "2"], ["dra-claim-uid", "u1"], ["dra-relay-epoch", "` + epoch + `"], ["dra-request-id", "r"]]}`
	if err := os.WriteFile(file, []byte(reqs), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut strings.Builder
	code := run(t.Context(), []string{"-ng", addr, "-requests", file, "-claim", "u1", "-epoch", epoch, "-known", "c1,c3"}, &out, &errOut)
	if code != 1 || out.Len() != 0 || got.Load() != 0 || !strings.Contains(errOut.String(), `request lost: a query for call-id "c2"`) {
		t.Errorf("exit status %d, stdout %q, %d datagrams, stderr %q; want 1 and nothing sent", code, out.String(), got.Load(), errOut.String())
	}
}

func TestGuardKnownList(t *testing.T) {
	var got atomic.Int32
	addr := gate(t, func(cookie string) []string { got.Add(1); return []string{cookie + " d6:result2:oke"} })
	file := filepath.Join(t.TempDir(), "requests.jsonl")
	req := `{"name": "q", "entries": [["command", "query"], ["call-id", "c3"], ["from-tag", "f"], ["dra-proto", "2"], ["dra-claim-uid", "u1"], ["dra-relay-epoch", "` + epoch + `"], ["dra-request-id", "r"]]}`
	if err := os.WriteFile(file, []byte(req), 0o644); err != nil {
		t.Fatal(err)
	}
	var errOut strings.Builder
	if code := run(t.Context(), []string{"-ng", addr, "-requests", file, "-claim", "u1", "-epoch", epoch, "-known", "c1,c3"}, &strings.Builder{}, &errOut); code != 0 || got.Load() != 1 {
		t.Errorf("query of c3 with -known c1,c3: exit status %d, %d datagrams, stderr %q; want 0 and one sent", code, got.Load(), errOut.String())
	}
}
