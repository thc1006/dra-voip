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

package runjson

// captureHealth checks that each capture has one health entry. G0a smoke
// runs may still leave it out.
func (c *checker) captureHealth(r *Run) {
	if len(r.NotStarted) > 0 && len(r.CaptureHealth) > 0 {
		c.add("captureHealth", "must be empty for a run that did not start (notStarted)")
	}
	ids := setOf(r.Captures, func(cp Capture) ID { return cp.ID })
	seen := map[ID]bool{}
	for i, h := range r.CaptureHealth {
		p := index("captureHealth", i)
		switch {
		case !ids[h.Capture]:
			c.add(join(p, "capture"), "%s is not in captures", h.Capture)
		case dup(seen, h.Capture):
			c.add(join(p, "capture"), "%s is listed twice", h.Capture)
		}
	}
	need := len(r.CaptureHealth) > 0 || len(r.NotStarted) == 0 && !r.failed("run") && (!r.g0a() || r.Purpose != "smoke")
	for _, cp := range r.Captures {
		if need && !seen[cp.ID] {
			c.add("captureHealth", "capture %s has no entry", cp.ID)
		}
	}
}
