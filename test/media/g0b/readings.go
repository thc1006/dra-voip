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

package g0b

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/anchors"
	"github.com/thc1006/dra-voip/test/media/clock"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// readings are the VM readings of a run, on each VM's clock: the start
// and end of each poll of each UA's recording, and the ends of each
// injection a tool timed on a VM. The UA wrapper writes no other reading
// yet.
func readings(rc RunContext, l lab.Lab, c g0a.Call) ([]Reading, error) {
	var out []Reading
	b, err := os.ReadFile(filepath.Join(rc.Dir, injectionsFile))
	var ins []runjson.Injection
	if err == nil {
		err = json.Unmarshal(b, &ins)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, in := range ins {
		for _, t := range []*time.Time{in.EMin, in.EMax} {
			if in.Host != lab.HostRole && t != nil {
				out = append(out, Reading{VM: string(in.Host), Source: string(in.Observer), At: VMNS(t.UnixNano())})
			}
		}
	}
	for _, ua := range []string{c.Caller, c.Callee} {
		vm, err := l.HostOf(ua)
		if err != nil {
			return nil, err
		}
		b, err := os.ReadFile(filepath.Join(rc.Dir, ua, "out", "wavpoll.txt"))
		var reads []anchors.Read
		if err == nil {
			reads, err = anchors.ParsePoll(bytes.NewReader(b))
		}
		if err != nil {
			return out, fmt.Errorf("%s: %w", ua, err)
		}
		for _, r := range reads {
			out = append(out, Reading{VM: vm.Name, Source: "wavpoll", At: VMNS(r.Start)}, Reading{VM: vm.Name, Source: "wavpoll", At: VMNS(r.End)})
		}
	}
	return out, nil
}

// stepped reports whether chronyd's messages show a step.
func stepped(msgs []string) bool {
	ok, err := clock.Stepped(strings.NewReader(strings.Join(msgs, "\n") + "\n"))
	return ok || err != nil
}

// summaries sums up each clock VM's probe record over the run's readings.
// Steps chronyd logged and domain events are judged apart.
func summaries(rc RunContext, s *Session) map[string]clock.Summary {
	out := map[string]clock.Summary{}
	for _, vm := range rc.Sets.Clock {
		rec, err := readRecord(probeFile(rc, vm))
		if err != nil {
			out[vm] = clock.Summary{}
			continue
		}
		in := clock.SummaryInput{R: lab.BuildRateBound, LimitMs: float64(lab.BuildEpsilonMax) / 1e6, Clocksource: s.Gates.VMs[vm].Clocksource}
		if i := slices.IndexFunc(s.PreRun, func(p PreRunResult) bool { return p.VM == vm }); i >= 0 {
			in.PreRunFrom, in.PreRunTo = int64(s.PreRun[i].From), int64(s.PreRun[i].To)
		}
		for _, r := range s.Readings {
			if r.VM == vm {
				in.Readings = append(in.Readings, int64(r.At))
			}
		}
		out[vm] = clock.Summarize(rec, in)
	}
	return out
}
