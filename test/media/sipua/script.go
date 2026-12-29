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
// Delay counts from the message the step sends or answers. Action is one
// of
//
//   - invite: calls the Request-URI To, with Call-ID CallID if set. Without
//     Cancel, it starts Delay after the UA or, if File is set, after File
//     was seen.
//   - reinvite: offers audio in the direction Dir with payload type
//     Payload, and video on port Video if set. Each UA sends the codec
//     of the last SDP it got.
//   - ack: sends the ACK of the 200 to the first INVITE, held until File
//     exists. It comes right after the invite.
//   - bye: ends the call, Delay after the step before it.
//   - answerbye: sends the 200 to the peer's BYE, held until File exists.
//   - answer: sends the 200 to the first INVITE, held after its 180 until
//     File exists or Delay has passed.
//   - cross: sends that 200 when a CANCEL comes, just before the CANCEL's.
//   - reject: answers the first INVITE with Code, Delay after its 180.
//   - ring: answers it with a 180 only. The CANCEL ends the step.
//   - silent: answers nothing, for Delay from the UA's start.
//   - refuse: answers the next re-INVITE with Code after Delay, or, with
//     Code 487, with a 100 and once a CANCEL comes with the 487.
//
// An invite or a reinvite with a Code expects that final response instead
// of a 2xx. No step follows such an invite, a reject, a ring, a silent or
// an answerbye, as they leave no call. Cancel says when an INVITE is canceled: "early"
// after Delay, whatever came by then, "ringing" at its 180, "answered" at
// its 200, before the ACK, and "pending", for a reinvite, when Delay has
// passed and a provisional response has come.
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
	case len(steps) > 1 && (steps[0].Action == "invite" && steps[0].Code != 0 || slices.Contains([]string{"reject", "ring", "silent"}, steps[0].Action) || steps[len(steps)-2].Action == "answerbye"):
		return fmt.Errorf("%s after a step that leaves no call", s.Action)
	case s.File != "" && slices.Contains([]string{"cross", "reject", "ring", "silent"}, s.Action):
		return fmt.Errorf("%s waits for file %q", s.Action, s.File)
	case s.File == "" && (s.Action == "answerbye" || s.Action == "ack"):
		return fmt.Errorf("%s waits for no file", s.Action)
	case s.Action == "ack" && (len(steps) != 2 || steps[0].Action != "invite" || steps[0].Cancel != ""):
		return fmt.Errorf("%s not right after an invite without a cancel", s.Action)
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
	case s.Delay > 0 && (s.Action == "refuse" && s.Code == 487 || s.Action == "reinvite" && s.Cancel == "" || s.Action == "invite" && s.Cancel != "" && s.Cancel != "early"):
		return fmt.Errorf("delay %v of a %s with code %d and cancel %q", s.Delay, s.Action, s.Code, s.Cancel)
	case s.Delay < 0 || s.Delay > 0 && !slices.Contains([]string{"refuse", "reject", "silent", "answer", "invite", "reinvite", "bye"}, s.Action) || s.Delay == 0 && s.Action == "silent" || s.Delay > 0 && s.File != "" && (s.Action == "answer" || s.Action == "bye"):
		return fmt.Errorf("delay %v of action %q", s.Delay, s.Action)
	case (s.Payload != 0 || s.Video != 0) && s.Action != "reinvite":
		return fmt.Errorf("payload type %d or video port %d of action %q", s.Payload, s.Video, s.Action)
	case !slices.Contains([]int{0, 8}, s.Payload) || s.Video < 0 || s.Video > 65535:
		return fmt.Errorf("payload type %d or video port %d", s.Payload, s.Video)
	case !slices.Contains([]string{"invite", "ack", "reinvite", "bye", "answerbye", "refuse", "answer", "cross", "reject", "ring", "silent"}, s.Action):
		return fmt.Errorf("action %q", s.Action)
	}
	return nil
}
