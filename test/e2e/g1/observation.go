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
	"fmt"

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
