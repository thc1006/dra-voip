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

package calib

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/oracle"
)

// The files a calibration writes: the candidate and its summary.
const (
	CandidateFile = "oracle-v1.json"
	SummaryFile   = "calibration-summary.md"
)

// Write writes p, a candidate, to dir's CandidateFile, and the summary of
// its batch name to SummaryFile: where each value comes from, the anchor
// gaps, the load and the runs left out, by run ID. The same input writes
// the same bytes. It writes nothing when p's Check finds a problem.
func Write(dir string, p oracle.Params, name string, runs map[string]Run) error {
	i := slices.IndexFunc(p.Batches, func(b oracle.Batch) bool { return b.Name == name })
	if i < 0 {
		return fmt.Errorf("calib: no batch named %s", name)
	}
	if problems := p.Check(); len(problems) > 0 {
		return fmt.Errorf("calib: the candidate does not pass its check: %s", strings.Join(problems, "; "))
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return fmt.Errorf("calib: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, CandidateFile), append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, SummaryFile), []byte(summary(p, p.Batches[i], runs)), 0o644)
}

func summary(p oracle.Params, b oracle.Batch, runs map[string]Run) string {
	var s strings.Builder
	var out []string
	for _, id := range slices.Sorted(maps.Keys(runs)) {
		if r := runs[id]; !r.Included {
			out = append(out, row(id, r.Variant, strings.Join(r.Reasons, "; ")))
		}
	}
	fmt.Fprintf(&s, "# Calibration of batch %s\n\n", b.Name)
	fmt.Fprintf(&s, "Environments: %s. Host state: ctRules %t, natChain %t. Runs: %d, %d left out.\n",
		strings.Join(b.Environments, ", "), b.HostState.CTRules, b.HostState.NATChain, len(runs), len(out))

	s.WriteString("\n## Where each value comes from\n\n")
	s.WriteString(row("Key", "Class", "Data", "Statistic", "Margin") + row("---", "---", "---", "---", "---"))
	for _, v := range p.Provenance {
		s.WriteString(row(v.Key, v.Class, v.Data, v.Statistic, v.Margin))
	}
	for _, v := range b.Provenance {
		s.WriteString(row(b.Name+": "+v.Key, v.Class, v.Data, v.Statistic, v.Margin))
	}

	s.WriteString("\n## Anchor gaps\n\n")
	s.WriteString(row("Calls", "Threshold (ms)", "Largest gap (ms)", "Runs the clean threshold alone voids") + row("---", "---", "---", "---"))
	g := b.AnchorGapMs
	for _, c := range []struct {
		name string
		gap  oracle.AnchorGap
	}{{"clean", g.Clean}, {"port-block", g.PortBlock}, {"stop-relay", g.StopRelay}} {
		s.WriteString(row(c.name, fmt.Sprint(c.gap.ThresholdMs), fmt.Sprint(c.gap.MaxMs), fmt.Sprint(c.gap.CleanOnlyVoids)))
	}

	s.WriteString("\n## Load at the start of the runs\n\n")
	s.WriteString(row("Measure", "Lowest", "Highest") + row("---", "---", "---"))
	for _, l := range []struct {
		name string
		v    oracle.Interval
	}{{"CPU pressure, some avg10", b.Load.CPUSomeAvg10}, {"Load average, 1 min", b.Load.LoadAvg1}, {"Containers", b.Load.Containers}} {
		s.WriteString(row(l.name, fmt.Sprint(l.v.Lo), fmt.Sprint(l.v.Hi)))
	}

	s.WriteString("\n## Runs left out\n\n")
	if len(out) == 0 {
		s.WriteString("None.\n")
		return s.String()
	}
	s.WriteString(row("Run", "Variant", "Reasons") + row("---", "---", "---"))
	for _, r := range out {
		s.WriteString(r)
	}
	return s.String()
}

// WithMethod2 returns p with method 2's thresholds from m, the markers
// labeled by generator g, and where each comes from. The residual
// tolerance in m is the largest residual times 1.5 plus m.Floor, the
// residual's resolution from ResidualFloor.
func WithMethod2(p oracle.Params, m Method2, g oracle.Generator) oracle.Params {
	t := m.Thresholds
	g.Labels = m.Markers
	p.Method2 = oracle.Method2{Enabled: t.Enabled, Correlation: t.MinCorr, SecondPeakGap: t.MinGap, ResidualTol: t.MaxResidual, Generator: g}
	data := fmt.Sprintf("%d markers labeled by %s, path %s", m.Markers, g.Version, strings.Join(g.Path, ", "))
	from := map[string][2]string{
		"method2.correlation":   {fmt.Sprintf("midpoint of the lowest correct %g and the highest wrong %g", m.MinCorrect, m.MaxWrong), "none"},
		"method2.secondPeakGap": {fmt.Sprintf("half the smallest margin of correct over wrong, %g", m.MinMargin), "none"},
		"method2.residualTol":   {fmt.Sprintf("largest residual %g", m.MaxResidual), fmt.Sprintf("x1.5 plus %g, the residual's resolution for a marker played at half its amplitude or more, with no gain before PCMU encoding", m.Floor)},
	}
	if !t.Enabled {
		why := fmt.Sprintf("method 2 disabled: %d markers, at least %d needed", m.Markers, MinLabeled)
		if m.Markers >= MinLabeled {
			why = fmt.Sprintf("method 2 disabled: the lowest correct %g is not above the highest wrong %g", m.MinCorrect, m.MaxWrong)
		}
		for k := range from {
			from[k] = [2]string{why, "none"}
		}
	}
	p.Provenance = slices.Clone(p.Provenance)
	for i, v := range p.Provenance {
		if f, ok := from[v.Key]; ok {
			p.Provenance[i] = oracle.Provenance{Key: v.Key, Class: v.Class, Data: data, Statistic: f[0], Margin: f[1]}
		}
	}
	return p
}

// row is a Markdown table row of cells, with any | escaped.
func row(cells ...string) string {
	for i, c := range cells {
		cells[i] = strings.ReplaceAll(c, "|", `\|`)
	}
	return "| " + strings.Join(cells, " | ") + " |\n"
}
