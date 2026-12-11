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
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/calib"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/suite"
)

const calibrateUsage = `usage: g0run calibrate -oracle FILE -suite DIR -out OUT [-base BASE]

calibrate makes a candidate oracle from the calibration suite in DIR,
once every run of it is captured: the calib.json of each run sets the
batch of the suite's environment, in place of FILE's, which the suite
ran with. With -base, the candidate revises BASE instead: it keeps
BASE's top-level keys and fills BASE's batch, or FILE's when BASE has
none. When BASE is approved, the candidate is its next revision, which
changes that batch alone and keeps the other batches; otherwise, as for
the seed test/media/oracle-v1.json, it holds that batch alone. BASE
must have FILE's tone, marker, grid and pjmedia values, which the runs
were measured with. Method 2 and the batch's derivation also enter the
measures and are not compared: show that the runs measure the same
under the candidate before it is approved. The candidate must bring each self-test to its declared
outcome. Then it writes the candidate and its summary to
OUT/oracle-v1.json and OUT/calibration-summary.md. When a step stops,
it prints why to stderr and writes nothing.

Exit status: 0 when the candidate is written, 1 when a step stopped or
failed, 2 for a usage error.`

func calibrateMain(args []string, stderr io.Writer) int {
	f := flag.NewFlagSet("calibrate", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	oracleFile, dir, out := f.String("oracle", "", ""), f.String("suite", "", ""), f.String("out", "", "")
	base := f.String("base", "", "")
	err := f.Parse(args)
	switch {
	case err != nil:
	case f.NArg() > 0:
		err = fmt.Errorf("unexpected %q", f.Args())
	case *oracleFile == "" || *dir == "" || *out == "":
		err = errors.New("want -oracle, -suite and -out")
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "g0run calibrate: %v\n%s\n", err, calibrateUsage)
		return 2
	}
	if err := calibrate(*oracleFile, *base, *dir, *out); err != nil {
		_, _ = fmt.Fprintf(stderr, "g0run calibrate: %v\n", err)
		return 1
	}
	return 0
}

func calibrate(oracleFile, base, dir, out string) error {
	s, err := suite.Load(dir)
	if err != nil {
		return err
	}
	if s.Purpose != "calibration" {
		return fmt.Errorf("%s is a suite of purpose %s, not calibration", dir, s.Purpose)
	}
	p, sum, err := oracle.Load(oracleFile)
	if err != nil {
		return err
	}
	if sum != string(s.OracleSHA256) {
		return fmt.Errorf("%s has sha256 %s, but the suite ran with %s", oracleFile, sum, s.OracleSHA256)
	}
	if base != "" {
		q, qsum, err := oracle.Load(base)
		if err != nil {
			return err
		}
		r, err := revise(q, qsum, p, string(s.Environment))
		if err != nil {
			return err
		}
		if q.Tone != p.Tone || q.Marker != p.Marker || q.Grid != p.Grid || pjmediaValues(r, s.Environment) != pjmediaValues(p, s.Environment) {
			return fmt.Errorf("%s has another tone, marker, grid or pjmedia than %s, which the runs were measured with", base, oracleFile)
		}
		p = r
	}
	b, err := p.Batch(string(s.Environment))
	if err != nil {
		return err
	}
	var missing []string
	for _, r := range s.Runs {
		if r.RunID == "" {
			missing = append(missing, attempt(r))
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the suite's capture is not finished: no run of %s", strings.Join(missing, ", "))
	}
	var runs []calib.Run
	var noisy []string
	byID := map[string]calib.Run{}
	for _, r := range s.Runs {
		cr, err := calib.ReadRun(filepath.Join(dir, string(r.RunID)))
		if err != nil {
			return fmt.Errorf("%s: %w", r.RunID, err)
		}
		runs, byID[string(r.RunID)] = append(runs, cr), cr
		left := slices.ContainsFunc(cr.Reasons, func(s string) bool {
			k := judge.KeyOf(s)
			return k == judge.PreconditionHostLoad || k == judge.ExecutionUAFrameLoss || k == judge.ExecutionRecorderOverrun || k == judge.LimitInjectionWidth
		})
		if len(r.Reruns) >= frameLossReruns && left {
			noisy = append(noisy, attempt(r))
		}
	}
	if len(noisy) > 0 {
		return fmt.Errorf("the runner is too noisy: lost frames, a recorder overrun, a block over its width limit or the load gate left out each of the %d runs of %s", frameLossReruns+1, strings.Join(noisy, ", "))
	}
	b, stops := calib.Compose(b, s.ID, runs)
	cand, more := calib.Candidate(p, b, s.ID, runs)
	stops = append(stops, more...)
	if b, err = cand.Batch(string(s.Environment)); err != nil {
		return err
	}
	stops = append(stops, selfTestStops(s.Environment, b)...)
	if len(stops) > 0 {
		return fmt.Errorf("no candidate: %s", strings.Join(stops, "; "))
	}
	return calib.Write(out, cand, b.Name, byID)
}

// revise returns base, of sha256 sum, set to take the batch of env, its
// own or that of file, the suite's oracle: as the next revision of an
// approved base, or with that batch alone.
func revise(base oracle.Params, sum string, file oracle.Params, env string) (oracle.Params, error) {
	b, err := base.Batch(env)
	if err != nil {
		if b, err = file.Batch(env); err != nil {
			return oracle.Params{}, err
		}
		base.Batches = append(slices.Clone(base.Batches), b)
	}
	if _, ok := oracle.Approved[sum]; ok {
		base.Revision, base.PreviousSHA256, base.Changed = base.Revision+1, sum, []string{b.Name}
		return base, nil
	}
	base.Batches, base.Changed = []oracle.Batch{b}, []string{"top-level", b.Name}
	return base, nil
}

// selfTestStops returns why the self-tests of b, a candidate batch of
// env, do not come to their declared outcomes.
func selfTestStops(env runjson.Environment, b oracle.Batch) []string {
	items := baseline.Items(env)
	var stops []string
	for _, st := range calib.SelfTests(b) {
		i := slices.IndexFunc(items, func(it baseline.Item) bool { return it.CaseID == st.CaseID && it.Variant == st.Variant })
		if i < 0 {
			stops = append(stops, fmt.Sprintf("self-test %s %s: no item in %s", st.CaseID, st.Variant, env))
			continue
		}
		if o, why := baseline.Outcome(items[i], baseline.Seen{Judgments: st.Judgments, Premises: items[i].Premises}); !o.Holds {
			stops = append(stops, fmt.Sprintf("self-test %s %s: %s", st.CaseID, st.Variant, why))
		}
	}
	return stops
}

// pjmediaValues returns the pjmedia settings of p's batch of env without
// the source lines they cite.
func pjmediaValues(p oracle.Params, env runjson.Environment) oracle.Pjmedia {
	// Without a batch of env, the top level applies.
	b, _ := p.Batch(string(env))
	m := p.BatchPjmedia(b)
	for _, v := range []*oracle.Sourced{&m.JBMaxMs, &m.JBInitFrames, &m.JBMinPreFrames, &m.JBMaxPreFrames,
		&m.FrameMs, &m.PLCMaxMs, &m.WSOLADelayMs, &m.WSOLAMaxExpandMs, &m.BridgePtimeMs} {
		v.Source = ""
	}
	m.JBDiscard.Source = ""
	return m
}

// attempt names the item and attempt of run r.
func attempt(r suite.Run) string {
	return strings.Join(strings.Fields(fmt.Sprintf("%s %s attempt %d", r.CaseID, r.Variant, r.Attempt)), " ")
}
