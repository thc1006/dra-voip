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
	"testing"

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
	prepared := func(seq uint64, cdi string) events.Event {
		b, _ := json.Marshal(map[string]string{"claim": claim, "cdiID": cdi})
		return events.Event{Seq: seq, Kind: "prepare-result", Data: b}
	}
	freed := []events.Event{blockState(10, blockA, "Starting"), blockState(11, blockA, "Cleaning"), blockState(12, blockA, "Cooling")}
	for _, c := range []struct {
		name   string
		record []events.Event
		want   runjson.JudgmentResult
	}{
		{"refused, then prepared", append(freed, prepared(13, ""), blockState(14, blockA, "Available"), prepared(15, "dra.voip/endpoint=claim-"+claim)), "holds"},
		{"prepared while Cooling", append(freed, prepared(13, "dra.voip/endpoint=claim-"+claim), blockState(14, blockA, "Available")), "fail"},
		{"prepared once Available", append(freed, blockState(14, blockA, "Available"), prepared(15, "dra.voip/endpoint=claim-"+claim)), "void"},
		{"never freed", []events.Event{prepared(13, "")}, "void"},
	} {
		if got := SecondLayer(c.record, blockA, claim); got.Result != c.want {
			t.Errorf("%s: %s %q, want %s", c.name, got.Result, got.Reasons, c.want)
		}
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
