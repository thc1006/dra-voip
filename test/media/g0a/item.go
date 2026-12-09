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
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// selfTests are the Kamailio configs of the oracle's self-tests that
// differ from M01 in that alone (11.1).
var selfTests = map[string]kamailiocfg.Variant{
	"1": {NoRelay: true},
	"2": {AnswerOnly: true},
	"3": {OfferFlags: []string{kamailiocfg.EchoBackwards}},
}

// killAt is the wrapper's setting for when it kills pjsua, in ms after
// its start.
const killAt = "PJSUA_KILL_AT_MS"

// t8PauseAt is when T8 400ms stops the callee, after its start: the call
// connects 1.6 to 2.1 s after that start, and the port block comes
// injectAfter later.
const t8PauseAt = injectAfter + 1900*time.Millisecond

// Bins are the host paths of the tools a run mounts or runs: nftclock
// where an item injects, pidwatch where it stops relay-1, ngquery where
// it queries relay-1, injector where it sends RTP of its own.
type Bins struct{ Nftclock, Pidwatch, Ngquery, Injector string }

// RunItem runs call c as RunM01 does, as variant of item caseID of the G0
// baseline, with the tools at bins. seed picks what the item leaves to
// chance.
func RunItem(ctx context.Context, rt *containers.Runtime, td Tcpdump, dir, runID string, c Call, bins Bins, caseID, variant string, seed uint64) (Session, error) {
	return runItem(ctx, defaultDeps(rt, td), dir, runID, c, bins, caseID, variant, seed)
}

func runItem(ctx context.Context, d deps, dir, runID string, c Call, bins Bins, caseID, variant string, seed uint64) (Session, error) {
	switch caseID {
	case "crosstalk":
		t := topology.G0a()
		switch variant {
		case "same-relay":
			d.variant = kamailiocfg.Variant{SameRelay: true}
			t = d.variant.Topology(t)
		case "different-relay":
		default:
			return Session{}, fmt.Errorf("g0a does not run item %s, variant %q", caseID, variant)
		}
		// ua-c starts 0 to 500 ms after ua-a is ready.
		d.beside, d.besideAfter = &Call{"ua-c", "ua-d", c.Duration}, time.Duration(seed%501)*time.Millisecond
		return runSession(ctx, d, t, dir, runID, c)
	case "selftest":
		t := topology.G0a()
		if variant == "4a" {
			third, _ := t.UA("ua-c")
			d.mix = &playfile.Mix{Freq: tone.Frequencies[third.Tone], FromSecond: 5}
			return runSession(ctx, d, t, dir, runID, c)
		}
		switch variant {
		case "4b":
			return runForeignRTP(ctx, d, dir, runID, c, bins.Injector)
		case "5":
			return runForceTranscoding(ctx, d, dir, runID, c, bins.Ngquery)
		}
		v, ok := selfTests[variant]
		if !ok {
			break
		}
		d.variant = v
		return runSession(ctx, d, t, dir, runID, c)
	case "M20":
		switch variant {
		case "port-block":
			return runPortBlock(ctx, d, dir, runID, c, bins.Nftclock)
		case "stop-relay":
			return runStopRelay(ctx, stopRelayDeps(d, c, bins.Pidwatch), dir, runID, c, injectAfter, nil)
		case "wrong-advertised-ip":
			d.advertise, d.nft, d.marks = WrongAdvertisedIP, true, bins.Injector
			return runSession(ctx, d, topology.G0a(), dir, runID, c)
		}
	case "T6":
		switch variant {
		case "kill":
			// After the call, which the caller ends 20 s after the connect.
			d.calleeEnv = map[string]string{killAt: fmt.Sprint((c.Duration + 5*time.Second).Milliseconds())}
			return runSession(ctx, d, topology.G0a(), dir, runID, c)
		case "wrong-ip-no-auto-rec":
			d.advertise, d.nft, d.marks = WrongAdvertisedIP, true, bins.Injector
			fallthrough
		case "no-auto-rec":
			d.noAutoRec = true
			return runSession(ctx, d, topology.G0a(), dir, runID, c)
		}
	case "T2":
		// relay-1 holds ua-a's media from 1.5 s to 0.9 s before the stop.
		d = stopRelayDeps(d, c, bins.Pidwatch)
		d.pauseAt = injectAfter - 1500*time.Millisecond
		return runStopRelay(ctx, d, dir, runID, c, injectAfter, nil)
	case "T8":
		switch variant {
		case "1.5s":
			// Mid-call: the callee starts a few seconds before the connect.
			d.calleeEnv = map[string]string{"PJSUA_PAUSE_AT_MS": fmt.Sprint((c.Duration/2 + 2*time.Second).Milliseconds()),
				"PJSUA_PAUSE_FOR_MS": "1500"}
			return runSession(ctx, d, topology.G0a(), dir, runID, c)
		case "400ms":
			// Just after the port block, in the span the recording anchors
			// check.
			d.calleeEnv = map[string]string{"PJSUA_PAUSE_AT_MS": fmt.Sprint(t8PauseAt.Milliseconds()), "PJSUA_PAUSE_FOR_MS": "400"}
			return runPortBlock(ctx, d, dir, runID, c, bins.Nftclock)
		}
	case "T1":
		delay, err := time.ParseDuration(variant)
		if err != nil {
			return Session{}, err
		}
		return runT1(ctx, d, dir, runID, c, bins.Nftclock, delay)
	case "T3":
		switch variant {
		case "no-stop":
			return runStopRelay(ctx, stopRelayDeps(d, c, bins.Pidwatch), dir, runID, c, 0, nil)
		case "late-stop":
			return runStopRelay(ctx, stopRelayDeps(d, c, bins.Pidwatch), dir, runID, c, c.Duration-2*time.Second, nil)
		}
	case "T4":
		d = stopRelayDeps(d, c, bins.Pidwatch)
		// The caller hangs up 2 s after the stop; ua-c's call stays as it is.
		c.Duration = 10 * time.Second
		return runStopRelay(ctx, d, dir, runID, c, injectAfter, nil)
	case "T9":
		// The forged RTP runs for the call's duration less 10 s from the
		// injector's start.
		return runStopRelay(ctx, stopRelayDeps(d, c, bins.Pidwatch), dir, runID, c, injectAfter, func(ctx context.Context, r *runner) error {
			return r.forge(ctx, c, bins.Injector, c.Duration-injectAfter-2*time.Second)
		})
	case "T5":
		t := topology.G0a()
		pre, err := PreBlockRule(t, c, variant)
		if err != nil {
			return Session{}, err
		}
		if variant == "stop-relay" {
			return runTimed(ctx, stopRelayDeps(d, c, bins.Pidwatch), dir, runID, c, bins.Nftclock,
				[]timed{{preBlockAfter, preBlockID, "pre-block", pre}, {injectAfter, stopID, "stop-relay", ""}})
		}
		rule, _ := PortBlockRule(t, c)
		return runTimed(ctx, d, dir, runID, c, bins.Nftclock,
			[]timed{{preBlockAfter, preBlockID, "pre-block", pre}, {injectAfter, blockID, "port-block", rule}})
	case "T7":
		rule, err := HalfBlockRule(topology.G0a(), c)
		if err != nil {
			return Session{}, err
		}
		return runTimed(ctx, d, dir, runID, c, bins.Nftclock, []timed{{injectAfter, blockID, "half-block", rule}})
	}
	return Session{}, fmt.Errorf("g0a does not run item %s, variant %q", caseID, variant)
}
