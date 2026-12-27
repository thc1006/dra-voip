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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/anchors"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// premises returns the premises that the run in dir reached and that its
// run.json r and its UAs' out directories show: the health hs of the
// captures the premise rests on, what the injections' observers saw, what
// a pjsua wrapper logged and a recording with no frames. end is the last
// BYE of the calls, zero if one has none, and bye the BYE of the call the
// injections cut. checked is the span the anchors of each UA's recording
// check around an injection. A file missing shows nothing. It also says
// why a premise it knows of was not reached.
func premises(dir string, r runjson.Run, hs []runjson.CaptureHealth, end, bye time.Time, checked map[string]anchors.Span) ([]baseline.Premise, map[baseline.Premise]string) {
	var out []baseline.Premise
	missed := map[baseline.Premise]string{}
	if p, ok := captures(hs); ok {
		out = append(out, p)
	}
	out = append(out, injected(r.Injections, end, bye)...)
	var kill, stopCont, noFrames, inCheck bool
	for _, ua := range r.UAs {
		b, _ := os.ReadFile(filepath.Join(dir, string(ua.Name), "out", "wrapper.log"))
		words := map[string][]string{}
		for l := range strings.Lines(string(b)) {
			if f := strings.Fields(l); len(f) >= 3 {
				words[f[2]] = f
			}
		}
		kill = kill || words["KILL"] != nil
		if stop, cont := words["STOP"], words["CONT"]; stop != nil && cont != nil {
			stopCont = true
			span, ok := checked[string(ua.Name)]
			in, why := pauseInCheck(stop[0], cont[1], span, ok)
			inCheck = inCheck || in
			if !in {
				missed[baseline.PremisePauseInCheck] = string(ua.Name) + ": " + why
			}
		}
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
	if inCheck {
		out = append(out, baseline.PremisePauseInCheck)
		delete(missed, baseline.PremisePauseInCheck)
	}
	return out, missed
}

// pauseInCheck says whether a pause of pjsua, from the start of its
// wrapper's STOP to the end of its CONT, epoch seconds as the wrapper logs
// them, lies in span, the span the anchors of its recording check, and
// why not. ok is false when no span was checked.
func pauseInCheck(stop, cont string, span anchors.Span, ok bool) (bool, string) {
	from, err := WrapperTime(stop)
	to, cerr := WrapperTime(cont)
	switch {
	case errors.Join(err, cerr) != nil:
		return false, errors.Join(err, cerr).Error()
	case !ok:
		return false, "no span the anchors check around an injection"
	}
	lo, hi := time.Unix(0, span.Lower).UTC(), time.Unix(0, span.Upper).UTC()
	if from.Before(lo) || to.After(hi) {
		return false, fmt.Sprintf("the pause from %s to %s is not inside the anchors' check from %s to %s",
			from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano), lo.Format(time.RFC3339Nano), hi.Format(time.RFC3339Nano))
	}
	return true, ""
}

// WrapperTime reads a time the pjsua wrapper logs, bash's EPOCHREALTIME:
// seconds, a dot and microseconds.
func WrapperTime(s string) (time.Time, error) {
	sec, usec, ok := strings.Cut(s, ".")
	n, err := strconv.ParseInt(sec, 10, 64)
	u, uerr := strconv.ParseInt(usec, 10, 64)
	if !ok || len(usec) != 6 || errors.Join(err, uerr) != nil {
		return time.Time{}, fmt.Errorf("wrapper time %q", s)
	}
	return time.Unix(n, u*1000).UTC(), nil
}

// captures returns the capture premise hs reach, if every capture point
// was ready, stopped cleanly and dropped nothing: complete when the
// control traffic has no gap after a known connect, or complete by markers
// when there is none and a marker was seen on each side.
func captures(hs []runjson.CaptureHealth) (baseline.Premise, bool) {
	if len(hs) == 0 {
		return "", false
	}
	p := baseline.PremiseCapture
	for _, h := range hs {
		if !h.Ready.OK || !h.Stop.OK || !h.Drops.OK || gapsUnknown(h) {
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
