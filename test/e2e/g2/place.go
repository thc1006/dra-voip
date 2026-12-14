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
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// uaWait bounds a UA's start, as in a G0a run. endWait is how long past
// its duration a call may take to end.
const (
	uaWait  = 20 * time.Second
	endWait = 30 * time.Second
)

// ended waits in a UA's container until pjsua logs the end of its call.
const ended = `until grep -q "is DISCONNECTED" /run/pjsua/pjsua.log; do sleep 0.2; done`

// Place runs call c between the UAs of t through t's Kamailio, in G0a's
// pjsua containers. It lays out dir, absolute, as a G0a run directory,
// where each UA leaves its log and recording, and removes the containers.
func Place(ctx context.Context, rt *containers.Runtime, t topology.Topology, dir string, c g0a.Call) (err error) {
	calleeArgs, err := g0a.CalleeArgs(t, c)
	if err != nil {
		return err
	}
	callerArgs, err := g0a.CallerArgs(t, c)
	if err != nil {
		return err
	}
	if err := g0a.LayOutUAs(dir, t, c, 0, g0a.DefaultTone, rt.Name); err != nil {
		return err
	}
	a, _ := t.UA(c.Caller) // checked by CallerArgs
	b, _ := t.UA(c.Callee)
	caller, callee := g0a.UASpec(t, dir, nil, a, callerArgs), g0a.UASpec(t, dir, nil, b, calleeArgs)
	var started []string
	defer func() {
		for _, n := range started {
			err = errors.Join(err, rt.Remove(context.WithoutCancel(ctx), n))
		}
	}()
	// The callee first, so that it answers the caller's INVITE.
	for _, s := range []containers.Spec{callee, caller} {
		// Recorded first: a start that fails may leave the container.
		started = append(started, s.Name)
		if err := rt.Start(ctx, s); err != nil {
			return err
		}
		if err := g0a.WaitUA(ctx, rt, s.Name, uaWait); err != nil {
			return err
		}
	}
	limit := strconv.Itoa(int((c.Duration + endWait).Seconds()))
	if err := rt.Exec(ctx, caller.Name, "timeout", limit, "sh", "-c", ended); err != nil {
		return fmt.Errorf("%s's call did not end within %s s: %w", c.Caller, limit, err)
	}
	// A UA copies its log and recording out only as it quits.
	for _, s := range []containers.Spec{caller, callee} {
		code, qerr := g0a.QuitUA(ctx, rt, s.Name)
		if qerr == nil && code != 0 {
			qerr = fmt.Errorf("%s exited with %d, want 0", s.Name, code)
		}
		err = errors.Join(err, qerr)
	}
	return err
}
