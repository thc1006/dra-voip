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

package offline

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// TestPlayFiles4a rebuilds self-test 4a's mixed play file of the callee
// with a tone other than DefaultTone as WriteMix wrote it.
func TestPlayFiles4a(t *testing.T) {
	tp, tn := topology.G0a(), g0a.Tone{Amplitude: 4096, Phases: 16}
	c := g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ua-b/in"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := g0a.WriteMix(dir, tp, c, g0a.SelfTest4aMix(tp), 7, tn); err != nil {
		t.Fatal(err)
	}
	_, written, err := wav.Read(filepath.Join(dir, "ua-b/in/tone.wav"))
	if err != nil {
		t.Fatal(err)
	}
	play, _, err := playFiles(tp, baseline.Item{CaseID: "selftest", Variant: "4a"}, "ua-b", "ua-a", c, 7, tn)
	if err != nil || !slices.Equal(playfile.Build(play), written) {
		t.Errorf("rebuilt play file %+v, %v; want the one WriteMix wrote", play, err)
	}
}
