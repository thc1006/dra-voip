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

// Package ng11 judges NG11: what holds back the release of a relay's block
// while Kamailio has no established call on it.
package ng11

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// A sample is what Kamailio had of one relay's calls at some time.
type sample struct {
	at                 time.Time
	early, established []string // Call-IDs
	elsewhere          []string // those established on other relays
}

// readSamples returns the samples in b of the relay with claim and epoch.
// The driver wrote each as "at NANOSECONDS", the output of kamcmd dlg.list
// and, only when kamcmd exited 0, "end". It leaves out each sample that
// cannot be read, and returns the first one's error.
func readSamples(b []byte, claim, epoch string) ([]sample, error) {
	var blocks [][]byte
	for line := range bytes.Lines(b) {
		if len(blocks) == 0 || bytes.HasPrefix(line, []byte("at ")) {
			blocks = append(blocks, nil)
		}
		blocks[len(blocks)-1] = append(blocks[len(blocks)-1], line...)
	}
	var out []sample
	var first error
	for _, block := range blocks {
		s, err := readSample(block, claim+":"+epoch)
		if err == nil {
			out = append(out, s)
		} else if first == nil {
			first = fmt.Errorf("dialogs.log: %w", err)
		}
	}
	return out, first
}

// readSample reads one sample of the dialogs with profile value relay. No
// dialog is no output. A sample without its end, or with other output than
// whole dialogs, is an error: kamcmd prints an error of Kamailio's to
// stdout and exits 0.
func readSample(b []byte, relay string) (sample, error) {
	first, rest, _ := strings.Cut(string(b), "\n")
	ns, err := strconv.ParseInt(strings.TrimPrefix(first, "at "), 10, 64)
	if err != nil {
		return sample{}, fmt.Errorf("%q starts no sample", first)
	}
	s := sample{at: time.Unix(0, ns)}
	list, whole := strings.CutSuffix(rest, "end\n")
	if !whole {
		return sample{}, fmt.Errorf("the sample %q has no end", first)
	}
	var call, state string
	depth := 0 // of the braces
	for line := range strings.Lines(list) {
		text := strings.TrimSpace(line)
		if depth == 0 && text != "{" {
			return sample{}, fmt.Errorf("%q is not in a dialog", text)
		}
		if text == "}" {
			depth--
		} else if strings.HasSuffix(text, "{") {
			depth++
		}
		name, v, _ := strings.Cut(text, " ")
		switch name {
		case "call-id:":
			call, state = v, ""
		case "state:":
			state = v
		case "epoch:": // the profile, after both
			if v != relay {
				if state == "3" || state == "4" {
					s.elsewhere = append(s.elsewhere, call)
				}
				continue
			}
			switch state {
			case "1", "2": // 1 has no reply yet, but its offer holds the block too
				s.early = append(s.early, call)
			case "3", "4":
				s.established = append(s.established, call)
			case "5": // ended
			default:
				return sample{}, fmt.Errorf("dialog %s has state %q", call, state)
			}
		}
	}
	if depth != 0 {
		return sample{}, fmt.Errorf("the sample %q cuts a dialog", first)
	}
	return s, nil
}
