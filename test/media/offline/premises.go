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

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// premises returns the premises that the run in dir reached and that its
// run.json r and its UAs' out directories show: the captures' health,
// what a pjsua wrapper logged and a recording with no frames. A file
// missing shows nothing.
func premises(dir string, r runjson.Run) []baseline.Premise {
	var out []baseline.Premise
	if p, ok := captures(r.CaptureHealth); ok {
		out = append(out, p)
	}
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
