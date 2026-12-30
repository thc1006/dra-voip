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
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
)

// probed sets the probe's lines, each SENT ANSWERED STATUS REASON with the
// times in 12:00.
func probed(dir string, lines ...string) func(*controlRun) {
	return func(r *controlRun) {
		var b strings.Builder
		for i, l := range lines {
			f := strings.SplitN(l, " ", 4)
			fmt.Fprintf(&b, `{"N":%d,"Sent":"2026-12-17T12:00:%sZ","At":"2026-12-17T12:00:%sZ","Status":%s,"Reason":%q}`+"\n", i+1, f[0], f[1], f[2], f[3])
		}
		r.files[dir+"/probe.jsonl"] = []byte(b.String())
	}
}

// otherDrained sets the record of the other relay's node, with its drain at d.
func otherDrained(d time.Duration, moves ...events.Event) func(*controlRun) {
	return func(r *controlRun) {
		var b []byte
		for _, e := range append([]events.Event{readyOf("u2", "e2", "b2"), at(moved("b2", "Serving", "Draining"), d)}, moves...) {
			j, _ := json.Marshal(e)
			b = append(append(b, j...), '\n')
		}
		r.files["summary/node-w2-events.jsonl"] = b
	}
}

// planned is what the other relay's block does after its drain.
var planned = []events.Event{at(moved("b2", "Draining", "Cleaning"), 32*time.Second), at(moved("b2", "Cleaning", "Cooling"), 33*time.Second),
	at(moved("b2", "Cooling", "Available"), 63*time.Second)}

// noneLeftRun is a run of case dir, in which the relays of re-1 and, on node
// w2, re-2 drained and the probe got through to re-3.
func noneLeftRun(dir string) controlRun {
	r := controlled(dir, DrainingCall, 90)
	r.change(dir+"/call", func(c *placedCall) { c.caller = request("TX", "BYE", "c1", "12:01:00") })
	other, next := epochOf("re-2", "u2", "e2", "Ended"), epochOf("re-3", "u3", "e3", "Registrable")
	other.Spec.Node, other.Spec.Block, other.Status.Node.EndReason = "w2", "b2", "PlannedEnd"
	next.Spec.Node, next.Spec.Block = "w2", "b2"
	maps.Copy(r.files, map[string]any{dir + "/other/relayepoch.json": other, dir + "/new/relayepoch.json": next})
	maps.Copy(r.journals, map[string][]journal.Record{dir: offers("c0", "c1"), dir + "/ng-before.journal": offers("c0", "c1"),
		dir + "/other": offers("c2"), dir + "/other/ng-before.journal": offers("c2"), dir + "/new": offers("p9")})
	r.drained[dir+"/other"] = "12:00:41"
	both := watchOf("Registrable", "Draining", "DrainComplete", "Ended")
	r.files["relayepochs-watch.json"] = append(both, bytes.ReplaceAll(both, []byte("re-1"), []byte("re-2"))...)
	otherDrained(time.Second, planned...)(&r)
	probed(dir, "12 12.1 503 No Relay", "13 13.1 503 No Relay", "30 30.1 486 Busy Here")(&r)
	return r
}

func TestAllDraining(t *testing.T) {
	const dir = "all-draining"
	probe := func(lines ...string) func(*controlRun) { return probed(dir, lines...) }
	passing := func() controlRun { return noneLeftRun(dir) }
	const refused = `time=2026-12-17T12:00:12.050Z level=WARN msg="NG request refused" err="admission closed: the relay drains"` + "\n"
	judgeRuns(t, AllDraining, passing, []controlCase{
		{"passes", func(*controlRun) {}, nil},
		{"another refusal", probe("12 12.1 503 No Relay", "13 13.1 503 Admission Fault"), []string{"got 503 Admission Fault at 12:00:13.100, want the callee's 486"}},
		{"another refusal after one got through", probe("12 12.1 503 No Relay", "30 30.1 486 Busy Here", "29.9 30.2 503 Admission Fault"),
			[]string{"got 503 Admission Fault at 12:00:30.200, want the callee's 486"}},
		{"let through at once", probe("12 12.1 486 Busy Here"), []string{"the first answer, at 12:00:12, was 486 Busy Here, want 503 No Relay"}},
		{"no answer", probe("12 12.1 503 No Relay", "30 30.1 486 Busy Here", "13 13 0 "), []string{"the INVITE sent at 12:00:13.000 got no answer"}},
		{"no answer at first", func(r *controlRun) {
			probe("12 12.1 503 No Relay", "12.1 12.2 503 No Relay", "12.2 12.3 503 No Relay", "13 13.1 503 No Relay", "30 30.1 486 Busy Here")(r)
			lines := bytes.SplitAfter(r.files[dir+"/probe.jsonl"].([]byte), []byte("\n"))
			r.files[dir+"/probe.jsonl"] = bytes.Join(lines[3:], nil)
		}, []string{"3 INVITEs before the one sent at 12:00:13.000 got no answer"}},
		{"the first INVITE answered second", func(r *controlRun) {
			probe("12 12.2 503 No Relay", "12.1 12.15 503 No Relay", "30 30.1 486 Busy Here")(r)
			lines := bytes.SplitAfter(r.files[dir+"/probe.jsonl"].([]byte), []byte("\n"))
			r.files[dir+"/probe.jsonl"] = bytes.Join([][]byte{lines[1], lines[0], lines[2]}, nil)
		}, nil},
		{"never let through", probe("12 12.1 503 No Relay"), []string{"no INVITE got through"}},
		{"the probe on the relay with the call", func(r *controlRun) { r.journals[dir] = offers("c0", "c1", "p1") }, []string{`a draining relay: the journal has calls ["p1"] besides c0 c1`}},
		{"the probe on the idle relay", func(r *controlRun) { r.journals[dir+"/other"] = offers("c2", "p1") }, []string{`a draining relay: the journal has calls ["p1"] besides c2`}},
		{"the relay with the call refused an offer", func(r *controlRun) { r.logged = map[string]string{dir: refused} },
			[]string{"all-draining: the draining relay got an offer and refused it"}},
		{"the idle relay refused an offer", func(r *controlRun) { r.logged = map[string]string{dir + "/other": refused} },
			[]string{"all-draining/other: the draining relay got an offer and refused it"}},
		{"the idle relay refused an offer after its seal", func(r *controlRun) {
			r.logged = map[string]string{dir + "/other": strings.Replace(refused, "admission closed: the relay drains", "journal sealed: the relay drained", 1)}
		}, []string{"all-draining/other: the draining relay got an offer and refused it"}},
		{"no log of the idle relay", func(r *controlRun) { delete(r.drained, dir+"/other") }, []string{"setup: ", "all-draining/other/relay.log"}},
		{"no offer at the new relay", func(r *controlRun) { r.journals[dir+"/new"] = offers("p9")[1:] }, []string{"the new relay took no offer of the probe"}},
		{"the offer refused by the new relay", func(r *controlRun) { r.journals[dir+"/new"][1].Result = "error" }, []string{"the new relay took no offer of the probe"}},
		{"the offer not answered by the new relay", func(r *controlRun) { r.journals[dir+"/new"] = offers("p9")[:1] }, []string{"the new relay took no offer of the probe"}},
		{"a second offer taken by the new relay", func(r *controlRun) {
			r.journals[dir+"/new"] = offers("p8", "p9")
			r.journals[dir+"/new"][1].Result = "error"
		}, nil},
		{"the call on another relay", func(r *controlRun) { r.journals[dir] = offers("c0") }, []string{"no request of call c1"}},
		{"the call ended early", func(r *controlRun) { r.change(dir+"/call", func(c *placedCall) { c.seconds = 40 }) }, []string{"recorded 40s of a 1m30s call"}},
		{"the probe before the last drain", otherDrained(3*time.Second, planned...), []string{"setup: the probe's first INVITE, from 12:00:12 to 12:00:12, is not between the last drain at 12:00:13"}},
		{"the probe between the drains", func(r *controlRun) {
			otherDrained(-5*time.Second, planned...)(r)
			probe("09 09.1 503 No Relay", "30 30.1 486 Busy Here")(r)
		}, []string{"is not between the last drain at 12:00:10"}},
		{"the probe in the last second of the call", probe("59 59.1 503 No Relay", "59.2 59.3 486 Busy Here"), nil},
		{"the call over before the probe", func(r *controlRun) {
			r.change(dir+"/call", func(c *placedCall) { c.caller = request("TX", "BYE", "c1", "12:00:11") })
		}, []string{"setup: the probe's first INVITE", "and the call's BYE at 12:00:11"}},
		{"the idle relay quarantined", otherDrained(time.Second, moved("b2", "Draining", "Quarantined")), []string{"block b2 went from Draining to Quarantined"}},
		{"the relay with the call quarantined", func(r *controlRun) {
			r.record = append(r.record[:2], at(moved("b0", "Draining", "Quarantined"), 60*time.Second))
		}, []string{"block b0 went from Draining to Quarantined"}},
		{"the idle relay never drained", func(r *controlRun) {
			r.files["summary/node-w2-events.jsonl"] = []byte(`{"kind": "epoch-ready"}` + "\n")
		},
			[]string{"a relay never went to Draining"}},
		{"media lost in the drain", func(r *controlRun) { r.change(dir+"/call", func(c *placedCall) { c.gap = 11 }) }, []string{"ua-b does not hear ua-a throughout"}},
		{"no journal of the idle relay", func(r *controlRun) { delete(r.journals, dir+"/other") }, []string{"setup: "}},
		{"no journal from before the probe", func(r *controlRun) { delete(r.journals, dir+"/ng-before.journal") }, []string{"setup: "}},
		{"no probe", func(r *controlRun) { delete(r.files, dir+"/probe.jsonl") }, []string{"setup: "}},
	})
}
