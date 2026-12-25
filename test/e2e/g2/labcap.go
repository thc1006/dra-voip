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

package g2

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// CaptureHoles says why labcap's capture name in dir, read with st, may
// have missed a datagram: one cut short or lost, labcap's exit other
// than 0, or a tcpdump that, as capture/NAME.json records, exited other
// than 0, was not signaled, or had kernel drops that are not 0 or
// unknown. It returns the capture's record too.
func CaptureHoles(dir, name string, st capture.Stats) (g0a.CaptureRecord, []string) {
	var why []string
	if st.Truncated != 0 || st.FragmentsDropped != 0 || st.IncompleteTail {
		why = append(why, fmt.Sprintf("the %s capture has %d datagrams cut short and %d fragments dropped, and an incomplete tail: %t",
			name, st.Truncated, st.FragmentsDropped, st.IncompleteTail))
	}
	if b, err := os.ReadFile(filepath.Join(dir, "labcap.exit")); err != nil || strings.TrimSpace(string(b)) != "0" {
		why = append(why, fmt.Sprintf("labcap's exit status is %q, not 0", strings.TrimSpace(string(b))))
	}
	var cr g0a.CaptureRecord
	if err := ReadJSON(filepath.Join(dir, "capture"), name+".json", &cr); err != nil {
		return cr, append(why, fmt.Sprintf("the %s capture's record: %v", name, g0a.MaskText(dir, err.Error())))
	}
	if s := cr.Stop; s.ExitCode != 0 || !s.Signaled || !s.DropsKnown || s.KernelDrops != 0 {
		why = append(why, fmt.Sprintf("the %s capture's tcpdump exited %d, signaled %t, with kernel drops %d, known %t",
			name, s.ExitCode, s.Signaled, s.KernelDrops, s.DropsKnown))
	}
	return cr, why
}
