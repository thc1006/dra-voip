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

package sipua

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// A Step is one action of a scripted UA. It starts when the step before it
// has ended and, if File is set, once File exists, waiting up to Timeout.
// Action is "invite" of the Request-URI To, with Call-ID CallID if set,
// "reinvite" with the audio direction Dir, "bye", "refuse", which
// answers the next re-INVITE with Code after Delay, "answer", which sends
// the 200 to the first INVITE, held after its 180 until then or for
// Delay, "cross", which sends that 200 once a CANCEL comes, just before
// the CANCEL's own, "reject",
// which answers the first INVITE with Code, Delay after its 180, "ring",
// which answers it with a 180 only and is met by its CANCEL, or "silent",
// which answers nothing and ends after Delay. An
// invite or a reinvite with a Code is met by a final response with that
// code instead of a 2xx; such an invite, a reject, a ring or a silent is
// the only step, as no call follows it. An invite whose Cancel is "ringing" is canceled at its 180,
// and one whose Cancel is "early" at once, before any response; both
// expect 487, but a ringing one without a Code gets the 200 that crossed
// its CANCEL. One whose Cancel is "answered" is canceled at its 200,
// before the ACK. A reinvite whose Cancel is "pending" is canceled once
// Delay has passed and it has a provisional response. A refuse with Code
// 487 waits for that CANCEL. A reinvite offers audio of payload type Payload, and video
// on port Video if set; the UA sends PCMU in any case.
type Step struct {
	ID      string
	File    string
	Timeout time.Duration
	Action  string
	To      string
	CallID  string
	Cancel  string
	Dir     string
	Code    int
	Delay   time.Duration
	Payload int
	Video   int
}

// ReadScript reads a script, a JSON list of steps whose timeouts are
// written as durations, such as "10m".
func ReadScript(r io.Reader) ([]Step, error) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var in []struct {
		ID, File, Timeout, Action, To, CallID, Cancel, Dir, Delay string
		Code, Payload, Video                                      int
	}
	if err := dec.Decode(&in); err != nil {
		return nil, err
	}
	steps := make([]Step, len(in))
	for i, s := range in {
		steps[i] = Step{ID: s.ID, File: s.File, Action: s.Action, To: s.To, CallID: s.CallID, Cancel: s.Cancel, Dir: s.Dir, Code: s.Code, Payload: s.Payload, Video: s.Video}
		var err error
		if s.Timeout != "" {
			steps[i].Timeout, err = time.ParseDuration(s.Timeout)
		}
		if err == nil && s.Delay != "" {
			steps[i].Delay, err = time.ParseDuration(s.Delay)
		}
		if err == nil {
			err = check(steps[:i+1])
		}
		if err != nil {
			return nil, fmt.Errorf("step %d (%s): %w", i+1, s.ID, err)
		}
	}
	return steps, nil
}

// check returns an error when the last of steps is not one a UA can run
// after the others.
func check(steps []Step) error {
	s := steps[len(steps)-1]
	switch {
	case s.ID == "" || slices.ContainsFunc(steps[:len(steps)-1], func(o Step) bool { return o.ID == s.ID }):
		return fmt.Errorf("ID %q is empty or not unique", s.ID)
	case (s.File == "") != (s.Timeout <= 0):
		return fmt.Errorf("file %q with timeout %v", s.File, s.Timeout)
	case (s.Action == "invite") != strings.HasPrefix(s.To, "sip:"):
		return fmt.Errorf("action %q to %q", s.Action, s.To)
	case slices.Contains([]string{"invite", "answer", "cross", "reject", "ring", "silent"}, s.Action) && len(steps) > 1:
		return fmt.Errorf("%s after step 1", s.Action)
	case len(steps) > 1 && (steps[0].Action == "invite" && steps[0].Code != 0 || slices.Contains([]string{"reject", "ring", "silent"}, steps[0].Action)):
		return fmt.Errorf("%s after a step that leaves no call", s.Action)
	case s.File != "" && slices.Contains([]string{"cross", "reject", "ring", "silent"}, s.Action):
		return fmt.Errorf("%s waits for file %q", s.Action, s.File)
	case s.CallID != "" && s.Action != "invite":
		return fmt.Errorf("Call-ID %q of action %q", s.CallID, s.Action)
	case s.Cancel != "" && !slices.Contains([]string{"invite ringing 487", "invite ringing 0", "invite early 487", "invite answered 0", "reinvite pending 487"},
		fmt.Sprint(s.Action, " ", s.Cancel, " ", s.Code)):
		return fmt.Errorf("cancel %q of action %q with code %d", s.Cancel, s.Action, s.Code)
	case s.Action == "reinvite" && !slices.Contains([]string{"sendrecv", "sendonly", "recvonly", "inactive"}, s.Dir):
		return fmt.Errorf("reinvite in direction %q", s.Dir)
	case s.Action != "reinvite" && s.Dir != "":
		return fmt.Errorf("direction %q of action %q", s.Dir, s.Action)
	case (s.Action == "refuse" || s.Action == "reject") && reasons[s.Code] == "", s.Action == "reject" && s.Code == 487:
		return fmt.Errorf("refusal %d", s.Code)
	case s.Code != 0 && s.Action != "refuse" && s.Action != "reject" && (s.Action != "invite" && s.Action != "reinvite" || s.Code < 300 || s.Code > 699):
		return fmt.Errorf("code %d of action %q", s.Code, s.Action)
	case s.Delay > 0 && (s.Action == "refuse" && s.Code == 487 || s.Action == "reinvite" && s.Cancel == ""):
		return fmt.Errorf("delay %v of a %s with code %d and cancel %q", s.Delay, s.Action, s.Code, s.Cancel)
	case s.Delay < 0 || s.Delay > 0 && !slices.Contains([]string{"refuse", "reject", "silent", "answer", "reinvite"}, s.Action) || s.Delay == 0 && s.Action == "silent" || s.Delay > 0 && s.Action == "answer" && s.File != "":
		return fmt.Errorf("delay %v of action %q", s.Delay, s.Action)
	case (s.Payload != 0 || s.Video != 0) && s.Action != "reinvite":
		return fmt.Errorf("payload type %d or video port %d of action %q", s.Payload, s.Video, s.Action)
	case !slices.Contains([]int{0, 8}, s.Payload) || s.Video < 0 || s.Video > 65535:
		return fmt.Errorf("payload type %d or video port %d", s.Payload, s.Video)
	case !slices.Contains([]string{"invite", "reinvite", "bye", "refuse", "answer", "cross", "reject", "ring", "silent"}, s.Action):
		return fmt.Errorf("action %q", s.Action)
	}
	return nil
}
