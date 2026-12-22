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

package x04

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// stallGap is the longest wait between two beats that is not a stall:
// the driver lists the cluster about once a second.
const stallGap = 5 * time.Second

// Stalls returns the windows longer than stallGap between two beats of
// file, the driver's CLOCK_REALTIME in ns after each list of the cluster,
// one a line, or between the last beat and end. In such a window the
// host, the driver or the API server stalled, so a deadline that ran out
// in it says nothing of the product. A file with no beat is an error.
func Stalls(file string, end time.Time) ([]lab.Window, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read-only
	var out []lab.Window
	var last time.Time
	s := bufio.NewScanner(f)
	for n := 1; s.Scan(); n++ {
		ns, err := strconv.ParseInt(s.Text(), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s line %d: %w", filepath.Base(file), n, err)
		}
		at := time.Unix(0, ns)
		if !last.IsZero() && at.Sub(last) > stallGap {
			out = append(out, lab.Window{From: last, To: at})
		}
		last = at
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	if last.IsZero() {
		return nil, fmt.Errorf("%s has no beat", filepath.Base(file))
	}
	if end.Sub(last) > stallGap {
		out = append(out, lab.Window{From: last, To: end})
	}
	return out, nil
}
