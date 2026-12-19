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

package g0a

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// RunCheck is the smoke check called run: the error of RunM01 joined with
// the problems its session recorded.
func RunCheck(runErr error, s Session) Check {
	errs := []error{runErr}
	for _, p := range s.Problems {
		errs = append(errs, errors.New(p))
	}
	return Check{Name: "run", Err: errors.Join(errs...)}
}

// EvidenceProblems says what the record of a G0a run lacks that run.json
// requires of a run whose run check is ok; Evidence leaves out a record it
// could not fill. They are problems of the run.
func EvidenceProblems(r runjson.Run) []string {
	var p []string
	if len(r.UAs) == 0 {
		p = append(p, "evidence: no UA record")
	}
	for _, ua := range r.UAs {
		if ua.WAV == "" || ua.Stdout == "" || ua.WAVPoll == "" {
			p = append(p, fmt.Sprintf("evidence: %s left no recording, stdout or polls", ua.Name))
		}
	}
	if len(r.Captures) == 0 {
		p = append(p, "evidence: no capture record: the capture, its stderr or a promisc reading is missing")
	}
	if r.Kamailio == nil {
		p = append(p, "evidence: no Kamailio record: a setting was not read, or a config file is missing")
	}
	return p
}

// SmokeChecks are checks as run.json records them, one line each, as
// WriteReport writes them.
func SmokeChecks(checks []Check) []runjson.SmokeCheck {
	var out []runjson.SmokeCheck
	for _, c := range checks {
		s := runjson.SmokeCheck{Name: c.Name, OK: c.Err == nil, Detail: c.Detail}
		if c.Err != nil {
			s.Error = runjson.Line(c.Err.Error())
		}
		out = append(out, s)
	}
	return out
}

// WriteRunJSON writes r, which must be valid once its judgments' maintenance
// windows are set, to dir/run.json, and reads the file back: what it
// holds must encode to the same bytes, or it would not stand for r.
func WriteRunJSON(dir string, r runjson.Run) error {
	r.Judgments = slices.Clone(r.Judgments)
	runjson.SetWindows(&r)
	var b bytes.Buffer
	if err := r.Encode(&b); err != nil {
		return err
	}
	name, tmp := filepath.Join(dir, "run.json"), filepath.Join(dir, "run.json.tmp")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(b.Bytes())
	if err = errors.Join(err, f.Sync(), f.Close()); err == nil {
		err = os.Rename(tmp, name)
	}
	if err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	// Not reflect.DeepEqual: zones, monotonic readings and nil against
	// empty slices differ without changing the file.
	var again bytes.Buffer
	if f, err = os.Open(name); err == nil {
		var back runjson.Run
		back, err = runjson.Decode(f)
		err = errors.Join(err, f.Close())
		if err == nil {
			err = back.Encode(&again)
		}
	}
	if err == nil && !bytes.Equal(again.Bytes(), b.Bytes()) {
		err = errors.New("does not read back to the bytes written")
	}
	if err != nil {
		return errors.Join(fmt.Errorf("run.json: %w", err), os.Remove(name))
	}
	return nil
}

// Judgment returns j as run.json records it.
func Judgment(j judge.Judgment) runjson.Judgment {
	r := runjson.Judgment{ID: runjson.ID(j.ID), Kind: runjson.JudgmentKind(j.Kind), Result: runjson.JudgmentResult(j.Result),
		EvidenceFrom: optional(utc(j.EvidenceFrom)), EvidenceTo: optional(utc(j.EvidenceTo)), InEventUncertainty: j.InEventUncertainty}
	if d := j.Direction; d != (judge.Direction{}) {
		r.Direction = &runjson.DirectionKey{CallID: d.CallID, From: runjson.Name(d.From), To: runjson.Name(d.To)}
	}
	for _, n := range j.Reasons {
		r.Reasons = append(r.Reasons, runjson.Reason(n))
	}
	for _, id := range j.Evidence {
		r.Evidence = append(r.Evidence, runjson.ID(id))
	}
	r.MaintenanceSensitive = runjson.Sensitive(r)
	return r
}
