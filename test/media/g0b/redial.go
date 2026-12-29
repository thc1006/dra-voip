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
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// On the G2 path the second call of an item that is apart is placed again, up to
// redials times and until redialFor after the first, until Kamailio picks
// another relay for it than for the first. Both calls are redialExtra
// longer, which leaves 10 s for the last try's answer.
const (
	redials     = 8
	redialFor   = 50 * time.Second
	redialExtra = 60 * time.Second
)

// drainedTry is how long after a try of the second call the next one starts in
// an item that drains: two rounds of a node, longer than a try, so that each
// reaches the relay at the same point of a round.
const drainedTry = 10 * time.Second

// secondCallFile is where such a run keeps its secondCall.
const secondCallFile = "lab/second-call.json"

// firstCallFile is where a run that placeFirst placed keeps the pick of
// each try of its first call, the last of which is the call.
const firstCallFile = "lab/first-call.json"

// errOtherRelay is why the call that a run judges was never placed.
var errOtherRelay = errors.New("no try of the first call got the relay that the run needs")

// again sets the captures of try n of the first call aside and returns the
// end of the bridge capture that it started in their place.
type again func(ctx context.Context, n int) (<-chan struct{}, error)

// pick is a call, the relay Kamailio picked for it and when its INVITE was
// captured.
type pick struct {
	CallID string    `json:"callId"`
	Relay  string    `json:"relay"`
	At     time.Time `json:"at"`
}

// secondCall is the pick of a run's first call and those of each try of
// its second, the last of which is the call once its caller got a 2xx,
// with To tag ToTag. With Same that is the first try that the first call's
// relay was offered, else the first that another relay took.
type secondCall struct {
	First pick   `json:"first"`
	Same  bool   `json:"same,omitempty"`
	Tries []pick `json:"tries"`
	ToTag string `json:"toTag,omitempty"`
}

func (s secondCall) write(dir string) error {
	return lab.WriteRecord(filepath.Join(dir, secondCallFile), s)
}

// failed is why s's last try, without a relay of its own, is the last that
// a run places, or nil.
func (s secondCall) failed() error {
	n := len(s.Tries)
	p := s.Tries[n-1]
	if s.Same {
		if p.Relay != s.First.Relay && n >= redials {
			return fmt.Errorf("none of the second call's %d tries was offered to %s, the relay of the first call", n, s.First.Relay)
		}
		return nil
	}
	switch after := p.At.Sub(s.First.At); {
	case after > redialFor:
		return fmt.Errorf("the second call's try %d came %v after the first call, over %v", n, after, redialFor)
	case p.Relay == s.First.Relay && n >= redials:
		return fmt.Errorf("the relay was %s for the first call and for each of %d tries of the second", p.Relay, n)
	}
	return nil
}

// Unprepared is the verdict of r, the run in dir of an item that is apart,
// when it ended before its second call was answered, or nil.
func Unprepared(dir string, r runjson.Run) *runjson.Verdict {
	if !itemOf(r).apart() {
		return nil
	}
	s, err := readSecondCall(dir)
	if err != nil || len(s.Tries) == 0 || s.ToTag != "" {
		return nil
	}
	if err = s.failed(); err == nil {
		err = fmt.Errorf("the run ended after try %d of the second call, before it was answered", len(s.Tries))
	}
	return &runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: []runjson.Reason{runjson.Reason(judge.ExecutionPremise.Reason(err.Error()))}}
}

func readSecondCall(dir string) (secondCall, error) {
	var s secondCall
	b, err := os.ReadFile(filepath.Join(dir, secondCallFile))
	if err == nil {
		err = json.Unmarshal(b, &s)
	}
	if err != nil {
		return s, fmt.Errorf("the tries of the second call: %w", err)
	}
	return s, nil
}

// placeApart places the second call of the run in dir with place until its
// relay is not first's, or with same until it is, and gives up each other
// try n with drop. It keeps each try in secondCallFile as it is placed, and
// returns them.
func placeApart(dir string, first pick, same bool, place func(last string) (pick, error), drop func(n int) error) (secondCall, error) {
	s := secondCall{First: first, Same: same}
	last := ""
	for n := 1; ; n++ {
		p, err := place(last)
		if err != nil {
			return s, err
		}
		s.Tries = append(s.Tries, p)
		if err := errors.Join(s.write(dir), s.failed()); err != nil || (p.Relay == first.Relay) == same {
			return s, err
		}
		if err := drop(n); err != nil {
			return s, fmt.Errorf("give up try %d of the second call: %w", n, err)
		}
		last = p.CallID
	}
}

// placeByPick places the calls of a run of an item that is pinned or apart
// on the G2 path, with uas, their callees and then their callers, as
// placeFirst and startApart do. It returns the end of the bridge capture.
func (o labOps) placeByPick(ctx context.Context, rc RunContext, c g0a.Call, uas []uaRun, start func(uaRun) error, redo again, ended <-chan struct{}) (<-chan struct{}, error) {
	calls, pcap := rc.Item.calls(c), filepath.Join(rc.Dir, "capture", "bridge.pcap")
	var first pick
	var err error
	if rc.Item.pinned() {
		first, ended, err = o.placeFirst(ctx, rc, c, uas[0], uas[len(calls)], start, redo, ended)
	} else if err = errors.Join(start(uas[0]), start(uas[len(calls)])); err == nil {
		first, err = o.waitPick(ctx, pcap, o.d.Topology, c, "", g0a.ChosenRelay)
	}
	if err != nil || !rc.Item.apart() {
		return ended, err
	}
	return ended, o.startApart(ctx, rc, calls, first, uas[1], uas[3], pcap, start)
}

// placeFirst places call c, of callee to answer and caller, with start
// until Kamailio picks the relay that c has in G0b, up to redials times. In
// an item that fails over the pick is the relay it offers the call first,
// and in M11 the driver first has that relay hold its drain.
// The caller ends each other try with a BYE, the run keeps its outputs in
// out-N, and redo takes it out of the run's captures, so that they hold only
// the last. It returns that try and the end of the bridge capture, which is
// ended until the first redo.
func (o labOps) placeFirst(ctx context.Context, rc RunContext, c g0a.Call, callee, caller uaRun, start func(uaRun) error, redo again, ended <-chan struct{}) (pick, <-chan struct{}, error) {
	t, pcap := o.d.Topology, filepath.Join(rc.Dir, "capture", "bridge.pcap")
	g0 := topology.G0b()
	want, err := g0.Relay(g0.Sets[c.Caller])
	er, rerr := t.UA(c.Caller)
	ee, eerr := t.UA(c.Callee)
	if err := errors.Join(err, rerr, eerr); err != nil {
		return pick{}, ended, err
	}
	relayOf := g0a.ChosenRelay
	if rc.Item.failsOver() {
		relayOf = g0a.OfferedRelay
	}
	if rc.Item.CaseID == "M11" {
		if err := o.waitReady(ctx, rc.Item.Ready); err != nil {
			return pick{}, ended, err
		}
	}
	var tries []pick
	for n := 1; ; n++ {
		if err := errors.Join(start(callee), start(caller)); err != nil {
			return pick{}, ended, err
		}
		p, err := o.waitPick(ctx, pcap, t, c, "", relayOf)
		if err != nil {
			return pick{}, ended, err
		}
		tries = append(tries, p)
		if err := lab.WriteRecord(filepath.Join(rc.Dir, firstCallFile), tries); err != nil || p.Relay == want.Name {
			return p, ended, err
		}
		// Hung up before it connects, it would end without a BYE.
		_, err = g0a.WaitConnect(ctx, pcap, netip.AddrPortFrom(ee.IP, t.SIPPort), ended, 30*time.Second)
		if err == nil {
			err = o.dropUA(ctx, rc, caller, n)
		}
		if err == nil {
			_, err = g0a.WaitCallEnd(ctx, pcap, netip.AddrPortFrom(er.IP, t.SIPPort), ended, 10*time.Second)
		}
		if err == nil {
			err = o.dropUA(ctx, rc, callee, n)
		}
		if err == nil {
			err = o.pullTry(ctx, rc, n, caller.name, callee.name)
		}
		switch {
		case err != nil:
			return p, ended, fmt.Errorf("end try %d of the first call: %w", n, err)
		case n == redials:
			return p, ended, fmt.Errorf("%w, %s: Kamailio picked %s in each of %d", errOtherRelay, want.Name, p.Relay, n)
		}
		if ended, err = redo(ctx, n); err != nil {
			return p, ended, fmt.Errorf("new captures after try %d of the first call: %w", n, err)
		}
	}
}

// startApart starts the second of calls, whose UAs are callee and caller,
// with start as placeApart does, after first, the pick of the first. The
// callee only rings, so a try has a pick but no media, and one given up
// ends at once: Kamailio would go on sending the INVITE of a canceled call
// to a callee that sent no response. The last try is then answered. In an
// item that drains, the driver first readies the first call's relay, the
// last try is the one that relay is offered, and the other relay takes it.
func (o labOps) startApart(ctx context.Context, rc RunContext, calls []g0a.Call, first pick, callee, caller uaRun, pcap string, start func(uaRun) error) error {
	t, relayOf := o.d.Topology, g0a.ChosenRelay
	if rc.Item.drains() {
		relayOf = g0a.OfferedRelay
		if err := o.waitReady(ctx, rc.Item.Ready); err != nil {
			return err
		}
	}
	last, begun := "", o.d.Now()
	s, err := placeApart(rc.Dir, first, rc.Item.drains(), func(given string) (pick, error) {
		last = given
		if rc.Item.drains() && last != "" {
			if err := o.d.Sleep(ctx, drainedTry-o.d.Now().Sub(begun)%drainedTry); err != nil {
				return pick{}, err
			}
		}
		if err := errors.Join(start(callee), start(caller)); err != nil {
			return pick{}, err
		}
		return o.waitPick(ctx, pcap, t, calls[1], last, relayOf)
	}, func(n int) error {
		// The caller first: its hang-up ends the call at the callee too.
		return errors.Join(o.dropUA(ctx, rc, caller, n), o.dropUA(ctx, rc, callee, n))
	})
	if err != nil {
		return err
	}
	// The callee rings only once a relay took the offer.
	if _, err := o.waitPick(ctx, pcap, t, calls[1], last, g0a.ChosenRelay); err != nil {
		return err
	}
	vm, err := o.d.Lab.HostOf(callee.name)
	if err != nil {
		return err
	}
	if err := g0a.AnswerUA(ctx, RemoteRuntime(o.d.Exec, o.d.SSH, vm.Mgmt), callee.spec.Name); err != nil {
		return err
	}
	if s.ToTag, err = o.waitAnswer(ctx, pcap, t, calls[1], s.Tries[len(s.Tries)-1].CallID); err != nil {
		return err
	}
	return s.write(rc.Dir)
}

// readyWait is how long a run waits for the file Ready of its item.
const readyWait = 2 * time.Minute

// waitReady tells the driver by file.wait that the run waits, and waits until
// file exists.
func (o labOps) waitReady(ctx context.Context, file string) error {
	if err := os.WriteFile(file+".wait", nil, 0o644); err != nil {
		return err
	}
	for end := o.d.Now().Add(readyWait); ; {
		if _, err := os.Stat(file); err == nil {
			return nil
		}
		if o.d.Now().After(end) {
			return fmt.Errorf("the driver did not write %s within %v", file, readyWait)
		}
		if err := o.d.Sleep(ctx, 200*time.Millisecond); err != nil {
			return err
		}
	}
}

// waitPick waits up to 10 s for Kamailio's pick for call c, whose Call-ID
// is not last, in pcap, by relayOf.
func (o labOps) waitPick(ctx context.Context, pcap string, t topology.Topology, c g0a.Call, last string, relayOf func([]capture.UDP, topology.Topology, g0a.Call) (topology.Relay, map[string]string, error)) (p pick, err error) {
	err = o.pollCapture(ctx, pcap, func(udps []capture.UDP) error {
		r, offer, err := relayOf(udps, t, c)
		if err != nil {
			return err
		}
		if offer["call-id"] == last {
			return errors.New("it placed no other call")
		}
		at, _, _, _ := g0a.CallTimes(udps, t, c)
		p = pick{offer["call-id"], r.Name, at}
		return nil
	})
	if err != nil {
		return p, fmt.Errorf("no pick for %s's call: %w", c.Caller, err)
	}
	return p, nil
}

// waitAnswer waits up to 10 s for the 2xx to call id of c's caller in pcap
// and returns its To tag.
func (o labOps) waitAnswer(ctx context.Context, pcap string, t topology.Topology, c g0a.Call, id string) (tag string, err error) {
	err = o.pollCapture(ctx, pcap, func(udps []capture.UDP) error {
		invites, err := g0a.CallerInvites(udps, t, c)
		if err != nil {
			return err
		}
		for _, inv := range invites {
			if m, ok := g0a.FinalResponse(udps, inv); ok && inv.Message().CallID == id && m.Status/100 == 2 {
				tag = m.ToTag
				return nil
			}
		}
		return errors.New("no 2xx in the capture")
	})
	if err != nil {
		return "", fmt.Errorf("%s's call %s was not answered: %w", c.Caller, id, err)
	}
	return tag, nil
}

// pollCapture reads pcap for up to 10 s, until done returns nil.
func (o labOps) pollCapture(ctx context.Context, pcap string, done func([]capture.UDP) error) error {
	var err error
	for range 50 {
		var udps []capture.UDP
		if udps, _, err = capture.ReadUDP(pcap); err == nil {
			err = done(udps)
		}
		if err == nil {
			return nil
		}
		if err := o.d.Sleep(ctx, 200*time.Millisecond); err != nil {
			return err
		}
	}
	return err
}

// dropUA stops ua, which hangs up its try n, removes its container and
// gives the next try an empty out directory; that of n stays beside it.
func (o labOps) dropUA(ctx context.Context, rc RunContext, ua uaRun, n int) error {
	vm, err := o.d.Lab.HostOf(ua.name)
	if err != nil {
		return err
	}
	rt := RemoteRuntime(o.d.Exec, o.d.SSH, vm.Mgmt)
	code, err := ua.stop(ctx, rt, ua.spec.Name)
	if err == nil && code != ua.exit {
		err = fmt.Errorf("%s exited %d, want %d", ua.name, code, ua.exit)
	}
	if err == nil {
		err = rt.Remove(ctx, ua.spec.Name)
	}
	if err != nil {
		return err
	}
	out := path.Join(RunsDir, rc.RunID, ua.name, "out")
	_, err = o.d.vm(ctx, vm.Name, "sh", "-c", `mv -- "$1" "$1-$2" && install -d -m 0777 -- "$1"`, "sh", out, fmt.Sprint(n))
	return err
}

// pullTry copies the outputs of try n, which dropUA set aside, of the UAs
// uas to rc's directory.
func (o labOps) pullTry(ctx context.Context, rc RunContext, n int, uas ...string) error {
	for _, ua := range uas {
		vm, err := o.d.Lab.HostOf(ua)
		if err != nil {
			return err
		}
		out := path.Join(ua, fmt.Sprintf("out-%d", n))
		to := filepath.Join(rc.Dir, out)
		if err := os.MkdirAll(to, 0o700); err != nil {
			return err
		}
		if _, err := lab.PullFiles(ctx, o.d.Exec, o.d.SSH, vm.Mgmt, path.Join(RunsDir, rc.RunID, out), to); err != nil {
			return fmt.Errorf("the outputs of %s: %w", ua, err)
		}
	}
	return nil
}

// secondCallJudgment checks, in a judged run r in dir of an item that is
// apart, how its second call was placed: the bridge capture has the tries
// of secondCallFile and no other call of its caller, each was placed before
// M20's stop, or the end of a run without one, and Kamailio picked another
// relay for the last than for the first call, but offered the last to that
// call's relay first in an item that drains. Each try but the last was
// refused, and the last answered under the recorded To tag. What does not
// hold voids, as the premises of M20 do.
func secondCallJudgment(dir string, r runjson.Run) runjson.Judgment {
	j := runjson.Judgment{ID: "path-second-call", Kind: "path", Result: "holds"}
	for _, f := range r.Files {
		if f.ID == "bridge-pcap" || f.ID == "lab-second-call-json" {
			j.Evidence = append(j.Evidence, f.ID)
		}
	}
	if i := slices.IndexFunc(r.Captures, func(c runjson.Capture) bool { return c.PCAP == "bridge-pcap" }); i >= 0 {
		j.EvidenceFrom, j.EvidenceTo = &r.Captures[i].Start, &r.Captures[i].End
	}
	if err := checkSecondCall(dir, r); err != nil {
		j.Result = "void"
		j.Reasons = []runjson.Reason{runjson.Reason(judge.ExecutionPremise.Reason(runjson.Line(g0a.MaskText(dir, err.Error()))))}
	}
	return j
}

func checkSecondCall(dir string, r runjson.Run) error {
	s, err := readSecondCall(dir)
	if err != nil {
		return err
	}
	t, ok, err := runTopology(dir)
	if !ok || err != nil {
		return fmt.Errorf("the topology of Kamailio's picks: %w", cmp.Or(err, fs.ErrNotExist))
	}
	c, err := g0a.ReadCall(dir)
	if err != nil {
		return err
	}
	calls := itemOf(r).calls(c)
	udps, _, err := capture.ReadUDP(filepath.Join(dir, "capture", "bridge.pcap"))
	if err != nil {
		return err
	}
	stop := r.End
	if itemOf(r).stops() {
		i := slices.IndexFunc(r.Injections, func(in runjson.Injection) bool { return in.ID == g0a.StopID })
		if i < 0 || r.Injections[i].EMinMain == nil {
			return errors.New("the relay's stop has no time")
		}
		stop = *r.Injections[i].EMinMain
	}
	invites, err := g0a.CallerInvites(udps, t, calls[1])
	if err != nil {
		return err
	}
	var tries, seen []string
	for _, p := range s.Tries {
		tries = append(tries, p.CallID)
	}
	for _, p := range invites {
		seen = append(seen, p.Message().CallID)
		if !p.At().Before(stop) {
			return fmt.Errorf("the second call was placed at %v, not before the stop at %v", p.At(), stop)
		}
	}
	if !slices.Equal(tries, seen) {
		return fmt.Errorf("the run recorded the second call's tries %q, the bridge saw %q", tries, seen)
	}
	for i, p := range invites {
		m, ok := g0a.FinalResponse(udps, p)
		switch given := i < len(invites)-1; {
		case given && (!ok || m.Status < 300):
			return fmt.Errorf("the second call's try %d, %s, was given up but not refused", i+1, seen[i])
		case !given && (!ok || m.Status/100 != 2 || m.ToTag != s.ToTag):
			return fmt.Errorf("the second call, %s, was not answered under the To tag %q that the run recorded", seen[i], s.ToTag)
		}
	}
	// The readers of the capture take the answered call, now the last try.
	first, _, err1 := g0a.ChosenRelay(udps, t, calls[0])
	second, _, err2 := g0a.ChosenRelay(udps, t, calls[1])
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	if first.Name == second.Name {
		return fmt.Errorf("both calls went through %s", first.Name)
	}
	if itemOf(r).drains() {
		// An offer that a relay took is one that it got.
		if offered, _, _ := g0a.OfferedRelay(udps, t, calls[1]); offered.Name != first.Name {
			return fmt.Errorf("the second call was offered to %s first, not to %s, the relay of the first call", offered.Name, first.Name)
		}
	}
	return nil
}
