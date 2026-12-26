//go:build g0a && linux && dravoip_faults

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

package kamailiocfg_test

import (
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/fault"
)

func init() { withFaults = true }

// Each of the executor's points waits once per call.
func TestSequenceDelays(t *testing.T) {
	dir := delays(t, rand.New(rand.NewPCG(1, 1)))
	for _, p := range []string{fault.ExecutorApplyBeforeWrite, fault.ExecutorApplyBeforeAck, fault.ExecutorFenceBeforeAck} {
		if err := fault.Point(p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
		if b, err := os.ReadFile(filepath.Join(dir, "fault-hits.log")); strings.Count(string(b), p) != 1 {
			t.Errorf("fault-hits.log %q, %v; want %s once", b, err, p)
		}
	}
}
