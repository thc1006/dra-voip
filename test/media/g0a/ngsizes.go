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

package g0a

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var (
	tcpdumpListening = regexp.MustCompile(`^tcpdump: listening on [^[:space:],]+(,.*)?$`)
	tcpdumpCount     = regexp.MustCompile(`^([0-9]+) packets? (captured|received by filter|dropped by kernel|dropped by interface)$`)
)

// tcpdumpFrames checks how the tcpdump of a capture directory ended and
// returns the frames it captured. It needs exit status 0, one listening
// line, a kernel drop count of 0, no interface drops, and every packet the
// filter received captured.
func tcpdumpFrames(dir string) (int, error) {
	code, err := os.ReadFile(filepath.Join(dir, "tcpdump.exit"))
	if err != nil {
		return 0, err
	}
	if strings.TrimSpace(string(code)) != "0" {
		return 0, errors.New("tcpdump did not exit with status 0")
	}
	stderr, err := os.ReadFile(filepath.Join(dir, "tcpdump.stderr"))
	if err != nil {
		return 0, err
	}
	listening := false
	counts := map[string]int{}
	for l := range strings.Lines(string(stderr)) {
		l = strings.TrimRight(l, "\r\n")
		if tcpdumpListening.MatchString(l) {
			if listening {
				return 0, errors.New("tcpdump printed more than one listening line")
			}
			listening = true
			continue
		}
		m := tcpdumpCount.FindStringSubmatch(l)
		if m == nil {
			// A count that does not parse could hide a loss.
			if strings.Contains(l, " captured") || strings.Contains(l, " received by ") || strings.Contains(l, " dropped by ") {
				return 0, fmt.Errorf("malformed tcpdump count %q", l)
			}
			continue
		}
		if !listening {
			return 0, errors.New("tcpdump count before the listening line")
		}
		kind := m[2]
		if _, ok := counts[kind]; ok {
			return 0, fmt.Errorf("more than one tcpdump %q count", kind)
		}
		if counts[kind], err = strconv.Atoi(m[1]); err != nil {
			return 0, fmt.Errorf("tcpdump %q count out of range", kind)
		}
	}
	kernel, kernelOK := counts["dropped by kernel"]
	frames, framesOK := counts["captured"]
	received, receivedOK := counts["received by filter"]
	switch {
	case !listening:
		return 0, errors.New("tcpdump printed no listening line")
	case !kernelOK:
		return 0, errors.New("tcpdump printed no kernel drop count")
	case kernel != 0:
		return 0, fmt.Errorf("tcpdump kernel drop count is %d", kernel)
	case counts["dropped by interface"] != 0:
		return 0, fmt.Errorf("tcpdump interface drop count is %d", counts["dropped by interface"])
	case !framesOK:
		return 0, errors.New("tcpdump printed no captured count")
	case !receivedOK:
		return 0, errors.New("tcpdump printed no received count")
	// On Linux a packet still unread when tcpdump stops is received, yet
	// neither captured nor dropped.
	case received != frames+kernel:
		return 0, fmt.Errorf("tcpdump captured %d of the %d packets its filter received", frames, received)
	}
	return frames, nil
}
