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
	"strings"
)

// Request is a request sent to the API server to see what admission does
// with it. Policy and Message are the ValidatingAdmissionPolicy and the
// message that should deny it, both empty when any policy may; a
// Control is one that admission should let through. Reply is the
// server's answer.
type Request struct {
	Name, Policy, Message string
	Control, Allowed      bool
	Reply                 string
}

// Rejects judges k04-admission-rejects: admission denies each request
// with its policy and message, and lets each control through. A request
// that is let through fails it. One denied otherwise, or a control that
// is denied, tested nothing and voids it.
func Rejects(requests []Request) Observation {
	c := check{kind: "k04-admission-rejects"}
	for _, r := range requests {
		denied := strings.Contains(r.Reply, fmt.Sprintf("ValidatingAdmissionPolicy '%s", r.Policy)) &&
			strings.Contains(r.Reply, "denied request: "+r.Message)
		switch {
		case r.Control && !r.Allowed:
			c.voidf("precondition", "the control %s was not allowed: %s", r.Name, r.Reply)
		case !r.Control && r.Allowed:
			c.fail("admission allowed %s", r.Name)
		case !r.Control && !denied:
			c.voidf("precondition", "%s was refused, but not by %q with %q: %s", r.Name, r.Policy, r.Message, r.Reply)
		}
	}
	if len(requests) == 0 {
		c.voidf("observation-requirement", "no request was sent")
	}
	return c.done()
}
