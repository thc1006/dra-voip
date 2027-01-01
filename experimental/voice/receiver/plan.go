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

package receiver

import (
	"errors"
	"fmt"
	"slices"

	"github.com/thc1006/dra-voip/internal/files"
)

// A turn is a window of the recording and the one tone that belongs there, or
// silence. Start, End and Cut are samples from the start of the recording.
type turn struct {
	Start  int    `json:"start"`
	End    int    `json:"end"`
	Expect string `json:"expect"`
	Frames int    `json:"frames"`
	Cut    *int   `json:"cut,omitempty"` // when the caller interrupted
}

type plan struct {
	Turns []turn `json:"turns"`
}

// parsePlan reads the windows, which follow one another from sample 0. Each
// tone may be expected once, else a late one could pass for the next.
func parsePlan(b []byte) (plan, error) {
	var p plan
	if err := files.DecodeStrict(b, &p); err != nil {
		return p, err
	}
	if len(p.Turns) == 0 {
		return p, errors.New("no turns")
	}
	end, used := 0, map[string]bool{}
	for i, t := range p.Turns {
		if err := t.check(end); err != nil {
			return p, fmt.Errorf("turn %d: %w", i+1, err)
		}
		if t.Expect != silence && used[t.Expect] {
			return p, fmt.Errorf("turn %d: %s is expected twice", i+1, t.Expect)
		}
		end, used[t.Expect] = t.End, true
	}
	return p, nil
}

func (t turn) check(start int) error {
	switch {
	case t.Start != start || t.End <= t.Start || t.End%frame != 0:
		return fmt.Errorf("window %d to %d, want whole frames of %d samples from %d on", t.Start, t.End, frame, start)
	case t.Expect == silence:
		if t.Frames != 0 || t.Cut != nil {
			return errors.New("silence has no frames and no cut")
		}
		return nil
	case !slices.ContainsFunc(tones, func(o *tone) bool { return o.name == t.Expect }):
		return fmt.Errorf("unknown tone %q", t.Expect)
	case t.Frames < 1 || t.Frames > (t.End-t.Start)/frame:
		return fmt.Errorf("%d frames do not fit the window", t.Frames)
	case t.Cut != nil && (*t.Cut < t.Start+t.Frames*frame || *t.Cut > t.End):
		return fmt.Errorf("cut at %d, want it after %d frames and in the window", *t.Cut, t.Frames)
	}
	return nil
}
