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
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// ByeDropID names the drop of every BYE to the first call's callee.
const ByeDropID = "bye-drop"

// ReusePace is how often a later call is placed: its length and 3 s for
// its setup and BYE.
func ReusePace(later Call) time.Duration { return later.Duration + 3*time.Second }

// RunReuse runs first call c through relay-1, while nftclock, a host
// path, drops in c's callee every BYE to it, so that the callee keeps
// sending to relay-1 after c's caller hangs up. Then later's caller
// calls its callee through relay-1 again and again, until done finds in
// the capture so far what it waits for, or calls were placed. offer
// and answer are flags added to rtpengine_offer's and rtpengine_answer's.
func RunReuse(ctx context.Context, rt *containers.Runtime, td Tcpdump, dir, runID string, c, later Call, offer, answer []string, calls int, nftclock string, done func([]capture.UDP) bool) (Session, error) {
	return runReuse(ctx, defaultDeps(rt, td), dir, runID, c, later, offer, answer, calls, nftclock, done)
}

func runReuse(ctx context.Context, d deps, dir, runID string, c, later Call, offer, answer []string, calls int, nftclock string, done func([]capture.UDP) bool) (Session, error) {
	v := kamailiocfg.Variant{SameRelay: true, OfferFlags: offer, AnswerFlags: answer}
	t := v.Topology(topology.G0a())
	pace := ReusePace(later)
	// The callees outlive every call placed.
	calleeArgs, err := CalleeArgs(t, Call{c.Caller, c.Callee, c.Duration + time.Duration(calls+2)*pace})
	if err != nil {
		return Session{}, err
	}
	laterCallee, err := CalleeArgs(t, Call{later.Caller, later.Callee, time.Duration(calls+1) * pace})
	if err != nil {
		return Session{}, err
	}
	callerArgs, _ := CallerArgs(t, c)
	laterCaller, _ := CallerArgs(t, later)
	callee, _ := t.UA(c.Callee)
	rule := fmt.Sprintf(`add rule inet dravoip in ip daddr %s udp dport %d @th,64,32 0x%x counter drop comment "dravoip:%s"`,
		callee.IP, t.SIPPort, "BYE ", ByeDropID)
	d.extra, d.nft, d.nftIn, d.beside, d.variant, d.rules = 1, true, c.Callee, &later, v, []string{rule}
	return runWith(ctx, d, t, dir, runID, c, func(ctx context.Context, r *runner) error {
		err := r.startUA(ctx, c.Callee, calleeArgs)
		if err != nil {
			return err
		}
		n, err := r.startNFT(ctx, nftclock)
		if n == nil {
			return err
		}
		if err == nil {
			err = r.recordInjection(n.Inject(ByeDropID, "sip-drop", rule))
		}
		if err == nil {
			err = r.startUA(ctx, c.Caller, callerArgs)
		}
		if err == nil {
			err = r.later(ctx, c, later, laterCallee, laterCaller, calls, done)
		}
		err = errors.Join(err, r.count(n), r.closeNFT(n))
		for _, ua := range r.rec.Call.UAs {
			code, qerr := QuitUA(ctx, r.rt, ua.Name)
			if qerr == nil && code != 0 {
				qerr = fmt.Errorf("exited with %d", code)
			}
			err = errors.Join(err, r.step(ua.Name+" quit", qerr))
		}
		return err
	})
}

// later waits until c's caller has hung up, then has later's caller call
// its callee every ReusePace until done or calls of them.
func (r *runner) later(ctx context.Context, c, later Call, calleeArgs, callerArgs []string, calls int, done func([]capture.UDP) bool) error {
	at, err := r.connect(ctx, c)
	if err != nil {
		return err
	}
	r.until(at.Add(c.Duration + 2*time.Second))
	if err := r.startUA(ctx, later.Callee, calleeArgs); err != nil {
		return err
	}
	// Its arguments place the first call.
	if err := r.startUA(ctx, later.Caller, callerArgs); err != nil {
		return err
	}
	start, callee := r.d.now(), callerArgs[len(callerArgs)-1]
	for i := 1; ; i++ {
		r.until(start.Add(time.Duration(i) * ReusePace(later)))
		udps, _, err := capture.ReadUDP(filepath.Join(r.dir, "capture/bridge.pcap"))
		if err != nil || done(udps) || i == calls {
			r.logf("%d later calls placed", i)
			return r.step("read capture", err)
		}
		err = PlaceCall(ctx, r.rt, containerName(r.t, later.Caller), callee)
		if err := r.step(fmt.Sprintf("place later call %d", i+1), err); err != nil {
			return err
		}
	}
}

// PlaceCall has the pjsua in container name call uri.
func PlaceCall(ctx context.Context, rt *containers.Runtime, name, uri string) error {
	return rt.Exec(ctx, name, "sh", "-c", `printf 'm\n%s\n' "$1" > /run/pjsua/stdin`, "sh", uri)
}

// startUA starts UA name with pjsua arguments args and waits for its menu.
func (r *runner) startUA(ctx context.Context, name string, args []string) error {
	u, _ := r.t.UA(name)
	s := UASpec(r.t, r.dir, r.labels, u, args)
	r.logf("%s pjsua argv:\n\t%s", s.Name, strings.Join(args, "\n\t"))
	if err := r.start(ctx, s, args); err != nil {
		return err
	}
	return r.step(s.Name+" ready", WaitUA(ctx, r.rt, s.Name, r.d.uaWait))
}
