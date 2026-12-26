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
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Observation is a finding of a G1 case: a judgment without a call
// direction. Evidence are the IDs of the files it was judged from.
type Observation struct {
	Kind     string                 `json:"kind"`
	Result   runjson.JudgmentResult `json:"result"`
	Reasons  []runjson.Reason       `json:"reasons,omitempty"`
	Evidence []runjson.ID           `json:"evidence,omitempty"`
}

// check collects why an observation of kind fails or is void.
type check struct {
	kind        string
	fails, void []runjson.Reason
}

func (c *check) fail(format string, args ...any) {
	c.fails = append(c.fails, runjson.Reason(fmt.Sprintf("acceptance-limit/%s: ", c.kind)+fmt.Sprintf(format, args...)))
}

// voidf voids the observation; category says why, as in a run.json reason.
func (c *check) voidf(category, format string, args ...any) {
	c.void = append(c.void, runjson.Reason(fmt.Sprintf("%s/%s: ", category, c.kind)+fmt.Sprintf(format, args...)))
}

// covers reports whether record goes on to at, when the node was last
// looked at, and voids c if not. A log can come back without its end, and
// that leaves no gap in the numbers.
func (c *check) covers(record []events.Event, at time.Time) bool {
	var end time.Time
	if n := len(record); n > 0 {
		end = time.Unix(0, record[n-1].Realtime)
	}
	if at.IsZero() || end.Before(at) {
		c.voidf("observation-requirement", "the record ends at %s, before the last look at the node at %s",
			end.UTC().Format(time.RFC3339Nano), at.UTC().Format(time.RFC3339Nano))
		return false
	}
	return true
}

// unanswered judges claim uid, none of whose Unprepares was answered by
// last, when the node was last looked at. dra-voip-node records an
// Unprepare as it takes it: one that it took returnTime before last fails
// c, and a later one, or none, voids it.
func (c *check) unanswered(record []events.Event, uid string, last time.Time) {
	i := slices.IndexFunc(record, func(e events.Event) bool {
		var d struct{ Claims []string }
		return e.Kind == "unprepare" && json.Unmarshal(e.Data, &d) == nil && slices.Contains(d.Claims, uid)
	})
	if i < 0 {
		c.voidf("observation-requirement", "dra-voip-node recorded no Unprepare of claim %s", uid)
		return
	}
	if !c.covers(record, last) {
		return
	}
	since := last.Sub(time.Unix(0, record[i].Realtime))
	if since < returnTime {
		c.voidf("observation-requirement", "the Unprepare of claim %s came %s before the last look at the node, and has %s to be answered", uid, since, returnTime)
		return
	}
	c.fail("the Unprepare of claim %s was not answered in %s", uid, since)
}

// gone reports whether err, from kubectl's read of the object name, is
// its NotFound. Any other error is returned: the object was not seen.
func gone(err error, name string) (bool, error) {
	if err != nil && strings.Contains(err.Error(), "(NotFound)") && strings.Contains(err.Error(), fmt.Sprintf("%q not found", name)) {
		return true, nil
	}
	return false, err
}

// kubeletMissesPod reports whether err, from kubectl logs, is kubelet's
// NotFound for a Pod it does not know yet, as just after its restart.
func kubeletMissesPod(err error) bool {
	return err != nil && strings.Contains(err.Error(), "(NotFound): the server could not find the requested resource ( pods/log ")
}

// testedAbsent reports whether out and err, from a shell on a node that
// ran test -e "$1" || echo absent, say nothing is at the path. Any error
// is returned: the shell may not have run.
func testedAbsent(out []byte, err error) (bool, error) {
	return err == nil && string(out) == "absent\n", err
}

// done fails the observation if anything failed, else voids it if
// anything was void.
func (c *check) done(evidence ...runjson.ID) Observation {
	o := Observation{Kind: c.kind, Result: "holds", Evidence: evidence}
	switch {
	case len(c.fails) > 0:
		o.Result, o.Reasons = "fail", append(c.fails, c.void...)
	case len(c.void) > 0:
		o.Result, o.Reasons = "void", c.void
	}
	return o
}

// NewObservation returns, as a check would, the observation of kind
// that fails for each of fails and is void for each of voids.
func NewObservation(kind string, fails, voids []string) Observation {
	c := check{kind: kind}
	for _, f := range fails {
		c.fail("%s", f)
	}
	for _, v := range voids {
		c.voidf("observation-requirement", "%s", v)
	}
	return c.done()
}
