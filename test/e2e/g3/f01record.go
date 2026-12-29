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

package g3

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// after says how long after the kill at is, by its clock's time of the
// kill.
func after(at, kill time.Time) string {
	if at.IsZero() {
		return "never"
	}
	return fmt.Sprintf("%.1f s after the kill", at.Sub(kill).Seconds())
}

// record is f01-record: what F01 asks for a record of, in its reasons. It
// is void when some of it cannot be told, and judges nothing else.
func (k labKilled) record(dir string) g1.Observation {
	voids := k.lost("marks.tsv", "kill.json", "claim-a.json", "node-worker-a.log", "relayepochs.json", "topology.json", "capture/bridge.pcap", "capture")
	var notes []string
	note := func(lines []string, err error) {
		notes = append(notes, lines...)
		if err != nil {
			voids = append(voids, err.Error())
		}
	}
	note(k.heldEnds(dir))
	note(k.newCalls(dir))
	note(k.blockPath(dir))
	if k.lostA != "" {
		voids = append(voids, "node-worker-a.log: "+k.lostA)
	}
	o := g1.NewObservation("f01-record", nil, voids)
	for _, n := range notes {
		o.Reasons = append(o.Reasons, runjson.Reason("derivation/f01-record: "+n))
	}
	return o
}

// heldEnds says of each call through relay-a when its media stopped, how
// it ended and when Kamailio's dialog did.
func (k labKilled) heldEnds(dir string) (notes []string, err error) {
	b, err := os.ReadFile(filepath.Join(dir, "dialogs.log"))
	first, last := sampled(string(b), "")
	if err == nil && (first.IsZero() || !first.Before(k.kill) || !last.After(k.hangup)) {
		err = fmt.Errorf("dialogs.log: the samples do not go from before the kill to after the callers hung up, but from %s to %s", first, last)
	}
	for _, c := range k.held {
		if len(c.steps) < 2 || c.steps[0].CallID == "" {
			err = errors.Join(err, fmt.Errorf("%s: %d steps, not the call and its end", c.name, len(c.steps)))
			continue
		}
		var stopped [2]string
		for i, ua := range []string{"ua-a", "ua-b"} {
			if !c.at[i].IsValid() {
				err = errors.Join(err, fmt.Errorf("%s: no packet at %s shows where it takes media", c.name, ua))
				stopped[i] = "at a time not known"
				continue
			}
			_, last := k.media(0, c.at[i])
			stopped[i] = after(last, k.kill)
		}
		bye := c.steps[1]
		dialog := "was last listed "
		_, listed := sampled(string(b), "call-id: "+c.steps[0].CallID+"\n")
		if !listed.IsZero() && listed.Equal(last) {
			dialog = "was still listed in the last sample, "
		}
		notes = append(notes, fmt.Sprintf("%s: the last media came to ua-a %s and to ua-b %s; its BYE, sent %s, ended with %q; its dialog %s",
			c.name, stopped[0], stopped[1], after(bye.Start, k.kill), bye.Result, dialog+after(listed, k.kill)))
	}
	return notes, err
}

// sampled returns when the first and the last whole sample of dialogs.log
// that has text were taken, zero if none has it.
func sampled(log, text string) (first, last time.Time) {
	for sample := range strings.SplitSeq("\n"+log, "\nat ") {
		var ns int64
		if _, err := fmt.Sscan(sample, &ns); err == nil && strings.HasSuffix(strings.TrimSpace(sample), "\nend") && strings.Contains(sample, text) {
			last = time.Unix(0, ns)
			if first.IsZero() {
				first = last
			}
		}
	}
	return first, last
}

// newCalls says which call placed from the kill on passed first,
// with a second of each UA's frames at the other, and through which set, and
// how those that did not pass ended.
func (k labKilled) newCalls(dir string) (notes []string, err error) {
	var first Probe
	failed := map[string][]string{} // names by result
	var scripts map[string]any
	err = readJSON(filepath.Join(dir, "other.json"), &scripts)
	delete(scripts, "call") // through relay-b, and not new
	n := len(scripts)
	for i := range n {
		name := fmt.Sprintf("new-%d", i)
		call := filepath.Join(dir, "other", "calls", name)
		steps, serr := labSteps(filepath.Join(call, "ua-c"))
		if serr != nil || len(steps) == 0 {
			err = errors.Join(err, fmt.Errorf("%s: its steps cannot be read", name))
			continue
		}
		result := steps[0].Result
		if strings.HasPrefix(result, "SIP/2.0 200") {
			p, perr := readProbe(call)
			switch {
			case perr != nil:
				err = errors.Join(err, fmt.Errorf("%s: %w", name, perr))
				continue
			case p.Passed.IsZero():
				result += " without a second of media both ways"
			default:
				if p.Name, p.Start = name, steps[0].Start; first.Name == "" {
					first = p
				}
				continue
			}
		}
		failed[result] = append(failed[result], name)
	}
	switch {
	case n == 0:
		err = errors.Join(err, errors.New("no call was placed after the kill"))
	case first.Name == "":
		notes = append(notes, fmt.Sprintf("none of the %d new calls passed", n))
	default:
		sets := "an address of no relay"
		for _, r := range k.relays {
			if r.IP == first.To[0].Addr() && r.IP == first.To[1].Addr() {
				sets = fmt.Sprintf("set %d (%s)", r.SetID, r.Name)
			}
		}
		notes = append(notes, fmt.Sprintf("%s, placed %s, was the first of %d new calls that passed, through %s; both UAs heard each other %s",
			first.Name, after(first.Start, k.kill), n, sets, after(first.Passed, k.kill)))
	}
	for result, names := range failed {
		notes = append(notes, fmt.Sprintf("%q: %s", result, strings.Join(names, ", ")))
	}
	slices.Sort(notes)
	return notes, err
}

// blockPath says how relay-a's block moved after the kill, with its
// RelayEpoch's end reason, and when its set left the candidates.
func (k labKilled) blockPath(dir string) (notes []string, err error) {
	path := ""
	for _, m := range k.moves(k.BlockA) {
		if !m.at.Before(k.Marks["kill"]) {
			path += fmt.Sprintf(", %s %s", m.to, after(m.at, k.Marks["kill"]))
		}
	}
	notes = append(notes, fmt.Sprintf("relay-a's block %s, whose RelayEpoch ended with %q%s", k.BlockA, k.EndReason, path))
	sets, err := seen[v1alpha1.SetAuthority](filepath.Join(dir, "setauthorities-watch.json"))
	var name string
	for _, s := range sets {
		switch {
		case s.Object.Spec.ClaimUID == k.claimA && s.Object.Spec.Candidate:
			name = s.Object.Name
		case name != "" && s.Object.Name == name:
			return append(notes, fmt.Sprintf("voip-controller took set %d off the candidates %s", s.Object.Spec.SetID, after(s.At, k.kill))), err
		}
	}
	if name == "" {
		return notes, errors.Join(err, errors.New("the watch never saw relay-a's set as a candidate"))
	}
	if _, werr := os.Stat(filepath.Join(dir, "watch-whole")); werr != nil {
		return notes, errors.Join(err, errors.New("a watch ended early, and relay-a's set was a candidate until then"))
	}
	return append(notes, "relay-a's set stayed a candidate"), err
}
