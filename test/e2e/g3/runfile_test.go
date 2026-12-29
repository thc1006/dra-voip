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

package g3

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

var stamp = regexp.MustCompile(`"20\d\d-\d\d-\d\dT[0-9:.]+Z"`)

// wholeRun returns a run.json that Decode takes, with the environment, the
// times, the NG answer and delete, the smoke checks and the losses of
// call. The rest is the smoke run in runjson's testdata, moved to call's
// start, and so are the NG requests of a call without any.
func wholeRun(t *testing.T, call runjson.Run) []byte {
	t.Helper()
	fatal := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	name := "g0a-smoke.json"
	if call.Environment == "g0b" {
		name = "g0b-baseline.json"
	}
	b, err := os.ReadFile(filepath.Join("../../media/runjson/testdata", name))
	fatal(err)
	r, err := runjson.Decode(bytes.NewReader(b))
	fatal(err)
	later := call.Start.Sub(r.Start)
	b = stamp.ReplaceAllFunc(b, func(s []byte) []byte {
		at, err := time.Parse(`"`+time.RFC3339Nano+`"`, string(s))
		fatal(err)
		return at.Add(later).AppendFormat(nil, `"`+time.RFC3339Nano+`"`)
	})
	r, err = runjson.Decode(bytes.NewReader(bytes.Replace(b, []byte(r.RunID), []byte(call.Start.UTC().Format("20060102T150405Z")+"-1a2b"), 1)))
	fatal(err)
	if name == "g0b-baseline.json" {
		r.Captures[0].ID, r.CaptureHealth[0].Capture = "bridge", "bridge"
		r.CaseID, r.Variant, r.Purpose, r.OracleSHA256 = "M01", "", "smoke", ""
		r.Outcome, r.Judgments, r.Injections, r.Events.FaultInjections = nil, nil, nil, 0
		// Without the stopped relay, its worker is not in the clock set.
		k, w := r.Clocks, runjson.Name("worker-a")
		k.Set = slices.DeleteFunc(k.Set, func(n runjson.Name) bool { return n == w })
		k.Clocksource = slices.DeleteFunc(k.Clocksource, func(c runjson.Clocksource) bool { return c.Host == w })
		k.Probes = slices.DeleteFunc(k.Probes, func(p runjson.Probes) bool { return p.VM == w })
		k.Chronyd = slices.DeleteFunc(k.Chronyd, func(c runjson.Chronyd) bool { return c.Host == w })
		k.Convergence.VMs = slices.DeleteFunc(k.Convergence.VMs, func(v runjson.VMConvergence) bool { return v.VM == w })
	}

	// The capture of the smoke run ends with it.
	if call.End.After(r.End) {
		r.End = call.End.UTC()
	}
	if len(call.NGRequests) > 0 {
		r.NGRequests = nil
	}
	for _, q := range call.NGRequests {
		r.NGRequests = append(r.NGRequests, runjson.NGRequest{At: q.At.UTC(), Relay: "relay-1", Command: q.Command, Bytes: 100})
	}
	r.Events.NGCommands = len(r.NGRequests)
	var bad []runjson.ID // the captures that are not whole
	for _, h := range call.CaptureHealth {
		bye := h.Stop.IntervalEnd.UTC()
		r.CaptureHealth = []runjson.CaptureHealth{{Capture: r.Captures[0].ID,
			Ready:      runjson.Ready{ListeningAt: &r.Start, CallStartAt: r.Start.Add(time.Second), RTPBothWays: true, OK: true},
			Continuity: runjson.Continuity{Control: "ua-b rtp"}, Stop: runjson.StopHealth{IntervalEnd: &bye, OK: true}, Drops: h.Drops}}
		if cp := &r.Captures[0]; !cp.LastPacketAt.After(bye) { // a call longer than the testdata's
			last := bye.Add(time.Second)
			cp.LastPacketAt, cp.Stop.At, cp.End = &last, &last, last
		}
		if !h.Drops.OK {
			*r.Captures[0].KernelDrops, bad = 1, []runjson.ID{r.Captures[0].ID}
		}
	}
	r.Smoke = slices.Clone(call.Smoke)
	if !slices.ContainsFunc(r.Smoke, func(c runjson.SmokeCheck) bool { return c.Name == "run" }) {
		r.Smoke = append([]runjson.SmokeCheck{{Name: "run", OK: true}}, r.Smoke...)
	}
	for i, c := range r.Smoke {
		if !c.OK && c.Error == "" {
			r.Smoke[i].Error = "failed"
		}
	}
	for i, d := range r.Directions {
		one := runjson.LossResult{Unestimable: "one capture point", CaptureIncomplete: bad}
		l := runjson.LossResult{Denominator: 3000, Segments: 1, CaptureIncomplete: bad}
		for _, c := range call.Directions {
			if e := c.Loss.EndToEnd; c.From == d.From && c.To == d.To {
				l.Denominator, l.Lost = e.Denominator, e.Lost
			}
		}
		l.Sender, l.Receiver = &runjson.Side{Packets: l.Denominator}, &runjson.Side{Packets: l.Denominator - l.Lost}
		r.Directions[i].Loss = runjson.DirectionLoss{SenderToRelay: one, RelayToReceiver: one, EndToEnd: l}
	}
	var out bytes.Buffer
	fatal(r.Encode(&out))
	return out.Bytes()
}

// withoutLost cuts the end-to-end lost of a direction from the run.json in
// file, which Decode then refuses.
func withoutLost(t *testing.T, file string) {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	cut := regexp.MustCompile(`("endToEnd": \{\s*)"lost": \d+,`).ReplaceAll(b, []byte("$1"))
	if bytes.Equal(cut, b) {
		t.Fatalf("%s has no lost to cut", file)
	}
	if err := os.WriteFile(file, cut, 0o644); err != nil {
		t.Fatal(err)
	}
}

// wholeBridge is the health of a bridge capture that is whole and saw the
// first BYE at bye.
func wholeBridge(bye time.Time) runjson.CaptureHealth {
	return runjson.CaptureHealth{Capture: "bridge", Ready: runjson.Ready{OK: true},
		Stop: runjson.StopHealth{IntervalEnd: &bye, OK: true}, Drops: runjson.Drops{OK: true}}
}
