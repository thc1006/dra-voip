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
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// SelfTests are the Kamailio configs of the oracle's self-tests that
// differ from M01 in that alone.
var SelfTests = map[string]kamailiocfg.Variant{
	"1": {NoRelay: true},
	"2": {AnswerOnly: true},
	"3": {OfferFlags: []string{kamailiocfg.EchoBackwards}},
}

// PauseEnv is the environment of the callee's wrapper in T8 1.5s of call
// c: it stops pjsua for 1.5 s mid-call.
func PauseEnv(c Call) map[string]string {
	return map[string]string{"PJSUA_PAUSE_AT_MS": fmt.Sprint((c.Duration / 2).Milliseconds()), "PJSUA_PAUSE_FOR_MS": "1500"}
}

// killAt is the wrapper's setting for when it kills pjsua, in ms after
// the connect.
const killAt = "PJSUA_KILL_AT_MS"

// t8PauseAt is when T8 400ms stops the callee, after the connect: just
// after the port block, which comes InjectAfter after it.
const t8PauseAt = InjectAfter + 100*time.Millisecond

// BlockPauseEnv is the callee wrapper's environment in T8 400ms: a 400 ms
// stop just after the port block, in the span the recording anchors
// check.
func BlockPauseEnv() map[string]string {
	return map[string]string{"PJSUA_PAUSE_AT_MS": fmt.Sprint(t8PauseAt.Milliseconds()), "PJSUA_PAUSE_FOR_MS": "400"}
}

// KillEnv is the environment of the callee's wrapper in T6 kill of call c:
// counted from the connect, it kills pjsua with SIGKILL 5 s after the
// call, which the caller ends c's duration after the connect.
func KillEnv(c Call) map[string]string {
	return map[string]string{killAt: fmt.Sprint((c.Duration + 5*time.Second).Milliseconds())}
}

// Bins are the host paths of the tools a run mounts or runs: nftclock
// where an item injects, pidwatch where it stops relay-1, ngquery where
// it queries relay-1, injector where it sends RTP of its own.
type Bins struct{ Nftclock, Pidwatch, Ngquery, Injector string }

// RunItem runs call c as RunM01 does, as variant of item caseID of the G0
// baseline, with the tools at bins, for purpose. seed picks what the item
// leaves to chance, and the play files have tone tn.
func RunItem(ctx context.Context, rt *containers.Runtime, td Tcpdump, dir, runID string, c Call, bins Bins, caseID, variant string, seed uint64, purpose runjson.Purpose, tn Tone) (Session, error) {
	d := defaultDeps(rt, td)
	d.tone = tn
	d.cleanNetns = cleanNetnsFor(rt.Name, purpose)
	return runItem(ctx, d, dir, runID, c, bins, caseID, variant, seed)
}

// cleanNetnsFor says whether a run of purpose on runtime must start in a
// netns without ct rules or a nat chain, as Validate holds it to.
func cleanNetnsFor(runtime string, purpose runjson.Purpose) bool {
	return runtime != "docker" && (purpose == "baseline" || purpose == "calibration")
}

func runItem(ctx context.Context, d deps, dir, runID string, c Call, bins Bins, caseID, variant string, seed uint64) (Session, error) {
	d.seed, d.ngquery = seed, bins.Ngquery
	switch caseID {
	case "M01":
		return runSession(ctx, d, topology.G0a(), dir, runID, c)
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
			m := SelfTest4aMix(t)
			d.mix = &m
			return runSession(ctx, d, t, dir, runID, c)
		}
		switch variant {
		case "4b":
			return runForeignRTP(ctx, d, dir, runID, c, bins.Injector)
		case "5":
			d.variant = kamailiocfg.Variant{OfferFlags: []string{kamailiocfg.ForceTranscoding}}
			return runSession(ctx, d, t, dir, runID, c)
		}
		v, ok := SelfTests[variant]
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
			return runStopRelay(ctx, stopRelayDeps(d, c, bins.Pidwatch), dir, runID, c, InjectAfter, nil)
		case "wrong-advertised-ip":
			d.advertise, d.nft, d.marks = WrongAdvertisedIP, true, bins.Injector
			return runSession(ctx, d, topology.G0a(), dir, runID, c)
		}
	case "T6":
		switch variant {
		case "kill":
			d.calleeEnv = KillEnv(c)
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
		d.pauseAt = InjectAfter - 1500*time.Millisecond
		return runStopRelay(ctx, d, dir, runID, c, InjectAfter, nil)
	case "T8":
		switch variant {
		case "1.5s":
			d.calleeEnv = PauseEnv(c)
			return runSession(ctx, d, topology.G0a(), dir, runID, c)
		case "400ms":
			d.calleeEnv = BlockPauseEnv()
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
		return runStopRelay(ctx, d, dir, runID, c, InjectAfter, nil)
	case "F05":
		return runF05(ctx, d, dir, runID, c, bins.Injector, variant)
	case "N01", "N02":
		if m := NATModes[caseID]; variant == string(m) {
			return runNAT(ctx, d, dir, runID, c, m, false)
		}
	case "T9":
		// The forged RTP runs for the call's duration less 10 s from the
		// injector's start.
		return runStopRelay(ctx, stopRelayDeps(d, c, bins.Pidwatch), dir, runID, c, InjectAfter, func(ctx context.Context, r *runner) error {
			return r.forge(ctx, c, bins.Injector, c.Duration-InjectAfter-2*time.Second)
		})
	case "T5":
		t := topology.G0a()
		pre, err := PreBlockRule(t, c, variant)
		if err != nil {
			return Session{}, err
		}
		if variant == "stop-relay" {
			return runTimed(ctx, stopRelayDeps(d, c, bins.Pidwatch), dir, runID, c, bins.Nftclock,
				[]Timed{{PreBlockAfter, PreBlockID, "pre-block", pre}, {InjectAfter, StopID, "stop-relay", ""}})
		}
		rule, _ := PortBlockRule(t, c)
		return runTimed(ctx, d, dir, runID, c, bins.Nftclock,
			[]Timed{{PreBlockAfter, PreBlockID, "pre-block", pre}, {InjectAfter, BlockID, "port-block", rule}})
	case "T7":
		rule, err := HalfBlockRule(topology.G0a(), c)
		if err != nil {
			return Session{}, err
		}
		return runTimed(ctx, d, dir, runID, c, bins.Nftclock, []Timed{{InjectAfter, BlockID, "half-block", rule}})
	}
	return Session{}, fmt.Errorf("g0a does not run item %s, variant %q", caseID, variant)
}

// The callee's wrapper counts its schedule from the connect time in
// ConnectFile, which giveConnect writes to the callee's in directory.
const (
	ConnectFileEnv = "PJSUA_CONNECT_FILE"
	ConnectFile    = "/in/connect"
)

// ConnectTime is the line of ConnectFile for a connect at at: its time as
// bash's EPOCHREALTIME prints it.
func ConnectTime(at time.Time) string {
	return fmt.Sprintf("%d.%06d\n", at.Unix(), at.Nanosecond()/1000)
}

// giveConnect waits for c's connect and writes its time for the callee's
// wrapper.
func (r *runner) giveConnect(ctx context.Context, c Call) error {
	at, err := r.connect(ctx, c)
	if err != nil {
		return err
	}
	path := filepath.Join(r.dir, c.Callee, "in", filepath.Base(ConnectFile))
	err = os.WriteFile(path+".tmp", []byte(ConnectTime(at)), 0o644)
	if err == nil {
		err = os.Rename(path+".tmp", path)
	}
	return r.step("give "+c.Callee+" the connect", err)
}

// checkConnect records a problem unless the callee's wrapper.log counts
// from the connect time giveConnect wrote.
func (r *runner) checkConnect(c Call) {
	if err := CheckConnect(r.dir, c.Callee); err != nil {
		r.problem(fmt.Sprintf("the callee's schedule does not count from the connect: %v", err))
	}
}

// CheckConnect returns why the wrapper.log of callee, in the run in dir,
// does not count from the time in the callee's ConnectFile, or nil.
func CheckConnect(dir, callee string) error {
	want, err := os.ReadFile(filepath.Join(dir, callee, "in", filepath.Base(ConnectFile)))
	log, lerr := os.ReadFile(filepath.Join(dir, callee, "out", "wrapper.log"))
	if err = errors.Join(err, lerr); err != nil {
		return err
	}
	for l := range strings.Lines(string(log)) {
		if f := strings.Fields(l); len(f) == 4 && f[2] == "CONNECT" {
			if f[0] == strings.TrimSpace(string(want)) {
				return nil
			}
			return fmt.Errorf("its CONNECT line has %s, not %s", f[0], strings.TrimSpace(string(want)))
		}
	}
	return errors.New("wrapper.log has no CONNECT line")
}

// checkWrapper holds back a run whose callee has a schedule when the
// pjsua image's wrapper does not read ConnectFileEnv: an older wrapper
// counts the schedule from pjsua's start.
func (r *runner) checkWrapper(ctx context.Context) error {
	if len(r.d.calleeEnv) == 0 {
		return nil
	}
	const step = "check the pjsua wrapper"
	s := containers.Spec{Name: containerName(r.t, "wrapper-check"), Image: PjsuaImage, Labels: r.labels,
		Args: []string{"grep", "-q", ConnectFileEnv, "/usr/local/bin/pjsua-wrapper"}}
	if err := r.room(); err != nil {
		return r.step(step, err)
	}
	r.containers = append(r.containers, s.Name)
	r.live++
	_, err := r.rt.RunOnce(ctx, r.byID(s))
	r.live--
	var exit *containers.ExitError
	if !errors.As(err, &exit) || exit.Code != 1 {
		return r.step(step, err)
	}
	return r.notStarted(ctx, step, runjson.Reason(judge.PreconditionImageID.Reason("the wrapper of "+PjsuaImage+" does not read "+ConnectFileEnv)))
}

// SelfTest4aMix is the third tone self-test 4a mixes into the callee's
// play file: ua-c's, from the fifth second.
func SelfTest4aMix(t topology.Topology) playfile.Mix {
	third, _ := t.UA("ua-c")
	return playfile.Mix{Freq: tone.Frequencies[third.Tone], FromSecond: 5}
}
