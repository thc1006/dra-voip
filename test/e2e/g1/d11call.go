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
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/g2"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// judgeFormal, analyzeCall and netemChecks are g0b's judges; tests replace
// them, since they analyze a run's captures.
var judgeFormal, analyzeCall, netemChecks = g0b.JudgeFormal, g0b.Analyze, g0b.UANetemChecks

// FirstCall judges d11-call-1, in D11's serving: the media of call 1,
// which ended before the reset, as PlacedCall does.
func FirstCall(raw string, rec *runjson.G2, recErr error) Observation {
	return PlacedCall("d11-call-1", raw, "call-1", rec, recErr)
}

// CallsNetem judges d11-netem, in a formal run of D11's serving: calls 1
// and 2 in raw both ran under the netem of the formal runs.
func CallsNetem(raw string) Observation {
	c := check{kind: "d11-netem"}
	for _, call := range []string{"call-1", "call-2"} {
		for _, why := range netemChecks(filepath.Join(raw, call), []string{"ua-a", "ua-b"}) {
			c.voidf("execution", "%s: %s", call, why)
		}
	}
	return c.done()
}

// PlacedCall is the observation kind of the media of the call that lib.sh's
// g2_call left in raw/name, by the approved oracle that its run.json names.
// rec is the run's G2 record, which a formal call's run.json gets with the
// snapshots of raw taken after the call; recErr is why the record does not
// hold, which voids a call that did not fail. No void is
// environment-assumption: JudgeD11 would then make the run INVALID whatever
// the reset showed.
func PlacedCall(kind, raw, name string, rec *runjson.G2, recErr error) Observation {
	c := check{kind: kind}
	r, err := JudgeCall(raw, name, rec)
	switch {
	case r.Verdict != nil && r.Verdict.Value == "FAIL":
		c.fail("%s failed: %q", name, r.Verdict.Reasons)
		if err != nil {
			c.voidf("observation-requirement", "the record of %s is not whole: %v", name, err)
		}
	case err != nil:
		c.voidf("observation-requirement", "%s was not judged: %v", name, err)
	case len(r.NotStarted) > 0:
		c.voidf("observation-requirement", "%s did not start: %q", name, r.NotStarted)
	case r.Verdict.Value != "PASS":
		c.voidf("observation-requirement", "%s is %s: %q", name, r.Verdict.Value, r.Verdict.Reasons)
	}
	if recErr != nil {
		c.voidf("observation-requirement", "the G2 record does not hold: %v", recErr)
	}
	return c.done()
}

// JudgeCheck judges the lab run in dir, a check, by the approved oracle
// that its run.json names, and returns its run.json. A check's outcome
// names what its item declares and whether that holds, so its verdict comes
// from its judgments, as a formal run's does.
func JudgeCheck(dir string) (runjson.Run, error) {
	r, err := readRun(dir)
	if err != nil || len(r.NotStarted) > 0 {
		return r, err
	}
	o, err := oracle.LoadByHash(string(r.OracleSHA256))
	if err != nil {
		return r, err
	}
	if _, err := analyzeCall(dir, o); err != nil {
		return r, err
	}
	// Decode refuses a check without an outcome.
	if r, err = readRun(dir); err != nil {
		return r, err
	}
	if r.Verdict = g2.Verdict(r, r.Outcome.Reasons, "judgment"); r.Verdict.Value == "PASS" && !r.Outcome.Holds {
		r.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: r.Outcome.Reasons}
	}
	return r, nil
}

// JudgeCall judges the run in raw/name that lib.sh's g2_call placed, a
// formal one or a check, and returns its run.json. A formal one's gets rec,
// the case's G2 record, with the snapshots of raw taken after the call. One
// without rec, or without objects in a snapshot, is judged too, and returned
// with the error: its failure counts.
func JudgeCall(raw, name string, rec *runjson.G2) (runjson.Run, error) {
	dir := filepath.Join(raw, name)
	r, err := readRun(dir)
	if err != nil || len(r.NotStarted) > 0 {
		return r, err
	}
	if r.Purpose != "formal" {
		return JudgeCheck(dir)
	}
	r.Verdict = nil // of an earlier judge
	o, err := oracle.LoadByHash(string(r.OracleSHA256))
	if err != nil {
		return r, err
	}
	var missing error
	g, kept := runjson.G2{}, VariantRun{}
	if rec != nil {
		g = *rec
	} else {
		missing = errors.New("the run has no G2 record")
	}
	for _, s := range []struct {
		id         runjson.ID
		name, kind string
		at         *runjson.ID
	}{{"g2-setauthorities", "setauthorities", "SetAuthority", &g.SetAuthority}, {"g2-controlterms", "controlterms", "ControlTerm", &g.ControlTerm}} {
		file := name + "-" + s.name + ".json"
		b, err := os.ReadFile(filepath.Join(raw, file))
		if err == nil {
			if err = HasKind(b, s.kind); err != nil {
				err = fmt.Errorf("%s: %w", file, err)
			}
		}
		if err == nil {
			err = kept.Save(dir, s.id, "api-snapshot", "g2/"+s.name+"-at-call.json", b)
		}
		if err != nil {
			missing = cmp.Or(missing, err)
			continue
		}
		*s.at = s.id
	}
	var path []runjson.Judgment
	if g.GuardLines == nil {
		path = []runjson.Judgment{{ID: "path-kamailio-guards", Kind: "path", Result: "void", EvidenceFrom: &r.Start, EvidenceTo: &r.End,
			Reasons: []runjson.Reason{"observation-requirement/path-kamailio-guards: Kamailio's log could not be counted"}}}
	}
	// Without what is missing, run.json is not written, which is an error too.
	r, err = judgeFormal(dir, o, path, kept.Files, &g)
	return r, cmp.Or(missing, err)
}

// readRun reads the run.json in dir.
func readRun(dir string) (runjson.Run, error) {
	f, err := os.Open(filepath.Join(dir, "run.json"))
	if err != nil {
		return runjson.Run{}, err
	}
	r, err := runjson.Decode(f)
	if err = errors.Join(err, f.Close()); err != nil {
		return runjson.Run{}, err
	}
	return r, nil
}
