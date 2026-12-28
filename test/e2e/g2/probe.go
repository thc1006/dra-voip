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

package g2

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/thc1006/dra-voip/test/media/sipua"
)

// readProbe returns an error unless b, what sipua.Probe wrote, has a 503
// with reason first and then no other answer but the 486 of an INVITE that
// got through, and from the first INVITE answered on, each has its line and
// an answer. It returns the first answer, how many INVITEs before that one
// got none, and when the other answer came, zero if none did.
func readProbe(b []byte, reason string) (first sipua.Answer, silent int, through time.Time, err error) {
	var last, lines, early int
	var errs []error
	for l := range bytes.Lines(b) {
		var a sipua.Answer
		if err := json.Unmarshal(l, &a); err != nil {
			return first, 0, through, errors.Join(append(errs, fmt.Errorf("setup: probe.jsonl: %w", err))...)
		}
		if first.N == 0 {
			first = a
		}
		if a.N >= first.N {
			last, lines = max(last, a.N), lines+1
		} else {
			early++
		}
		refused := a.Status == 503 && a.Reason == reason
		switch {
		case a.Status == 0:
			errs = append(errs, fmt.Errorf("the INVITE sent at %s got no answer", a.Sent.Format("15:04:05.000")))
		case a.N == first.N && !refused:
			errs = append(errs, fmt.Errorf("the first answer, at %s, was %d %s, want 503 %s", a.At.Format(time.TimeOnly), a.Status, a.Reason, reason))
			through = a.At
		case refused:
		default:
			if through.IsZero() {
				through = a.At
			}
			if a.Status != 486 {
				errs = append(errs, fmt.Errorf("an INVITE that got no 503 %s got %d %s at %s, want the callee's 486", reason, a.Status, a.Reason, a.At.Format("15:04:05.000")))
			}
		}
	}
	if first.N == 0 || lines != last-first.N+1 {
		errs = append(errs, fmt.Errorf("setup: probe.jsonl has %d of the INVITEs %d to %d", lines, first.N, last))
	} else if through.IsZero() {
		errs = append(errs, errors.New("no INVITE got through"))
	}
	return first, max(first.N-1-early, 0), through, errors.Join(errs...)
}
