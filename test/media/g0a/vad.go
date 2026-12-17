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
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// RunVAD runs call c as RunM01 does, with the UAs' VAD on and their play
// files silent after talk, markers too, so that VAD finds no speech there.
func RunVAD(ctx context.Context, rt *containers.Runtime, td Tcpdump, t topology.Topology, dir, runID string, c Call, talk time.Duration) (Session, error) {
	return runVAD(ctx, defaultDeps(rt, td), t, dir, runID, c, talk)
}

func runVAD(ctx context.Context, d deps, t topology.Topology, dir, runID string, c Call, talk time.Duration) (Session, error) {
	if talk < 0 {
		return Session{}, fmt.Errorf("talk time %v is under zero", talk)
	}
	d.vad, d.talk = true, talk
	return runSession(ctx, d, t, dir, runID, c)
}

// writeTalk rewrites the play files of c's UAs in run directory dir: the
// tone for talk, then digital silence.
func writeTalk(dir string, t topology.Topology, c Call, seed uint64, talk time.Duration) error {
	for _, ua := range []string{c.Caller, c.Callee} {
		s, err := PlaySpec(t, ua, c, seed, DefaultTone)
		if err != nil {
			return err
		}
		b := playfile.Build(s)
		clear(b[min(len(b), int(talk.Seconds()*sampleRate)):])
		if err := wav.Write(filepath.Join(dir, ua, "in/tone.wav"), sampleRate, b); err != nil {
			return err
		}
	}
	return nil
}
