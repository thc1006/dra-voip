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
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/thc1006/dra-voip/internal/events"
)

// ReadEvents returns the event record in the log of dra-voip-node or of
// D11-G1's observer. A hard reset can leave zeros where the last lines of
// the boot before were, and the next boot's first line follows them;
// that line is read without the zeros. With an error come the events
// before the line that it could not read.
func ReadEvents(log io.Reader) ([]events.Event, error) {
	var out []events.Event
	s := bufio.NewScanner(log)
	s.Buffer(nil, 1<<20)
	for s.Scan() {
		line, ok := strings.CutPrefix(strings.TrimLeft(s.Text(), "\x00"), events.Prefix)
		if !ok {
			continue
		}
		var e events.Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return out, fmt.Errorf("event line %q: %w", line, err)
		}
		out = append(out, e)
	}
	return out, s.Err()
}
