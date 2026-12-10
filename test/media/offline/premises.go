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

package offline

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// premises returns the premises that the run in dir reached and that its
// run.json r and its UAs' out directories show: the health hs of the
// captures the premise rests on, what the injections' observers saw, what
// a pjsua wrapper logged and a recording with no frames. end is the last
// BYE of the calls, zero if one has none, and bye the BYE of the call the
// injections cut. A file missing shows nothing.
func premises(dir string, r runjson.Run, hs []runjson.CaptureHealth, end, bye time.Time) []baseline.Premise {
	var out []baseline.Premise
	if p, ok := captures(hs); ok {
		out = append(out, p)
	}
	out = append(out, injected(r.Injections, end, bye)...)
	var kill, stopCont, noFrames bool
	for _, ua := range r.UAs {
		b, _ := os.ReadFile(filepath.Join(dir, string(ua.Name), "out", "wrapper.log"))
		words := map[string]bool{}
		for l := range strings.Lines(string(b)) {
			if f := strings.Fields(l); len(f) >= 3 {
				words[f[2]] = true
			}
		}
		kill = kill || words["KILL"]
		stopCont = stopCont || words["STOP"] && words["CONT"]
		_, s, err := wav.Read(filepath.Join(dir, string(ua.Name), "out", "rec.wav"))
		noFrames = noFrames || err == nil && len(s) == 0
	}
	if kill {
		out = append(out, baseline.PremiseWrapperKill)
	}
	if stopCont {
		out = append(out, baseline.PremiseStopAndCont)
	}
	if noFrames {
		out = append(out, baseline.PremiseNoFrames)
	}
	return out
}

// captures returns the capture premise hs reach, if every capture point
// was ready, stopped cleanly and dropped nothing: complete when the
// control traffic has no gap after the connect, or complete by markers
// when there is none and a marker was seen on each side.
func captures(hs []runjson.CaptureHealth) (baseline.Premise, bool) {
	if len(hs) == 0 {
		return "", false
	}
	p := baseline.PremiseCapture
	for _, h := range hs {
		if !h.Ready.OK || !h.Stop.OK || !h.Drops.OK {
			return "", false
		}
		c := h.Continuity
		if c.Control != "" {
			if len(c.Gaps) > 0 {
				return "", false
			}
			continue
		}
		p = baseline.PremiseCaptureByMarkers
		for _, side := range []runjson.MarkerSide{"before", "after"} {
			if !slices.ContainsFunc(c.Markers, func(m runjson.Marker) bool { return m.Side == side && m.SeenAt != nil }) {
				return "", false
			}
		}
	}
	return p, true
}

// injected returns the premises the observers of injections saw: pidwatch
// saw the relay exit before bye, so the stop cut the call, or still
// running after end with the runtime showing no exit either, nftclock
// loaded T5's rule at 3 s, its counter went up, and it loaded the second
// rule too. Another injection not observed shows nothing.
func injected(injections []runjson.Injection, end, bye time.Time) []baseline.Premise {
	var out []baseline.Premise
	seen := func(kind runjson.InjectionKind, observer string) *runjson.Injection {
		for i, in := range injections {
			if in.Kind == kind && in.Observer == observer && in.Observed {
				return &injections[i]
			}
		}
		return nil
	}
	if in := seen("stop-relay", "pidwatch"); in != nil && in.EMax != nil && in.EMax.Before(bye) {
		out = append(out, baseline.PremisePidwatchExit)
	}
	for _, in := range injections {
		// pidwatch watches from before the calls; EMin of a stop it did
		// not see is when it last saw the relay run.
		watched := in.Kind == "stop-relay" && in.Observer == "pidwatch" && !in.Observed && in.EMin != nil && !end.IsZero() && !in.EMin.Before(end)
		// A died event or an accepted FinishedAt says pidwatch missed the exit.
		exited := in.DiedEvent != nil && *in.DiedEvent || in.FinishedAt != nil && in.FinishedAt.Accepted
		if watched && !exited {
			out = append(out, baseline.PremisePidwatchRunning)
		}
	}
	pre := seen("pre-block", "nftclock")
	if pre == nil {
		return out
	}
	out = append(out, baseline.PremisePreBlockLoad)
	if c := pre.NFTCounter; c != nil && c.After > c.Before {
		out = append(out, baseline.PremisePreBlockCounter)
	}
	if seen("port-block", "nftclock") != nil {
		out = append(out, baseline.PremiseBothLoads)
	}
	return out
}
