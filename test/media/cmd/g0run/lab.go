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

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/labctl"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const labUsage = `usage: g0run lab m01 -state DIR -out DIR [-duration 20s] [-lock-fd N] [-run-id ID] [-reverted FILE] [-g2 G2DIR [-g2-mark ID] [-worker-c FILE] [-g2cfg-from FILE | -g2cfg-to FILE]]
       g0run lab variant -case C [-variant V] -purpose baseline|check|calibration|robustness|formal [-netem-delay-ms N] [-netem-jitter-ms N] [-plan PLAN [-series N] [-attempt N]] [-ready READY] -oracle FILE [-seed N] -state DIR -out DIR [-duration 20s] [-lock-fd N] [-run-id ID] [-g2 G2DIR [-g2-mark ID] [-worker-c FILE]]

lab m01 calls ua-b from ua-a on the G0b lab of the current build in the
state directory DIR, then writes the smoke checks, each gate and the
seven parts of the run's verdict to DIR/smoke.txt and stdout, and the
run's record to DIR/run.json, which the evidence part holds to valid.
It is a smoke check with the lab's gates, not a design 8.1 verdict. It
takes the lab lock, or with -lock-fd the one its parent holds on fd N.
With -reverted, FILE is where the driver keeps the output of labctl
worker-revert when it reverts a worker while the call goes on: run.json
then names that VM, whose own readings go with the revert.
With -g2cfg-from the driver upgrades the chart while the call goes on:
Kamailio must have the older chart's g2.cfg, FILE, at the start, and at
the end this build's or, when the upgrade did not run, still FILE.
-g2cfg-to is for a rollback, the other way round.
lab variant runs the call as item C, variant V, of the G0b baseline, X01,
M15-P2, N01, N02, M04, M10, M11, M16, M17, M19, NG05, NG11, NG15, F05 or
M01-DTLS, with FILE's sha256 and the seed N, random by default. X01 and
M15-P2 need -g2 and -purpose check or formal, and the others run only with
-purpose formal. It writes checks.txt in place of smoke.txt. g0run suite analyze
judges the run; until then its outcome says it is not judged. A check
run's outcome also says it counts toward no baseline.
A calibration run records, in place of the outcome and FILE's sha256,
that g0run suite analyze measures it. A robustness run is M20 port-block
or stop-relay under netem jitter, of a delay of 150 ms and a jitter of
140 ms unless -netem-delay-ms and -netem-jitter-ms give those of its
suite. A formal run is attempt N, 1 by default, of series N of a case on
the G2 path: it needs -g2 and -plan, whose file's sha256 run.json
records, and runs under the netem flags, which must not give a stress
run's jitter, and for M15-P2, M19 and NG15 must give 150 ms and 70 ms.
path judge -formal judges it, but M04, M10, M11, M16, M17, NG05 and NG11 have
judges of their own. M10 and M11 need -ready: the run creates READY.wait and
places M10's second call, ua-c's to ua-d beside the first, or M11's call once
the driver wrote the file READY.
With -g2 the call goes through the chart's Kamailio and relays, which
G2DIR's endpointownerships.json and relayepochs.json describe, in place
of G0b's own, on the images its images-*.txt list; with -g2-mark it
starts on, and leaves, the needs-revert mark of run ID, which installed
them. With -worker-c the lab has worker-c, whose record labctl
create-worker-c wrote to FILE, in place of worker-a.
Exit status: 0 when the verdict holds, 1 when the run or any part
failed, 2 for a usage error.`

// vmUser is the login on the lab VMs.
const vmUser = "dravoip"

// runLab and newRunID are seams for tests.
var (
	runLab   = g0b.RunM01
	newRunID = lab.NewRunID
	labDeps  = defaultDeps
)

type labArgs struct {
	kind, state, out, runID, g2, g2Mark, workerC, reverted, cfgFrom, cfgTo string
	lockFD                                                                 int
	call                                                                   g0a.Call
	// item is lab variant's; its oracle and plan are read before the run.
	item         *g0b.Item
	oracle, plan string
}

func parseLab(args []string) (labArgs, error) {
	a := labArgs{call: g0a.Call{Caller: "ua-a", Callee: "ua-b"}, lockFD: -1}
	if len(args) == 0 || args[0] != "m01" && args[0] != "variant" {
		return a, errors.New("no m01 or variant")
	}
	a.kind = args[0]
	f := flag.NewFlagSet("lab "+a.kind, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&a.state, "state", "", "")
	f.StringVar(&a.out, "out", "", "")
	f.StringVar(&a.runID, "run-id", "", "")
	f.IntVar(&a.lockFD, "lock-fd", -1, "")
	f.StringVar(&a.g2, "g2", "", "")
	f.StringVar(&a.g2Mark, "g2-mark", "", "")
	f.StringVar(&a.workerC, "worker-c", "", "")
	f.DurationVar(&a.call.Duration, "duration", 20*time.Second, "")
	var caseID, variant, purpose, ready string
	var seed uint64
	series, attempt := 1, 1
	nm := lab.DefaultNetem
	if a.kind == "m01" {
		f.StringVar(&a.reverted, "reverted", "", "")
		f.StringVar(&a.cfgFrom, "g2cfg-from", "", "")
		f.StringVar(&a.cfgTo, "g2cfg-to", "", "")
	} else {
		f.Int64Var(&nm.DelayMs, "netem-delay-ms", nm.DelayMs, "")
		f.Int64Var(&nm.JitterMs, "netem-jitter-ms", nm.JitterMs, "")
		f.StringVar(&caseID, "case", "", "")
		f.StringVar(&variant, "variant", "", "")
		f.StringVar(&purpose, "purpose", "", "")
		f.StringVar(&a.oracle, "oracle", "", "")
		f.Uint64Var(&seed, "seed", rand.Uint64N(1<<53), "")
		f.StringVar(&a.plan, "plan", "", "")
		f.IntVar(&series, "series", series, "")
		f.IntVar(&attempt, "attempt", attempt, "")
		f.StringVar(&ready, "ready", "", "")
	}
	if err := f.Parse(args[1:]); err != nil {
		return a, err
	}
	if a.kind == "variant" {
		it, ok := baseline.Find("g0b", caseID, variant)
		switch {
		case !ok:
			return a, fmt.Errorf("no G0b item %q, variant %q", caseID, variant)
		case caseID == "X01" && a.g2 == "":
			return a, errors.New("lab variant -case X01 needs -g2: G0b's own Kamailio does not fork")
		case caseID == "M15-P2" && a.g2 == "":
			return a, errors.New("lab variant -case M15-P2 needs -g2: G0b's own Kamailio answers UPDATE with 488")
		case a.oracle == "":
			return a, errors.New("lab variant needs -oracle")
		case !slices.Contains([]string{"baseline", "check", "calibration", "robustness", "formal"}, purpose):
			return a, fmt.Errorf("lab variant needs -purpose baseline, check, calibration, robustness or formal, not %q", purpose)
		case (caseID == "X01" || caseID == "M15-P2") && purpose != "check" && purpose != "formal":
			return a, fmt.Errorf("lab variant -case %[1]s runs only with -purpose check or formal, not %[2]q: %[1]s is in no G0b baseline", caseID, purpose)
		case slices.Contains([]string{"N01", "N02", "M04", "M10", "M11", "M16", "M17", "M19", "NG05", "NG11", "NG15", "F05", "M01-DTLS"}, caseID) && purpose != "formal":
			return a, fmt.Errorf("lab variant -case %[1]s runs only with -purpose formal, not %[2]q: %[1]s is no G0b item of run.json", caseID, purpose)
		case (caseID == "M10" || caseID == "M11") != (ready != ""):
			return a, errors.New("lab variant needs -ready for M10 and M11, and for them alone")
		case purpose == "robustness" && !robust(it):
			return a, fmt.Errorf("lab variant -purpose robustness runs M20 port-block or stop-relay, not %s %q", caseID, variant)
		case purpose != "robustness" && purpose != "formal" && nm != lab.DefaultNetem:
			return a, errors.New("-netem-delay-ms and -netem-jitter-ms are for -purpose robustness or formal")
		case purpose != "formal" && (a.plan != "" || series != 1 || attempt != 1):
			return a, errors.New("-plan, -series and -attempt are for -purpose formal")
		case purpose == "formal" && (a.g2 == "" || a.plan == ""):
			return a, errors.New("lab variant -purpose formal needs -g2 and -plan")
		case purpose == "formal" && (series < 1 || attempt < 1 || attempt > 3):
			return a, fmt.Errorf("series %d, attempt %d: want a series from 1 and an attempt of 1 to 3", series, attempt)
		case g0b.NeedsFormalNetem(caseID) && purpose == "formal" && nm != g0b.FormalNetem:
			return a, fmt.Errorf("lab variant -case %s -purpose formal needs -netem-delay-ms %d and -netem-jitter-ms %d", caseID, g0b.FormalNetem.DelayMs, g0b.FormalNetem.JitterMs)
		case purpose == "formal" && nm.Stress():
			return a, fmt.Errorf("netem jitter %d ms is a stress run's, over %d ms, not a formal run's", nm.JitterMs, lab.StressJitterMs)
		}
		if err := nm.Check(); err != nil {
			return a, err
		}
		a.item = &g0b.Item{Item: it, Seed: seed, Purpose: runjson.Purpose(purpose), Netem: &nm, Series: series, Attempt: attempt, Ready: ready}
	}
	switch {
	case a.state == "" || a.out == "":
		return a, fmt.Errorf("lab %s needs -state and -out", a.kind)
	case a.workerC != "" && a.g2 == "":
		return a, errors.New("-worker-c needs -g2")
	case a.g2 == "" && a.cfgFrom+a.cfgTo != "" || a.cfgFrom != "" && a.cfgTo != "":
		return a, errors.New("-g2cfg-from and -g2cfg-to need -g2, and exclude each other")
	case f.NArg() > 0:
		return a, fmt.Errorf("unexpected %q", f.Args())
	case a.runID != "" && !lab.RunIDForm.MatchString(a.runID):
		return a, fmt.Errorf("run ID %q is not of the form 20060102T150405Z-abcd", a.runID)
	}
	_, err := g0a.CallerArgs(topology.G0b(), a.call)
	return a, err
}

// defaultDeps are the lab of the current build in stateDir: its record,
// when there is one, and its ssh key. Without a current build the record
// stays empty, and the lab-build gate holds the run back.
func defaultDeps(stateDir string) g0b.Deps {
	t0 := time.Now()
	d := g0b.Deps{Exec: lab.LocalExec(), Start: lab.LocalStarter(), Lab: lab.G0b(), Topology: topology.G0b(),
		StateDir: stateDir, Commits: toolCommits(), Now: time.Now, Mono: func() time.Duration { return time.Since(t0) },
		Sleep: func(ctx context.Context, dt time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(dt):
				return nil
			}
		}}
	if s, err := labctl.LoadState(stateDir); err == nil && s.Current != nil {
		dir := filepath.Join(stateDir, "builds", s.Current.StateFile.BuildID)
		if b, err := os.ReadFile(filepath.Join(dir, "build.json")); err == nil && json.Unmarshal(b, &d.Build) == nil {
			d.SSH = lab.SSH{User: vmUser, Key: filepath.Join(dir, "ssh", "id_ed25519"), KnownHosts: filepath.Join(dir, "ssh", "known_hosts")}
		}
	}
	return d
}

// toolCommits are the commits of the test and the analyzer: the one make
// lab-tools built g0run from, which labctl version prints, as both are
// linked with it.
func toolCommits() runjson.Commits {
	var out bytes.Buffer
	labctl.Main([]string{"version"}, &out, io.Discard)
	return commitsOf(out.String())
}

// commitsOf reads the commit and whether its tree was dirty from labctl
// version's output.
func commitsOf(version string) runjson.Commits {
	var c runjson.Commits
	for l := range strings.Lines(version) {
		k, v, _ := strings.Cut(strings.TrimSpace(l), " ")
		switch k {
		case "commit":
			c.Test, c.Analyzer = runjson.Commit(v), runjson.Commit(v)
		case "dirty":
			c.TestDirty = v == "true"
		}
	}
	return c
}

func labMain(args []string, stdout, stderr io.Writer) int {
	warn := func(err error) { _, _ = fmt.Fprintf(stderr, "g0run: %v\n", err) }
	a, err := parseLab(args)
	if err != nil {
		warn(fmt.Errorf("%w\n%s", err, labUsage))
		return 2
	}
	syscall.Umask(0o077)
	// The ssh key under it must be an absolute path.
	if a.state, err = filepath.Abs(a.state); err != nil {
		warn(err)
		return 1
	}
	if a.item != nil {
		a.item.Oracle, a.item.OracleSHA256, err = oracle.Load(a.oracle)
		if err == nil && a.plan != "" {
			a.item.PlanSHA256, err = lab.FileSHA256(a.plan)
		}
		if err != nil {
			warn(err)
			return 1
		}
	}
	var lock *os.File
	if a.lockFD >= 0 {
		lock, err = labctl.InheritedLock(a.lockFD)
	} else {
		lock, err = labctl.Lock("g0run lab "+a.kind, a.state)
	}
	if err != nil {
		warn(err)
		return 1
	}
	defer func() { _ = lock.Close() }() // never unlocked: an inherited lock is the parent's too
	if a.runID == "" {
		a.runID = newRunID()
	}
	dir, err := filepath.Abs(a.out)
	if err != nil {
		warn(err)
		return 1
	}
	d := labDeps(a.state)
	d.Topology = a.item.Topology(d.Topology)
	if a.workerC != "" {
		if err := d.UseWorkerC(a.workerC); err != nil {
			warn(err)
			return 1
		}
	}
	if a.g2 != "" {
		d.G2, d.G2Mark = true, a.g2Mark
		if d.Topology, err = g2Topology(a.g2, d.Topology); err == nil {
			d.G2Images, err = stageImages(a.g2)
		}
		if err != nil {
			warn(err)
			return 1
		}
	}
	sets, err := g0b.MachineSets(d.Lab, d.Topology, a.call, a.item)
	if err != nil {
		warn(err)
		return 1
	}
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sig)
	ctx, stop := cancelOnSignals(context.Background(), sig)
	defer stop()
	s, err := runLab(ctx, d, g0b.RunContext{RunID: a.runID, Dir: dir, Sets: sets, Item: a.item, Reverted: a.reverted,
		G2CfgFrom: a.cfgFrom, G2CfgTo: a.cfgTo}, a.call)
	if err != nil {
		warn(fmt.Errorf("lab %s: %w", a.kind, err))
		return 1
	}
	if err := report(s, dir, stdout); err != nil {
		warn(err)
		return 1
	}
	if !s.Verdict.OK {
		return 1
	}
	return 0
}

// report writes smoke.txt, or an item's checks.txt, then stdout: what the
// run is, its smoke checks, each gate and the verdict's parts, all from
// the one verdict.
func report(s g0b.Session, dir string, stdout io.Writer) error {
	var b bytes.Buffer
	name := "smoke.txt"
	if it := s.Item; it != nil {
		name = "checks.txt"
		fmt.Fprintf(&b, "G0b %s %s %s run %s on build %s: lab gates of one call, judged by g0run suite analyze\n", it.CaseID, it.Variant, it.Purpose, s.RunID, s.BuildID)
	} else {
		fmt.Fprintf(&b, "G0b M01 run %s on build %s: smoke checks and lab gates of one call, not a design 8.1 verdict\n", s.RunID, s.BuildID)
	}
	_ = g0a.WriteReport(&b, s.Smoke) // a bytes.Buffer does not fail
	var g lab.GatesRecord
	raw, err := os.ReadFile(filepath.Join(dir, "lab", "gates.json"))
	if err == nil {
		err = json.Unmarshal(raw, &g)
	}
	var gates bytes.Buffer
	for _, o := range g.Gates {
		switch {
		case !o.Ran:
			fmt.Fprintf(&gates, "not run gate %s\n", o.Name)
		case o.OK:
			fmt.Fprintf(&gates, "ok gate %s\n", o.Name)
		default:
			fmt.Fprintf(&gates, "failed gate %s: %s\n", o.Name, o.Reason)
		}
	}
	b.Write(gates.Bytes())
	for _, p := range s.Verdict.Parts {
		if p.OK {
			fmt.Fprintf(&b, "ok part %s\n", p.Name)
		} else {
			fmt.Fprintf(&b, "failed part %s: %v\n", p.Name, p.Reasons)
		}
	}
	fmt.Fprintf(&b, "verdict ok %v\n", s.Verdict.OK)
	err = errors.Join(err, os.WriteFile(filepath.Join(dir, "lab", "gates.txt"), gates.Bytes(), 0o600))
	err = errors.Join(err, os.WriteFile(filepath.Join(dir, name), b.Bytes(), 0o600))
	_, werr := stdout.Write(b.Bytes())
	return errors.Join(err, werr)
}

// cancelOnSignals cancels the run at the first signal and aborts its
// stops and teardown at the second: SIGHUP counts too, as a lost ssh
// session must not leave the run's root tcpdump behind.
func cancelOnSignals(parent context.Context, sig <-chan os.Signal) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	abort := make(chan struct{})
	done := make(chan struct{})
	go func() {
		for n := 0; n < 2; n++ {
			select {
			case <-sig:
			case <-done:
				return
			}
			if n == 0 {
				cancel()
			} else {
				close(abort)
			}
		}
	}()
	return g0b.WithAbort(ctx, abort), func() { cancel(); close(done) }
}

// g2Topology is t with the relays of the G2 path that dir's
// endpointownerships.json and relayepochs.json describe, but no relay of
// an owner before a record's last, which D13's transfer leaves behind, nor
// of a retired block whose Pod dir's relaypods.json, if there, does not list.
func g2Topology(dir string, t topology.Topology) (topology.Topology, error) {
	var eos v1alpha1.EndpointOwnershipList
	var epochs v1alpha1.RelayEpochList
	var pods *corev1.PodList
	files := map[string]any{"endpointownerships.json": &eos, "relayepochs.json": &epochs, "relaypods.json": &pods}
	for name, v := range files {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if name == "relaypods.json" && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil {
			err = json.Unmarshal(b, v)
		}
		if err != nil {
			return topology.Topology{}, fmt.Errorf("the G2 path: %w", err)
		}
	}
	res := g2.OfOwner(eos.Items, epochs.Items)
	if pods != nil {
		res = g2.InService(eos.Items, res, pods.Items)
	}
	return g2.Relays(t, eos.Items, res)
}

// stageImages are the images the G2 path's stage loaded on cp and both
// workers, which dir's images-cp.txt, images-worker-a.txt and
// images-worker-b.txt list.
func stageImages(dir string) ([]string, error) {
	var lists [][]byte
	for _, vm := range []string{"cp", "worker-a", "worker-b"} {
		b, err := os.ReadFile(filepath.Join(dir, "images-"+vm+".txt"))
		if err != nil {
			return nil, fmt.Errorf("the G2 path: %w", err)
		}
		lists = append(lists, b)
	}
	return g0b.StageRefs(lists...), nil
}
