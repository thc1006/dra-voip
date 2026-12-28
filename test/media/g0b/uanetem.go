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
	"context"
	"errors"
	"strings"

	"github.com/thc1006/dra-voip/test/media/g0a"
)

// StartUANetem puts the netem of the formal runs on the taps of uas, UAs
// of d.Topology, for the RTP and RTCP that any relay sends them, and
// calibrates it, for a driver that places its own call. Nothing may listen
// on the UAs' ports yet. The records go to dir/lab/netem as those of a
// run of g0run do. The caller runs stop after the call; on an error
// StartUANetem has already tried to take its netem off.
func StartUANetem(ctx context.Context, d Deps, dir, runID string, uas ...string) (stop func(context.Context) error, err error) {
	why, err := checkLoaded(netemModules...)
	if err == nil && why != "" {
		err = errors.New(string(why))
	}
	if err != nil {
		return nil, err
	}
	taps, err := receiverTaps(d.Topology, g0a.Call{Caller: uas[0]}, uas, true)
	if err != nil {
		return nil, err
	}
	n, whys, err := labOps{d}.startNetem(ctx, RunContext{Dir: dir, RunID: runID, Item: &Item{Netem: &formalNetem}}, taps)
	if len(whys) > 0 {
		err = errors.Join(err, errors.New(strings.Join(whys, "; ")))
	}
	if err != nil && n != nil {
		err = errors.Join(err, n.Stop(context.WithoutCancel(ctx)))
	}
	if err != nil {
		return nil, err
	}
	return n.Stop, nil
}
