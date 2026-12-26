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
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// A sample is what Kamailio had of one relay's calls at some time.
type sample struct {
	at                 time.Time
	early, established []string // Call-IDs
}

// readSamples returns the samples in b of the relay with claim and epoch.
// The driver wrote each as "at NANOSECONDS", the output of kamcmd dlg.list
// and, only when kamcmd exited 0, "end". No dialog is no output. A sample
// without its end, or with other output than whole dialogs, is an error,
// beside the samples before it: kamcmd prints an error of Kamailio's to
// stdout and exits 0.
func readSamples(b []byte, claim, epoch string) ([]sample, error) {
	var out []sample
	var cur *sample
	var call, state string
	depth := 0 // of the braces
	for line := range bytes.Lines(b) {
		text := string(bytes.TrimSpace(line))
		name, v, _ := strings.Cut(text, " ")
		if name != "at" && cur == nil {
			return out, fmt.Errorf("dialogs.log: %q is in no sample", line)
		}
		if outside := name == "at" || name == "end" || depth == 0 && text == "{"; outside != (depth == 0) {
			return out, fmt.Errorf("dialogs.log: %q is not in a dialog, or cuts one", line)
		}
		if text == "}" {
			depth--
		} else if strings.HasSuffix(text, "{") {
			depth++
		}
		switch name {
		case "at":
			ns, err := strconv.ParseInt(v, 10, 64)
			if err != nil || cur != nil {
				return out, fmt.Errorf("dialogs.log: a sample starts with %q, or the one before it has no end", line)
			}
			cur = &sample{at: time.Unix(0, ns)}
		case "end":
			out, cur = append(out, *cur), nil
		case "call-id:":
			call, state = v, ""
		case "state:":
			state = v
		case "epoch:": // the profile, after both
			if v != claim+":"+epoch {
				continue
			}
			switch state {
			case "1", "2": // 1 has no reply yet, but its offer holds the block too
				cur.early = append(cur.early, call)
			case "3", "4":
				cur.established = append(cur.established, call)
			case "5": // ended
			default:
				return out, fmt.Errorf("dialogs.log: dialog %s has state %q", call, state)
			}
		}
	}
	if cur != nil {
		return out, errors.New("dialogs.log ends inside a sample")
	}
	return out, nil
}
