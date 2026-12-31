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
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

const (
	spec1, spec2 = "/var/run/cdi/dra.voip-claim-u1.json", "/var/run/cdi/dra.voip-claim-u2.json"
	dir1, dir2   = "/var/lib/dra-voip/claims/u1/", "/var/lib/dra-voip/claims/u2/"
)

// unprepared1 is relay-1's claim u1 on block b1 unprepared while relay-2's
// u2 holds b2: the node before, while relay-1 still runs, and after it
// ended, with the Unprepare at 100 s.
func unprepared1() Unprepared {
	held := func(f map[string]string, b1 string, revoked bool) Held {
		h := Held{Files: f, Granted: map[string]state.ClaimEntry{"u1": {Block: "b1"}, "u2": {Block: "b2"}}, Revoked: map[string]state.ClaimEntry{},
			Blocks:  map[string]state.BlockRecord{"b1": {State: "Starting", ClaimUID: b1}, "b2": {State: "Starting", ClaimUID: "u2"}},
			Devices: map[string]string{"b1": `{"name":"b1"}`, "b2": `{"name":"b2","taints":[{"key":"dra.voip/state","value":"Starting","effect":"NoSchedule"}]}`}}
		if revoked {
			h.Revoked["u1"] = state.ClaimEntry{Block: "b1"}
		}
		return h
	}
	files := map[string]string{spec1: "s1", spec2: "s2", dir1 + "endpoint.json": "e1", dir1 + "node.sock": "socket",
		dir2 + "endpoint.json": "e2", dir2 + "node.sock": "socket"}
	mid, after := maps.Clone(files), maps.Clone(files)
	delete(mid, spec1)
	for _, p := range []string{spec1, dir1 + "endpoint.json", dir1 + "node.sock"} {
		delete(after, p)
	}
	ev := func(seq uint64, kind, data string) events.Event {
		return events.Event{Seq: seq, Realtime: int64(100 * time.Second), Kind: kind, Data: []byte(data)}
	}
	return Unprepared{Variant: "relay-alive", UID: "u1", Other: "u2", Before: held(files, "u1", false), Steps: []Held{held(mid, "", true), held(after, "", true)},
		Record: []events.Event{ev(1, "unprepare", `{"claims":["u1"]}`), ev(2, "unprepare-result", `{"claim":"u1"}`)},
		Alive:  true, Ended: true, First: time.Unix(100, 0), Last: time.Unix(100, 0)}
}

// unprepareFails makes relay-1's Unprepare fail and leave everything as
// it was.
func unprepareFails(u *Unprepared) {
	u.Record[1].Data = []byte(`{"claim":"u1","error":"busy"}`)
	if len(u.Record) == 2 {
		u.Steps = []Held{u.Before, u.Before}
	}
}

// unprepareStuck leaves relay-1's Unprepare, taken at 100 s, without an
// answer until the last step at 160 s, and everything as it was.
func unprepareStuck(u *Unprepared) {
	u.Record[1].Kind, u.Record[1].Realtime, u.Record[1].Data = "publish-resources", int64(160*time.Second), []byte("{}")
	u.Steps, u.Last = []Held{u.Before, u.Before}, time.Unix(160, 0)
}

func TestD05Verdict(t *testing.T) {
	u := unprepared1()
	unprepareFails(&u)
	if got := verdict(OwnEffects(u)); got != "FAIL" {
		t.Errorf("every Unprepare failed: %s, want FAIL", got)
	}
	u.Record = append(u.Record, u.Record[1])
	u.Record[2].Seq, u.Record[2].Data = 3, []byte(`{"claim":"u1","error":"later"}`)
	if r := OwnEffects(u).Reasons; len(r) != 1 || !strings.Contains(string(r[0]), `the last got "later"`) {
		t.Errorf("every Unprepare failed: reasons %q", r)
	}
	stuck := unprepared1()
	unprepareStuck(&stuck)
	if got := verdict(OwnEffects(stuck)); got != "FAIL" {
		t.Errorf("the Unprepare not answered: %s, want FAIL", got)
	}
	u.Last = time.Unix(100, 1)
	if got := verdict(OwnEffects(u)); got != "INVALID" {
		t.Errorf("every Unprepare failed, in a record that ends early: %s, want INVALID", got)
	}
	u.Variant = "claim-deleted"
	if got := verdict(OwnEffects(u)); got != "INVALID" {
		t.Errorf("every Unprepare failed, the claim not seen gone before: %s, want INVALID", got)
	}
}

func TestOwnEffects(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Unprepared)
		want   runjson.JudgmentResult
	}{
		{"only relay-1's effects", func(*Unprepared) {}, "holds"},
		{"after the claim was seen gone", func(u *Unprepared) {
			u.Variant, u.Deleted, u.First = "claim-deleted", time.Unix(99, 900), time.Time{}
		}, "holds"},
		{"relay-2's endpoint.json rewritten", func(u *Unprepared) { u.Steps[0].Files[dir2+"endpoint.json"] = "e9" }, "fail"},
		{"relay-2's spec deleted at the end", func(u *Unprepared) { delete(u.Steps[1].Files, spec2) }, "fail"},
		{"relay-2's device changed", func(u *Unprepared) { u.Steps[1].Devices["b2"] = `{"name":"b2","taints":[]}` }, "fail"},
		{"relay-2's block released", func(u *Unprepared) { u.Steps[0].Blocks["b2"] = state.BlockRecord{State: "Cleaning"} }, "fail"},
		{"relay-2's grant gone", func(u *Unprepared) { delete(u.Steps[1].Granted, "u2") }, "fail"},
		{"relay-1's spec left", func(u *Unprepared) { u.Steps[0].Files[spec1] = "s1" }, "fail"},
		{"relay-1 not revoked", func(u *Unprepared) { delete(u.Steps[0].Revoked, "u1") }, "fail"},
		{"relay-1 still holds b1", func(u *Unprepared) { u.Steps[0].Blocks["b1"] = state.BlockRecord{State: "Starting", ClaimUID: "u1"} }, "fail"},
		{"Unprepare failed", unprepareFails, "fail"},
		{"Unprepare failed, then succeeded", func(u *Unprepared) {
			u.Record = append(u.Record, u.Record[1])
			u.Record[2].Seq = 3
			unprepareFails(u)
		}, "holds"},
		{"Unprepare succeeded, then failed", func(u *Unprepared) {
			u.Record = append(u.Record, u.Record[1])
			u.Record[2].Seq, u.Record[2].Data = 3, []byte(`{"claim":"u1","error":"busy"}`)
		}, "holds"},
		{"Unprepare failed before the claim was seen gone", func(u *Unprepared) {
			unprepareFails(u)
			u.Variant, u.Deleted = "claim-deleted", time.Unix(100, 500)
		}, "void"},
		{"Unprepare not answered", unprepareStuck, "fail"},
		{"Unprepare not answered yet", func(u *Unprepared) {
			unprepareStuck(u)
			u.Record[0].Realtime++
		}, "void"},
		{"Unprepare not answered, in a record that ends early", func(u *Unprepared) {
			unprepareStuck(u)
			u.Record = u.Record[:1]
		}, "void"},
		{"Unprepare not answered, before the claim was seen gone", func(u *Unprepared) {
			unprepareStuck(u)
			u.Variant, u.Deleted = "claim-deleted", time.Unix(100, 500)
		}, "void"},
		{"no Unprepare answered", func(u *Unprepared) { u.Record = u.Record[:1] }, "void"},
		{"only another claim's Unprepare failed", func(u *Unprepared) { u.Record[1].Data = []byte(`{"claim":"u9","error":"busy"}`) }, "void"},
		{"the first Unprepare after the first step", func(u *Unprepared) {
			u.First = time.Unix(99, 0)
			u.Steps[0] = u.Before
		}, "void"},
		{"the first Unprepare after the first step, an event lost", func(u *Unprepared) {
			u.First = time.Unix(99, 0)
			u.Steps[0], u.Record[1].Seq = u.Before, 3
		}, "void"},
		{"every Unprepare failed, the first after the first step", func(u *Unprepared) {
			u.First = time.Unix(99, 0)
			unprepareFails(u)
		}, "fail"},
		{"the first Unprepare after the first step, relay-2's spec deleted", func(u *Unprepared) {
			u.First = time.Unix(99, 0)
			delete(u.Steps[1].Files, spec2)
		}, "fail"},
		{"no Unprepare", func(u *Unprepared) { u.Record = nil }, "void"},
		{"an event lost", func(u *Unprepared) { u.Record[1].Seq = 3 }, "void"},
		{"an event lost, relay-1's spec left", func(u *Unprepared) {
			u.Record[1].Seq = 3
			u.Steps[0].Files[spec1] = "s1"
		}, "fail"},
		{"an event lost, Unprepare failed", func(u *Unprepared) {
			unprepareFails(u)
			u.Record[1].Seq = 3
		}, "void"},
		{"Unprepare before the claim was seen gone", func(u *Unprepared) { u.Variant, u.Deleted = "claim-deleted", time.Unix(100, 500) }, "void"},
		{"claim not seen gone", func(u *Unprepared) { u.Variant = "claim-deleted" }, "void"},
		{"relay-2's device not measured", func(u *Unprepared) { delete(u.Before.Devices, "b2") }, "void"},
		{"relay-2's device tainted after the measure before", func(u *Unprepared) { u.Before.Devices["b2"] = `{"name":"b2"}` }, "void"},
		{"relay-2's device Prepared before, Starting after", func(u *Unprepared) {
			u.Before.Devices["b2"] = `{"name":"b2","taints":[{"key":"dra.voip/state","value":"Prepared","effect":"NoSchedule"}]}`
		}, "void"},
		{"relay-2's device with an unrelated taint before", func(u *Unprepared) {
			u.Before.Devices["b2"] = `{"name":"b2","taints":[{"key":"example.com/x","value":"Starting","effect":"NoSchedule"}]}`
		}, "void"},
		{"relay-2's device Starting with another effect before", func(u *Unprepared) {
			u.Before.Devices["b2"] = `{"name":"b2","taints":[{"key":"dra.voip/state","value":"Starting","effect":"NoExecute"}]}`
		}, "void"},
		{"relay-2's file changed, its device not yet tainted before", func(u *Unprepared) {
			u.Before.Devices["b2"] = `{"name":"b2"}`
			delete(u.Steps[0].Files, spec2)
		}, "fail"},
		{"nothing measured after", func(u *Unprepared) { u.Steps = nil }, "void"},
		{"relay-2 changed while the Unprepare failed", func(u *Unprepared) {
			u.Record[1].Data = []byte(`{"claim":"u1","error":"busy"}`)
			delete(u.Steps[0].Files, spec2)
		}, "fail"},
	} {
		u := unprepared1()
		tc.change(&u)
		if o := OwnEffects(u); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

func TestConfigKept(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Unprepared)
		want   runjson.JudgmentResult
	}{
		{"kept until relay-1 ended", func(*Unprepared) {}, "holds"},
		{"endpoint.json deleted while relay-1 runs", func(u *Unprepared) { delete(u.Steps[0].Files, dir1+"endpoint.json") }, "fail"},
		{"socket deleted while relay-1 runs", func(u *Unprepared) { delete(u.Steps[0].Files, dir1+"node.sock") }, "fail"},
		{"endpoint.json rewritten while relay-1 runs", func(u *Unprepared) { u.Steps[0].Files[dir1+"endpoint.json"] = "e9" }, "fail"},
		{"left after relay-1 ended", func(u *Unprepared) { u.Steps[1].Files[dir1+"endpoint.json"] = "e1" }, "fail"},
		{"relay-1 ended before", func(u *Unprepared) { u.Alive = false; delete(u.Steps[0].Files, dir1+"endpoint.json") }, "void"},
		{"relay-1 never ended", func(u *Unprepared) { u.Ended = false }, "void"},
		{"left after relay-1 ended, its end read once in error", func(u *Unprepared) {
			u.Steps[1].Files[dir1+"endpoint.json"] = "e1"
			u.Unseen = errors.New("connection refused")
		}, "fail"},
		{"one step", func(u *Unprepared) { u.Steps = u.Steps[:1] }, "void"},
		{"the first Unprepare after the first step", func(u *Unprepared) { u.First = time.Unix(99, 0) }, "void"},
		{"the first Unprepare after the first step, endpoint.json deleted while relay-1 runs", func(u *Unprepared) {
			u.First = time.Unix(99, 0)
			delete(u.Steps[0].Files, dir1+"endpoint.json")
		}, "fail"},
		{"no Unprepare", func(u *Unprepared) { u.Record = nil }, "void"},
		{"no Unprepare, endpoint.json deleted while relay-1 runs", func(u *Unprepared) {
			u.Record = nil
			delete(u.Steps[0].Files, dir1+"endpoint.json")
		}, "fail"},
		{"socket not measured before", func(u *Unprepared) { delete(u.Before.Files, dir1+"node.sock") }, "void"},
	} {
		u := unprepared1()
		tc.change(&u)
		if o := ConfigKept(u); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

func TestFileSums(t *testing.T) {
	sha256sum, err := exec.LookPath("sha256sum")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sha256sum string
		want            []string
		ok              bool
	}{
		{"quiet", "", []string{"cdi/spec.json", "claims/u1/endpoint.json"}, true},
		// As if dra-voip-node removed claim u1 between find and the read.
		{"removed before the read", `for f; do case $f in */u1/*) rm "$f";; esac; done`, []string{"cdi/spec.json"}, true},
		{"unreadable", `case "$*" in */u1/*) echo "sha256sum: Permission denied" >&2; exit 1;; esac`, nil, false},
	} {
		dir := t.TempDir()
		var want []string
		for _, f := range []string{"cdi/spec.json", "claims/u1/endpoint.json"} {
			p := filepath.Join(dir, f)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(f), 0o600); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(tc.want, f) {
				want = append(want, fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(f)), p))
			}
		}
		slices.Sort(want)
		path := os.Getenv("PATH")
		if tc.sha256sum != "" {
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "sha256sum"), []byte("#!/bin/sh\n"+tc.sha256sum+"\nexec "+sha256sum+" \"$@\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			path = bin + ":" + path
		}
		// No archive directory, as on a node that never archived one.
		c := exec.Command("sh", "-c", fileSums, "sh", filepath.Join(dir, "cdi"), filepath.Join(dir, "archive"), filepath.Join(dir, "claims"))
		c.Env = append(os.Environ(), "PATH="+path)
		out, err := c.Output()
		got := slices.Sorted(strings.Lines(string(out)))
		if (err == nil) != tc.ok || tc.ok && !slices.Equal(got, want) {
			t.Errorf("%s: got %q, %v, want %q and ok %v", tc.name, got, err, want, tc.ok)
		}
	}
}
