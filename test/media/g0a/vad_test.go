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
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

func TestRunVAD(t *testing.T) {
	f := m01Host(t)
	dir := runDir(t)
	if _, err := runVAD(t.Context(), m01Deps(t, f), topology.G0a(), dir, "r1", m01, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	c := f.calls()
	for _, ua := range []string{"ua-a", "ua-b"} {
		i := slices.IndexFunc(c, func(s string) bool { return strings.HasPrefix(s, run(ua+" ")) })
		if i < 0 || !strings.Contains(c[i], " --null-audio ") || strings.Contains(c[i], "--no-vad") {
			t.Errorf("%s's run is not pjsua with VAD on: %d %q", ua, i, c[i:min(i+1, len(c))])
		}
		s, _ := PlaySpec(topology.G0a(), ua, m01, 0, DefaultTone)
		want := playfile.Build(s)
		clear(want[2*8000:])
		if _, got, err := wav.Read(filepath.Join(dir, ua, "in/tone.wav")); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: play file is not the tone for 2 s, then silence: %v", ua, err)
		}
	}
	if _, err := runVAD(t.Context(), m01Deps(t, m01Host(t)), topology.G0a(), runDir(t), "r2", m01, -time.Second); err == nil {
		t.Error("runVAD took a talk time under zero")
	}
}
