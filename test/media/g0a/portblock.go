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
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const (
	// BlockID names the port block's injection and its rule.
	BlockID = "block"
	// InjectAfter is when the port block comes after the connect (11.1).
	InjectAfter = 8 * time.Second
	// PreBlockAfter is when T5's first rule comes after the connect.
	PreBlockAfter = 3 * time.Second
)

// Timed is an nft rule, or for kinds stop-relay and pause the stop and
// pause of relay-1, that a run injects at a time after the connect, or
// with ID queryID the run's query of its relays.
type Timed struct {
	After time.Duration
	ID    string
	Kind  runjson.InjectionKind
	Rule  string
}

// PortBlockRule drops, in relay-1's network namespace, the UDP that c's
// caller sends to the relay's media ports, and counts it (11.1, M20).
func PortBlockRule(t topology.Topology, c Call) (string, error) {
	caller, _, err := c.check(t)
	if err != nil {
		return "", err
	}
	relay, err := t.Relay(t.Sets[c.Caller])
	if err == nil && relay.Name != t.Relays[0].Name {
		err = fmt.Errorf("%s calls through %s, not %s, where the nft-helper is", c.Caller, relay.Name, t.Relays[0].Name)
	}
	return fmt.Sprintf(`add rule inet dravoip in ip saddr %s udp dport %d-%d counter drop comment "dravoip:%s"`,
		caller.IP, relay.MediaMin, relay.MediaMax, BlockID), err
}

// RunPortBlock runs call c as RunM01 does and blocks the caller's media
// 8 s after the connect, with nftclock, a host path, in relay-1's netns.
func RunPortBlock(ctx context.Context, rt *containers.Runtime, td Tcpdump, dir, runID string, c Call, nftclock string) (Session, error) {
	return runPortBlock(ctx, defaultDeps(rt, td), dir, runID, c, nftclock)
}

func runPortBlock(ctx context.Context, d deps, dir, runID string, c Call, nftclock string) (Session, error) {
	rule, err := PortBlockRule(topology.G0a(), c)
	if err != nil {
		return Session{}, err
	}
	return runTimed(ctx, d, dir, runID, c, nftclock, []Timed{{InjectAfter, BlockID, "port-block", rule}})
}

// runTimed runs call c as RunM01 does, with nftclock in relay-1's netns
// injecting each of ts at its time, and reads their counters after the
// call. ts's rules must be checked for c.
func runTimed(ctx context.Context, d deps, dir, runID string, c Call, nftclock string, ts []Timed) (Session, error) {
	t := topology.G0a()
	calleeArgs, _ := CalleeArgs(t, c)
	callerArgs, _ := CallerArgs(t, c)
	d.extra, d.nft = 1, true
	ts = withQuery(d, ts)
	for _, in := range ts {
		if in.Rule != "" {
			d.rules = append(d.rules, in.Rule)
		}
	}
	return runWith(ctx, d, t, dir, runID, c, func(ctx context.Context, r *runner) error {
		n, err := r.startNFT(ctx, nftclock)
		if n == nil {
			return err
		}
		if err == nil {
			err = r.call(ctx, c, callerArgs, calleeArgs, func(ctx context.Context) error { return r.block(ctx, n, c, ts) })
			err = errors.Join(err, r.count(n))
		}
		return errors.Join(err, r.closeNFT(n))
	})
}

// startNFT starts nftclock in the nft-helper, by the ID its image resolved
// to at the start, as the run's other containers.
func (r *runner) startNFT(ctx context.Context, bin string) (*NFT, error) {
	s := nftSpec(r.t, r.labels, bin)
	if r.d.nftIn != "" {
		s.NetnsOf = containerName(r.t, r.d.nftIn)
	}
	if err := r.room(); err != nil {
		return nil, r.step("start "+s.Name, err)
	}
	id := r.images[s.Image]
	s.Image = id
	r.containers = append(r.containers, s.Name)
	r.live++
	n, err := StartNFT(ctx, r.rt, s, r.dir)
	if n != nil {
		norm, nerr := containers.NormalizeImageID(id)
		err = errors.Join(err, nerr)
		r.rec.Setup.Containers = append(r.rec.Setup.Containers, Container{Name: s.Name, Image: norm, Argv: s.Args})
	}
	return n, r.step("start "+s.Name, err)
}

// block waits for the connect and injects each of ts at its time: a stop
// of relay-1, a rule through n, or the query of each call's relay.
func (r *runner) block(ctx context.Context, n *NFT, c Call, ts []Timed) error {
	at, err := r.connect(ctx, c)
	if err != nil {
		return err
	}
	for _, in := range ts {
		r.until(at.Add(in.After))
		switch {
		case in.ID == queryID:
			err = r.queryCalls(ctx, c)
		case in.Kind == "stop-relay":
			err = r.stopRelay(ctx)
		case in.Kind == "pause":
			err = r.pauseRelay(ctx)
		default:
			err = r.inject(ctx, n, in.ID, in.Kind, in.Rule)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// connect waits for c's connect and records it, once.
func (r *runner) connect(ctx context.Context, c Call) (time.Time, error) {
	if !r.rec.Call.Connect.IsZero() {
		return r.rec.Call.Connect, nil
	}
	at, err := r.waitConnect(ctx, c)
	r.rec.Call.Connect = at
	return at, r.step("call connect", err)
}

// waitConnect waits for c's connect in the capture; it changes nothing
// in r.
func (r *runner) waitConnect(ctx context.Context, c Call) (time.Time, error) {
	callee, _ := r.t.UA(c.Callee)
	return r.d.waitConnect(ctx, filepath.Join(r.dir, "capture/bridge.pcap"), netip.AddrPortFrom(callee.IP, r.t.SIPPort),
		r.captureEnded, 30*time.Second)
}

// until sleeps until t.
func (r *runner) until(t time.Time) {
	if d := t.Sub(r.d.now()); d > 0 {
		r.d.sleep(d)
	}
}

// inject loads rule as injection id of kind. One nft did not take is
// recorded, not an error: the call goes on, for its evidence.
func (r *runner) inject(ctx context.Context, n *NFT, id string, kind runjson.InjectionKind, rule string) error {
	if err := ctx.Err(); err != nil {
		return r.step("inject "+id, err)
	}
	return r.recordInjection(n.Inject(id, kind, rule))
}

// recordInjection records in, made through nftclock; err is the write of
// its readings.
func (r *runner) recordInjection(in runjson.Injection, err error) error {
	r.rec.Call.Injections = append(r.rec.Call.Injections, in)
	if in.Observed {
		r.logf("inject %s: [%s, %s], %.3f ms wide", in.ID, in.EMin.Format(time.RFC3339Nano), in.EMax.Format(time.RFC3339Nano), *in.WidthMs)
	} else {
		r.logf("inject %s: not observed: %s", in.ID, in.NotObservedReason)
	}
	return r.step("write "+string(in.Readings), err)
}

// count reads the counter of each injected rule after the call; a rule
// did not exist before, so it starts at 0. A counter it cannot read is a
// problem of the run, which keeps the rest of its evidence.
func (r *runner) count(n *NFT) error {
	for i, in := range r.rec.Call.Injections {
		after, err := n.Counter(string(in.ID))
		if err != nil {
			r.problem(fmt.Sprintf("counter of injection %s: %v", in.ID, err))
			continue
		}
		r.rec.Call.Injections[i].NFTCounter = &runjson.NFTCounter{After: after}
		r.logf("counter %s: %d packets", in.ID, after)
	}
	return nil
}

// closeNFT ends nftclock and its container, and saves the container's
// stderr as its log.
func (r *runner) closeNFT(n *NFT) error {
	stderr, err := n.Close()
	r.live--
	name := containerName(r.t, "nft-helper")
	err = errors.Join(err, os.WriteFile(filepath.Join(r.dir, "logs", name+".log"), []byte(r.masked(stderr)), 0o644))
	return r.step("stop "+name, err)
}
