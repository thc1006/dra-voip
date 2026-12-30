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

package m04

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// judgeCall is g1.JudgeCall; tests replace it, since it analyzes a call's
// captures.
var judgeCall = g1.JudgeCall

// readPurpose sets r's Purpose and Oracle from run.json, which kind's driver
// does not write.
func (r *Run) readPurpose() error {
	var run struct {
		Purpose runjson.Purpose `json:"purpose"`
		Oracle  bool            `json:"oracle"`
	}
	if err := g2.ReadJSON(r.Dir, "run.json", &run); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	r.Purpose, r.Oracle = run.Purpose, run.Oracle || run.Purpose == "formal"
	return nil
}

// known returns ErrVoid when run.json is lost: it gives no purpose, but the
// lab's g2_call left call-a.exit or call-a.log.
func (r Run) known() error {
	lab, _ := filepath.Glob(filepath.Join(r.Dir, "call-a.*"))
	if r.Purpose == "" && len(lab) > 0 {
		return fmt.Errorf("a lab run without a purpose in run.json: %w", ErrVoid)
	}
	return nil
}

// listens reports whether the judge makes its strict checks of the
// recordings, Heard and Steady. It does not when the oracle judges the calls,
// nor in a lab run that lost its run.json, which m04-purpose voids.
func (r Run) listens() bool { return !r.Oracle && r.known() == nil }

// guards returns an error for the guard lines of g2.cfg and the 403 replies
// in Kamailio's logs in dir, those from before a restart too. It does not
// report a log that cannot be counted: m04-g2-record does, in a run that the
// oracle judges.
func guards(dir string) error {
	files, _ := filepath.Glob(filepath.Join(dir, "previous", "kamailio-*-kamailio-*.log*"))
	var logs [][]byte
	for _, f := range append(files, filepath.Join(dir, "summary", "kamailio-kamailio.log")) {
		b, _ := os.ReadFile(f)
		logs = append(logs, b)
	}
	lines, forbidden, _ := g1.CountGuards(logs...)
	return g1.Guards(lines, forbidden)
}

// hears returns an error unless both sides of call c in dir heard each
// other, or listens is false.
func (r Run) hears(dir string, c g0a.Call) error {
	if !r.listens() {
		return nil
	}
	return g2.Heard(dir, topology.G0a(), c)
}

// Judged returns an error unless G0's oracle passes the call name, a run of
// r's purpose, whose run.json gets rec. A call that it cannot judge is
// ErrVoid, but a formal one that failed fails without rec or a snapshot too,
// unless a UA of it crashed.
func (r Run) Judged(name string, rec *runjson.G2) error {
	call, err := judgeCall(r.Dir, name, rec)
	if call.Purpose == r.Purpose && call.Verdict != nil && call.Verdict.Value == "FAIL" {
		if why := uaCrashed(filepath.Join(r.Dir, name), call); why != "" {
			return fmt.Errorf("%s: %w", why, ErrVoid)
		}
	}
	switch {
	case err != nil && r.Purpose == "formal" && call.Purpose == r.Purpose && call.Verdict != nil && call.Verdict.Value == "FAIL":
		return fmt.Errorf("failed: %q; its record is not whole: %v", call.Verdict.Reasons, err)
	case err != nil:
		return fmt.Errorf("not judged: %w: %w", err, ErrVoid)
	case call.Purpose != r.Purpose:
		return fmt.Errorf("a %s run, want %s: %w", call.Purpose, r.Purpose, ErrVoid)
	case len(call.NotStarted) > 0:
		return fmt.Errorf("not started: %q: %w", call.NotStarted, ErrVoid)
	case call.Verdict.Value == "FAIL":
		return fmt.Errorf("failed: %q", call.Verdict.Reasons)
	case call.Verdict.Value != "PASS":
		return fmt.Errorf("%s: %q: %w", call.Verdict.Value, call.Verdict.Reasons, ErrVoid)
	}
	return nil
}
