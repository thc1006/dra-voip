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

package g1

import (
	"os"
	"testing"
)

// saveAll saves content, by path, in a new run directory.
func saveAll(t *testing.T, content map[string]string) string {
	t.Helper()
	dir, r := t.TempDir(), VariantRun{}
	for path, c := range content {
		if err := r.Save(dir, "x", "harness-log", path, []byte(c)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestRunFiles(t *testing.T) {
	f := &runFiles{dir: saveAll(t, map[string]string{
		"snapshots/1.json": `{"items":[
{"kind":"Pod","metadata":{"namespace":"voip-ns2","name":"relay-1"}},
{"kind":"Pod","metadata":{"namespace":"voip-ns1","name":"relay-1"},"status":{"resourceClaimStatuses":[{"name":"endpoint","resourceClaimName":"c"}]}},
{"kind":"ResourceClaim","metadata":{"namespace":"voip-ns2","name":"c","uid":"2"}},
{"kind":"ResourceClaim","metadata":{"namespace":"voip-ns1","name":"c","uid":"1"}},
{"kind":"ConfigMap"}]}`,
		"logs/a.log":     "starting\ndravoip-event {\"seq\":1}\ndravoip-event {\"seq\":2}\n",
		"logs/empty.log": "",
		"logs/cut.log":   "dravoip-event {\"seq\":1}\ndravoip-event {",
		// The last line has no newline.
		"bindings-left.txt": "policybinding/one.dra.voip\npolicybinding/two.dra.voip",
	})}
	s := f.snapshot("1")
	if r := s.relay("voip-ns1", "relay-1"); f.err != nil || r.Claim.UID != "1" || len(s.pods) != 2 || len(s.claims) != 2 {
		t.Errorf("read %+v, %v, want relay-1 of voip-ns1 with claim 1", s, f.err)
	}
	for name, want := range map[string]bool{"one.dra.voip": false, "two.dra.voip": false, "dra.voip": true} {
		if got := f.unbound(name); got != want {
			t.Errorf("unbound(%q) = %v, want %v", name, got, want)
		}
	}
	if e := f.last("a"); e.Seq != 2 {
		t.Errorf("the last event is %+v, want 2", e)
	}
	if e := f.last("empty"); e.Seq != 0 || f.err != nil {
		t.Errorf("the last event of an empty log is %+v, %v", e, f.err)
	}
	if e := f.last("cut"); e.Seq != 1 || f.err != nil {
		t.Errorf("the last event of a cut log is %+v, %v, want 1", e, f.err)
	}
	f.record("none")
	bad := f.err
	if !os.IsNotExist(bad) {
		t.Errorf("no log: got %v", bad)
	}
	// The first error stays, and nothing is read after it.
	if e := f.last("a"); e.Seq != 0 || f.err != bad {
		t.Errorf("after an error: read %+v, %v", e, f.err)
	}
	f = &runFiles{dir: f.dir}
	if f.snapshot("2"); !os.IsNotExist(f.err) {
		t.Errorf("no snapshot: got %v", f.err)
	}
	f = &runFiles{dir: f.dir}
	if f.node(s.pods[0]); f.err == nil {
		t.Error("a Pod on no node is not an error")
	}
}
