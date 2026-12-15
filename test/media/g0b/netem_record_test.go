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

package g0b

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// TestNetemRecord records the netem a run was given, and the analysis
// reads the delay it may add from that record.
func TestNetemRecord(t *testing.T) {
	dir, nm := t.TempDir(), lab.Netem{DelayMs: 60, JitterMs: 20}
	n := &hostNetem{dir: dir, netem: nm}
	c := netemCalibration{Taps: []tapCalibration{{Tap: "lm-ua-2", UA: "ua-b"}}}
	if err := n.writeCalibration(c, nil, nil); err != nil {
		t.Fatal(err)
	}
	var rec lab.Netem
	b, err := os.ReadFile(filepath.Join(dir, netemCalibrationFile))
	if err == nil {
		err = json.Unmarshal(b, &rec)
	}
	if err != nil || rec != nm {
		t.Errorf("calibration.json has netem %+v (%v), want %+v", rec, err, nm)
	}
	got, err := netemDelays(dir)
	if want := map[string]time.Duration{"ua-b": 80 * time.Millisecond}; err != nil || !maps.Equal(got, want) {
		t.Errorf("netemDelays = %v, %v; want %v", got, err, want)
	}
}
