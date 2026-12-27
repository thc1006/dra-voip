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
	"encoding/json"
	"slices"
	"testing"
	"time"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// denied is a Denied as decision 11 wants it.
func denied() Denied {
	return Denied{Denials: 3, During: []string{"ResourceSlicePublishFailed", "ResourceSliceOutOfSync"}, Logged: true,
		Stale: []bool{true, false, false}, After: []string{"ResourceSliceInSync"}, ReadyAfter: true}
}

func TestVisibleAndReadiness(t *testing.T) {
	for _, c := range []struct {
		name           string
		change         func(d *Denied)
		visible, ready runjson.JudgmentResult
	}{
		{"as decided", func(*Denied) {}, "holds", "holds"},
		{"no Events", func(d *Denied) { d.During, d.After = nil, nil }, "fail", "holds"},
		{"no out of sync", func(d *Denied) { d.During = d.During[:1] }, "fail", "holds"},
		{"not logged", func(d *Denied) { d.Logged = false }, "fail", "holds"},
		{"no in sync", func(d *Denied) { d.After = nil }, "fail", "holds"},
		{"ready throughout", func(d *Denied) { d.Stale = []bool{true, true} }, "holds", "fail"},
		{"not ready after", func(d *Denied) { d.ReadyAfter = false }, "holds", "fail"},
		{"never stale", func(d *Denied) { d.Stale = nil }, "holds", "void"},
		{"no denial", func(d *Denied) { d.Denials = 0 }, "void", "void"},
	} {
		d := denied()
		c.change(&d)
		if got := Visible(d); got.Result != c.visible {
			t.Errorf("%s: d10-visible %s %q, want %s", c.name, got.Result, got.Reasons, c.visible)
		}
		if got := Readiness(d); got.Result != c.ready {
			t.Errorf("%s: d10-readiness %s %q, want %s", c.name, got.Result, got.Reasons, c.ready)
		}
	}
}

func TestSecondLayer(t *testing.T) {
	const claim = "b9cec4c4-0000-4000-8000-000000000002"
	prepared := func(cdi string) events.Event {
		b, _ := json.Marshal(map[string]string{"claim": claim, "cdiID": cdi})
		return events.Event{Kind: "prepare-result", Data: b}
	}
	freed := []events.Event{blockState(0, blockA, "Starting"), blockState(0, blockA, "Cleaning"), blockState(0, blockA, "Cooling")}
	for _, c := range []struct {
		name   string
		record []events.Event
		lost   int // the event that is missing, from 1
		want   runjson.JudgmentResult
		run    runjson.VerdictValue // of a run whose other observations hold
	}{
		{"refused, then prepared", append(freed, prepared(""), blockState(0, blockA, "Available"), prepared("dra.voip/endpoint=claim-"+claim)), 0, "holds", "PASS"},
		{"prepared while Cooling", append(freed, prepared("dra.voip/endpoint=claim-"+claim), blockState(0, blockA, "Available")), 0, "fail", "FAIL"},
		{"prepared once Available", append(freed, blockState(0, blockA, "Available"), prepared("dra.voip/endpoint=claim-"+claim)), 0, "void", "PASS"},
		{"ends while Cooling", freed, 0, "void", "INVALID"},
		{"refused, then ends", append(freed, prepared("")), 0, "void", "INVALID"},
		{"never freed", []events.Event{prepared("")}, 0, "void", "INVALID"},
		{"a Prepare missing", append(freed, prepared(""), prepared("dra.voip/endpoint=claim-"+claim), blockState(0, blockA, "Available")), 5, "void", "INVALID"},
		{"the only Prepare missing", append(freed, prepared("dra.voip/endpoint=claim-"+claim), blockState(0, blockA, "Available")), 4, "void", "INVALID"},
		{"Available missing, then prepared", append(freed, prepared(""), blockState(0, blockA, "Available"), prepared("dra.voip/endpoint=claim-"+claim)), 5, "void", "INVALID"},
		{"prepared while Cooling, then an event missing", append(freed, prepared("dra.voip/endpoint=claim-"+claim), prepared(""), blockState(0, blockA, "Available")), 5, "fail", "FAIL"},
	} {
		for i := range c.record {
			c.record[i].Seq = uint64(i + 1)
		}
		if c.lost > 0 {
			c.record = slices.Delete(c.record, c.lost-1, c.lost)
		}
		got := SecondLayer(c.record, blockA, claim)
		r := VariantRun{Observations: []Observation{{Kind: "d10-visible", Result: "holds"}, got}}
		if r.Judge(); got.Result != c.want || r.Verdict.Value != c.run {
			t.Errorf("%s: %s %q in a %s run, want %s in a %s run", c.name, got.Result, got.Reasons, r.Verdict.Value, c.want, c.run)
		}
	}
	if got := SecondLayer(append(freed, blockState(4, blockA, "Available")), blockA, ""); got.Result != "void" || unreached(got) {
		t.Errorf("claim not read: %s %q, want a void that counts", got.Result, got.Reasons)
	}
}

func TestPolicyDenials(t *testing.T) {
	metrics := []byte(`# TYPE apiserver_validating_admission_policy_check_total counter
apiserver_validating_admission_policy_check_total{enforcement_action="deny",error_type="no_error",policy="p",policy_binding="p"} 3
apiserver_validating_admission_policy_check_total{enforcement_action="deny",error_type="invalid_error",policy="p",policy_binding="p"} 1
apiserver_validating_admission_policy_check_total{enforcement_action="warn",error_type="no_error",policy="p",policy_binding="p"} 5
apiserver_validating_admission_policy_check_total{enforcement_action="deny",error_type="no_error",policy="other",policy_binding="other"} 7
`)
	if got := policyDenials(metrics, "p"); got != 4 {
		t.Errorf("policyDenials: %d, want 4", got)
	}
}

func TestNotPublished(t *testing.T) {
	const blockB = "ep-0123456789abcdef01234567"
	withB := tainted("12", "Starting")
	withB.Spec.Devices = append(withB.Spec.Devices, resourceapi.Device{Name: blockB})
	for _, c := range []struct {
		name               string
		o                  Overlap
		notPublished, seen runjson.JudgmentResult
	}{
		{"held with an Event", Overlap{Accepted: true, Whole: true, Slices: []resourceapi.ResourceSlice{tainted("10", "Starting")},
			Messages: []string{"block " + blockB + " collides with " + blockA}}, "holds", "holds"},
		{"held without an Event", Overlap{Accepted: true, Whole: true, Slices: []resourceapi.ResourceSlice{tainted("10", "Starting")}}, "holds", "fail"},
		{"B published", Overlap{Accepted: true, Whole: true, Slices: []resourceapi.ResourceSlice{tainted("10", "Starting"), withB}}, "fail", "fail"},
		{"A untainted", Overlap{Accepted: true, Whole: true, Slices: []resourceapi.ResourceSlice{tainted("10", "")}}, "fail", "fail"},
		{"A gone", Overlap{Accepted: true, Whole: true, Slices: []resourceapi.ResourceSlice{{}}}, "fail", "fail"},
		{"watch broke", Overlap{Accepted: true, Slices: []resourceapi.ResourceSlice{tainted("10", "Starting")}}, "void", "fail"},
		{"entry refused", Overlap{Whole: true, Slices: []resourceapi.ResourceSlice{withB}}, "void", "void"},
		{"A not yet tainted before the entry", Overlap{Setup: "no taint on A", Accepted: true, Whole: true,
			Slices: []resourceapi.ResourceSlice{tainted("10", ""), tainted("11", "Starting")}}, "void", "void"},
	} {
		c.o.A, c.o.B = blockA, blockB
		got := NotPublished(c.o)
		if got[0].Result != c.notPublished || got[1].Result != c.seen {
			t.Errorf("%s: %s %q and %s %q, want %s and %s", c.name, got[0].Result, got[0].Reasons, got[1].Result, got[1].Reasons, c.notPublished, c.seen)
		}
	}
}

func TestRepublish(t *testing.T) {
	devices := map[string]string{blockA: "Starting"}
	poll := func(s int, ready bool, uids ...string) Poll {
		p := Poll{Since: time.Duration(s) * time.Second, UIDs: uids, Ready: ready}
		if len(uids) > 0 {
			p.Devices = devices
		}
		return p
	}
	restart := func(reasons []string, polls ...Poll) Restart {
		return Restart{Block: blockA, PIDs: [2]string{"100", "200"}, Before: Poll{UIDs: []string{"u1"}, Devices: devices}, Polls: polls, Reasons: reasons}
	}
	for _, c := range []struct {
		name string
		r    Restart
		want runjson.JudgmentResult
	}{
		{"back in 4 s", restart(nil, poll(1, true, "u1"), poll(2, true), poll(6, true, "u2")), "holds"},
		{"back in 34 s, signaled", restart([]string{"ResourceSliceOutOfSync"}, poll(2, true), poll(30, false), poll(36, true, "u2")), "holds"},
		{"back in 34 s, Event but ready", restart([]string{"ResourceSliceOutOfSync"}, poll(2, true), poll(30, true), poll(36, true, "u2")), "fail"},
		{"back in 22 s, Event, ready", restart([]string{"ResourceSliceOutOfSync"}, poll(2, true), poll(23, true), poll(24, true, "u2")), "holds"},
		{"back in 15 s, silent", restart(nil, poll(2, true), poll(12, true), poll(17, true, "u2")), "fail"},
		{"back without the taint", restart(nil, poll(2, true), Poll{Since: 4 * time.Second, UIDs: []string{"u2"}, Devices: map[string]string{blockA: ""}}), "fail"},
		{"never back", restart(nil, poll(2, true), poll(90, true)), "fail"},
		{"never deleted", restart(nil, poll(2, true, "u1"), poll(90, true, "u1")), "void"},
		{"same kubelet", Restart{PIDs: [2]string{"100", "100"}}, "void"},
		{"not yet tainted before the restart", Restart{Block: blockA, PIDs: [2]string{"100", "200"},
			Before: Poll{UIDs: []string{"u1"}, Devices: map[string]string{blockA: ""}},
			Polls:  []Poll{poll(1, true, "u1"), poll(2, true), poll(3, true, "u2")}}, "void"},
		{"Prepared before the restart, Starting after", Restart{Block: blockA, PIDs: [2]string{"100", "200"},
			Before: Poll{UIDs: []string{"u1"}, Devices: map[string]string{blockA: "Prepared"}},
			Polls:  []Poll{poll(1, true, "u1"), poll(2, true), poll(3, true, "u2")}}, "void"},
	} {
		if got := Republish(c.r); got.Result != c.want {
			t.Errorf("%s: %s %q, want %s", c.name, got.Result, got.Reasons, c.want)
		}
	}
}
