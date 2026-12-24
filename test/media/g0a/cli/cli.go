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

// Package cli is g0run, which runs the G0a media smoke call on rootless
// podman or docker and measures the NG requests of a finished one. It is a
// package so that tests run the smoke as g0run does.
package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const usage = `usage: g0run m01 (-out DIR | -out-root DIR) [-duration 20s] [-min-available GiB]
                 [-network NAME -subnet CIDR (-relay IP -relay-ng-port PORT -relay-media FIRST-LAST
                  -relay-image ID[=REF] -relay-argv JSON)... [-offer-flag FLAG]...]
                 [-podman-root DIR -podman-runroot DIR]
       g0run portblock (-out DIR | -out-root DIR) [-min-available GiB] [-nftclock PATH]
                 [-podman-root DIR -podman-runroot DIR]
       g0run variant -case C [-variant V] (-out DIR | -out-root DIR) -oracle FILE [-seed N]
                 [-purpose calibration] [-min-available GiB] [-nftclock PATH] [-pidwatch PATH] [-ngquery PATH]
                 [-injector PATH]
                 [-podman-root DIR -podman-runroot DIR]
       g0run analyze -out DIR
       g0run ng-sizes -dir DIR

m01 calls ua-b from ua-a through relay-1 for the duration, in whole seconds
from 5s to 30m, then writes the smoke checks to DIR/smoke.txt and stdout,
the first of them the run itself, and the run's record to DIR/run.json.
DIR must be missing or empty. With -out-root, DIR is a new directory named
by the run ID under the root, printed first on stdout. With -network, the
call runs on NAME, the network of a G1 kind cluster with subnet CIDR,
through the relay at IP, which runs outside the call; g0run neither
creates nor removes them. The relay takes NG on PORT and media on FIRST
to LAST. ID is the image ID of the relay's container and JSON its argv
as a JSON array, which run.json records. An image that the run does not
build needs REF, its reference with a tag, pinned by digest, one for each
ID, and neither the ID nor the last part of REF's name may be that of
another image of the run. Each of the five relay flags is given once for each relay, one or two, in the same
order. With two, ua-c calls ua-d through the second relay during ua-a's
call, both calls start together, and the smoke checks cover ua-c's call
too, whose checks that do not name its UAs start with "ua-c's call", and
check each UA's recording against the tones of the other call. Each
FLAG of -network is added to the flags of Kamailio's rtpengine_offer, as
direction=external for a relay that has more than one interface. The run needs
MemAvailable over -min-available GiB, by default DRAVOIP_MIN_AVAILABLE_GIB
or 4, and the CONTAINER_RUNTIME command, podman by default, on PATH; with
docker, the capture runs tcpdump on the host through sudo -n. With
-podman-root and -podman-runroot, by default DRAVOIP_PODMAN_ROOT and
DRAVOIP_PODMAN_RUNROOT, every podman call runs in the libpod instance with
that storage and state; the runroot must be under /run/user/<uid>/. A run
of -network stays in the default instance, where the kind network is: it
refuses the two flags and ignores the two variables. Exit status: 0 when
every check is ok, 1 when the run or a check failed or run.json could not
be written, 2 for a usage error.

portblock runs the m01 call of 20s with the port block of M20: 8 s after
the call connects, nftclock in relay-1's network namespace drops ua-a's
media to relay-1. PATH is the static nftclock, _output/bin/nftclock by
default, which the nft-helper container mounts. It writes as m01 does,
and run.json has the injection.

variant runs the m01 call of 20s as item C, variant V, of the G0 baseline
and writes the run's record to DIR/run.json, as a baseline run with the
item's declared outcome and FILE's sha256. FILE is an oracle-v1.json; it
need not be approved yet. With -purpose calibration, run.json records
a calibration run, not yet measured, in place of the outcome and FILE's
sha256. N is random by default and picks the phase of
the play files' tone and, in crosstalk, how long after ua-a is ready
ua-c starts, 0 to 500 ms. The outcome holds
only once the run is judged, which g0run does not do yet; it judges just
an injection that was not observed, which run.json needs, into
DIR/analysis.json. It writes the run check to DIR/checks.txt and stdout.
In every item of a baseline run, 5 s after the connect, the static
ngquery at PATH, _output/bin/ngquery by default, which each relay's
container mounts, queries the relay of each call about it there; a
calibration run does not query. Items it runs: M01, the call alone; crosstalk with
variant different-relay, in which ua-c calls ua-d through relay-2 during
ua-a's call, or same-relay, in which both calls go through relay-1; the
self-tests 1, 2 and 3, whose Kamailio config calls no relay, puts only the
relay's answer in the SDP, or has the relay echo the caller's media;
self-test 4a, in which ua-b's play file mixes in 1523 Hz from its fifth
second; self-test 4b, in which the static injector at PATH,
_output/bin/injector by default, sends RTP of its own from 10.77.10.30 to
ua-a's RTP address in its offer from 5 s after the connect, after the
query, until 2 s before ua-a hangs up; self-test 5, whose Kamailio config
has relay-1 force transcoding; M20 with variant wrong-advertised-ip, in which relay-1 puts
192.0.2.1 in its SDP and the injector at PATH sends a marker to relay-1's
discard port before and after the call; T6 with variant kill, in which ua-b's wrapper kills
pjsua 25 s after the connect, after the call, in place of q; no-auto-rec, in
which ua-b runs without --auto-rec; or wrong-ip-no-auto-rec, which adds
the wrong IP and its markers; T8 with variant 1.5s, in which ua-b's wrapper stops pjsua
for 1.5 s 10 s after the connect; and, with nftclock at PATH in relay-1's
network namespace, M20 with variant port-block as portblock runs it, T8
with variant 400ms, which adds to it a stop of ua-b's pjsua for 400 ms
8.1 s after the connect, just after the block, T1
with variant 0ms, 200ms or 2000ms, which holds ua-b's media back until
that long after the connect; T5 with variant port-block, which drops
ua-a's media 3 s after the connect and again, under a second rule, at 8 s;
T7, which drops every second packet of ua-a's media from 8 s, and needs
nft_numgen loaded; and, with pidwatch at PATH, _output/bin/pidwatch by
default, timing relay-1's exit on the host, M20 with variant stop-relay,
which stops relay-1 8 s after the connect while ua-c calls ua-d through
relay-2, and on the same setup T3 with variant no-stop, which stops
nothing, or late-stop, which stops relay-1 18 s after the connect; T4,
whose ua-a hangs up 10 s after the connect; T5 with variant
stop-relay, which drops relay-1's media to ua-b 3 s after the connect,
or once ua-c's UAs are up if that is later, with nftclock; T2, which
pauses relay-1 for 600 ms from 6.5 s after the connect, then stops it as
M20 stop-relay does, and writes the jitter buffer delay of ua-b's last
packet from relay-1, with its outcome, to run.json; and T9, which stops relay-1 as M20 stop-relay
does and then, with injector at PATH, forges relay-1's RTP to ua-b with
ua-a's tone for 10 s from the injector's start. Another item fails the
run. Exit status: 0 when the run check is ok and run.json is written, 1
otherwise, 2 for a usage error.

m01, portblock and variant hold the run lock, .dra-voip-g0run.lock in the
home directory, from before their preflight until they are torn down. An
m01 or portblock run that finds it held waits up to 10 minutes for it,
then fails; a variant run fails at once.

analyze runs the smoke checks of m01 but the run itself again on run
directory DIR, which m01 left, and writes them to stdout. It starts nothing
and changes nothing in DIR. It checks G0a's addresses, so it refuses a run
of -network. Exit status: 0 when every check is ok, 1 when a check failed
or the directory has no call.json, 2 for a usage error or a run of
-network.

ng-sizes reads the capture of the finished G0a run in DIR and writes each NG
request Kamailio sent to a relay, with its size, to stdout as JSON. It starts
nothing. Exit status: 0 on success, 1 when the capture cannot be measured or
the output fails, 2 for a usage error.`

// runM01, runPortBlock, runItem, runBeside, analyze, analyzePortBlock,
// analyzeBeside, blockChecks, evidence, measureJBDelay and unobserved are
// seams for tests.
var (
	runM01, runPortBlock      = g0a.RunM01, g0a.RunPortBlock
	runItem, runBeside        = g0a.RunItem, g0a.RunBeside
	analyze, analyzePortBlock = g0a.Analyze, g0a.AnalyzePortBlock
	analyzeBeside             = g0a.AnalyzeBeside
	blockChecks, evidence     = g0a.PortBlockChecks, g0a.Evidence
	measureJBDelay            = g0a.MeasureJBDelay
	unobserved                = offline.Unobserved
)

// Run runs g0run with args and returns its exit status.
func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "ng-sizes" {
		return ngSizes(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "analyze" {
		return analyzeDir(args[1:], stdout, stderr)
	}
	warn := func(err error) { _, _ = fmt.Fprintf(stderr, "g0run: %v\n", err) }
	o, err := parse(args, topology.G0a())
	if err != nil {
		warn(fmt.Errorf("%w\n%s", err, usage))
		return 2
	}
	t, c, dir := o.t, o.call, o.dir
	if err := g0a.CheckMemoryFloor(o.minAvailable); err != nil {
		warn(err)
		return 1
	}
	if _, err := exec.LookPath(cmp.Or(os.Getenv("CONTAINER_RUNTIME"), "podman")); err != nil {
		warn(err)
		return 1
	}
	rt, err := containers.New()
	if err != nil {
		warn(err)
		return 1
	}
	if err := rt.UseInstance(o.inst.root, o.inst.runRoot); err != nil {
		warn(fmt.Errorf("%w\n%s", err, usage))
		return 2
	}
	// A relay image given with REF must not be one of the run's own, which
	// build.images lists already; a missing one fails the run later.
	for _, im := range g0a.M01Images() {
		if len(o.pulled) == 0 {
			break
		}
		id, err := rt.ImageID(context.Background(), im.Ref)
		if err == nil {
			id, err = containers.NormalizeImageID(id)
		}
		if err == nil && slices.ContainsFunc(o.pulled, func(p g0a.Image) bool { return p.ID == id }) {
			warn(fmt.Errorf("-relay-image: %s is the run's own image %s\n%s", id, im.Ref, usage))
			return 2
		}
	}
	in := g0a.EvidenceInput{CaseID: "M01", Topology: t, Call: c, Runtime: rt, RelaysOutside: o.relays, RelayImages: o.pulled}
	if o.kind == "portblock" {
		sum, err := lab.FileSHA256(o.nftclock)
		if err != nil {
			warn(err)
			return 1
		}
		in.CaseID, in.Variant, in.Tools = "M20", "port-block", map[string]string{"nftclock": sum}
	}
	var params oracle.Params
	if o.kind == "variant" {
		var sum string
		params, sum, err = oracle.Load(o.oracle)
		if err != nil {
			warn(err)
			return 1
		}
		// g0run does not judge: the outcome says so and claims no premise.
		outcome, _ := baseline.Outcome(o.item, baseline.Seen{})
		outcome.Reasons, outcome.NotCounted = []runjson.Reason{runjson.Reason(judge.ExecutionNotJudged.Reason("g0run does not judge runs"))}, nil
		in.CaseID, in.Variant, in.Purpose = o.item.CaseID, o.item.Variant, runjson.Purpose(o.purpose)
		if m, ok := g0a.NATModes[o.item.CaseID]; ok {
			nt, n, err := g0a.NATTopology(in.Topology, c.Caller, m)
			if err != nil {
				warn(err)
				return 1
			}
			in.Topology, in.NAT = nt, &n
		}
		in.Seed, in.OracleSHA256, in.Outcome = &runjson.Seed{Value: o.seed, Controls: []runjson.SeedControl{"tone-phase"}}, runjson.SHA256(sum), &outcome
		if o.purpose == "calibration" {
			why := runjson.Reason(judge.ExecutionNotJudged.Reason("g0run does not measure runs"))
			in.OracleSHA256, in.Outcome, in.Calibration = "", nil, &runjson.Calibration{ExcludedReason: why}
		}
		if o.item.CaseID == "crosstalk" {
			in.Seed.Controls = append(in.Seed.Controls, "call-start-jitter")
		}
		// Both of same-relay's calls go through relay-1, as RunItem set them.
		if o.item.Variant == "same-relay" {
			in.Topology = kamailiocfg.Variant{SameRelay: true}.Topology(t)
		}
	}
	// A signal cancels the run; RunM01 still tears it down.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// A suite reads the load just before a baseline or calibration run, so
	// such a run does not wait.
	wait := LockWait
	if o.kind == "variant" {
		wait = 0
	}
	lock, err := LockRuns(ctx, o.kind, wait, warn)
	if err != nil {
		warn(err)
		return 1
	}
	runID := g0a.NewRunID()
	if o.root != "" {
		dir = filepath.Join(o.root, runID)
		if _, err := fmt.Fprintln(stdout, dir); err != nil {
			_ = lock.Close()
			warn(err)
			return 1
		}
	}
	td := g0a.TcpdumpFor(rt)
	var s g0a.Session
	var runErr error
	switch o.kind {
	case "portblock":
		s, runErr = runPortBlock(ctx, rt, td, dir, runID, c, o.nftclock)
	case "variant":
		bins := g0a.Bins{Nftclock: o.nftclock, Pidwatch: o.pidwatch, Ngquery: o.ngquery, Injector: o.injector}
		// The approved calibration batch ran without the query.
		if o.purpose == "calibration" {
			bins.Ngquery = ""
		}
		s, runErr = runItem(ctx, rt, td, dir, runID, c, bins, o.item.CaseID, o.item.Variant, o.seed, runjson.Purpose(o.purpose), g0a.OracleTone(params))
	default:
		if o.beside != nil {
			s, runErr = runBeside(ctx, rt, td, t, dir, runID, c, *o.beside, o.variant)
		} else {
			s, runErr = runM01(ctx, rt, td, t, dir, runID, c, o.variant)
		}
	}
	// The run is torn down; the next one may start.
	_ = lock.Close()
	if runErr != nil {
		warn(fmt.Errorf("%s: %w", o.kind, runErr))
	}
	// Only a directory this run claimed is analyzed; a failed run too, for
	// clues.
	if !g0a.Claimed(dir, runID) {
		return 1
	}
	in.Dir, in.Session, in.Injections = dir, s, s.Call.Injections
	// A run that did not start is not counted, for the reasons it gives.
	if o.kind == "variant" && len(s.NotStarted) > 0 {
		if in.Outcome != nil {
			in.Outcome.Reasons, in.Outcome.NotCounted = s.NotStarted, s.NotStarted
		} else {
			in.Calibration.ExcludedReason = s.NotStarted[0]
		}
	}
	// T1's hold is no injection, and a run may fail before its first one.
	started := slices.ContainsFunc(s.Setup.Containers, func(c g0a.Container) bool { return len(c.Argv) > 0 && c.Argv[0] == "nftclock" })
	if o.kind == "variant" && (started || slices.ContainsFunc(s.Call.Injections, func(in runjson.Injection) bool { return in.Observer == "nftclock" })) {
		sum, err := lab.FileSHA256(o.nftclock)
		if err != nil {
			warn(err)
			return 1
		}
		in.Tools = map[string]string{"nftclock": sum}
	}
	r, recErr := evidence(in)
	if recErr == nil && o.kind == "variant" {
		var judged bool
		if judged, recErr = judgeUnobserved(&in, r, params); judged && recErr == nil {
			// Again, with the judgments and the analysis file.
			r, recErr = evidence(in)
		}
	}
	if recErr == nil {
		s.Problems = append(s.Problems, g0a.EvidenceProblems(r)...)
	}
	if recErr == nil && o.kind == "variant" && o.item.CaseID == "T2" {
		r.JBDelay = new(measureJBDelay(dir, c, s.Call.Injections, o.seed, g0a.OracleTone(params)))
	}
	var checks []g0a.Check
	report := "smoke.txt"
	switch o.kind {
	case "portblock":
		checks = append(analyzePortBlock(dir, t, c), blockChecks(filepath.Join(dir, "capture/bridge.pcap"), t, c, s.Call.Injections)...)
	case "variant":
		// The oracle judges a variant's run, not the smoke checks.
		report = "checks.txt"
	default:
		if o.beside != nil {
			checks = analyzeBeside(dir, t, c, *o.beside)
		} else {
			checks = analyze(dir, t, c)
		}
	}
	checks = append([]g0a.Check{g0a.RunCheck(runErr, s)}, checks...)
	checks = g0a.MaskPaths(dir, checks)
	var b bytes.Buffer
	_ = g0a.WriteReport(&b, checks) // a bytes.Buffer does not fail
	// smoke.txt first: a closed pipe on stdout kills g0run with SIGPIPE.
	fileErr := os.WriteFile(filepath.Join(dir, report), b.Bytes(), 0o644)
	_, outErr := stdout.Write(b.Bytes())
	if recErr == nil {
		if o.kind != "variant" {
			r.Smoke = g0a.SmokeChecks(checks)
		}
		recErr = g0a.WriteRunJSON(dir, r)
	}
	if recErr != nil {
		recErr = fmt.Errorf("run.json: %w", recErr)
	}
	if err := errors.Join(fileErr, outErr, recErr); err != nil {
		warn(err)
		return 1
	}
	if slices.ContainsFunc(checks, func(c g0a.Check) bool { return c.Err != nil }) {
		return 1
	}
	// Analyze does not stop on a signal; a run interrupted after RunM01
	// returned does not pass either.
	if ctx.Err() != nil {
		warn(errors.New("interrupted"))
		return 1
	}
	return 0
}

// judgeUnobserved judges the injections of r, the run of in, that were not
// observed, which run.json needs: it writes them to the analysis file,
// sets them as in's judgments and adds their reasons to in's outcome, if
// in has one: a calibration run has none. judged is false when r has
// no such injection.
func judgeUnobserved(in *g0a.EvidenceInput, r runjson.Run, p oracle.Params) (judged bool, err error) {
	js, err := unobserved(offline.Input{Dir: in.Dir, Oracle: p, Topology: in.Topology, Points: offline.G0aPoints}, r)
	if err != nil || len(js) == 0 {
		return false, err
	}
	in.Judgments = js
	for _, j := range js {
		for _, n := range j.Reasons {
			if o := in.Outcome; o != nil && !slices.Contains(o.Reasons, runjson.Reason(n)) {
				o.Reasons = append(o.Reasons, runjson.Reason(n))
			}
		}
	}
	return true, analysis.Write(in.Dir, analysis.Analysis{RunID: string(r.RunID), Judgments: js})
}

// analyzeDir is g0run analyze.
func analyzeDir(args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("analyze", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	dir := f.String("out", "", "")
	err := f.Parse(args)
	switch {
	case err != nil:
	case *dir == "":
		err = errors.New("no -out")
	case f.NArg() > 0:
		err = fmt.Errorf("unexpected %q", f.Args())
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "g0run: %v\n%s\n", err, usage)
		return 2
	}
	c, err := g0a.ReadCall(*dir)
	var onG0a bool
	if err == nil {
		onG0a, err = g0aRun(*dir)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "g0run analyze: %v\n", err)
		return 1
	}
	if !onG0a {
		_, _ = fmt.Fprintf(stderr, "g0run analyze: %s is not a run on G0a's network: Kamailio had other relays\n", *dir)
		return 2
	}
	checks := g0a.MaskPaths(*dir, analyze(*dir, topology.G0a(), c))
	if err := g0a.WriteReport(stdout, checks); err != nil {
		_, _ = fmt.Fprintf(stderr, "g0run analyze: %v\n", err)
		return 1
	}
	if slices.ContainsFunc(checks, func(c g0a.Check) bool { return c.Err != nil }) {
		return 1
	}
	return 0
}

// g0aRun says whether run directory dir is of G0a's network: a run of
// -network has its kind network's relay in Kamailio's sets.
func g0aRun(dir string) (bool, error) {
	var want bytes.Buffer
	if err := kamailiocfg.WriteSets(&want, topology.G0a()); err != nil {
		return false, err
	}
	got, err := os.ReadFile(filepath.Join(dir, "kamailio/g0-sets.cfg"))
	return bytes.Equal(got, want.Bytes()), err
}

func ngSizes(args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("ng-sizes", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	dir := f.String("dir", "", "")
	err := f.Parse(args)
	switch {
	case err != nil:
	case *dir == "":
		err = errors.New("no -dir")
	case f.NArg() > 0:
		err = fmt.Errorf("unexpected %q", f.Args())
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "g0run: %v\n%s\n", err, usage)
		return 2
	}
	s, err := g0a.MeasureNGSizes(*dir, topology.G0a())
	if err == nil {
		err = json.NewEncoder(stdout).Encode(s)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "g0run ng-sizes: %v\n", err)
		return 1
	}
	return 0
}

// instance is the libpod instance of a run; empty for the default one.
type instance struct{ root, runRoot string }

// runOpts are the options of g0run m01, portblock and variant.
type runOpts struct {
	kind         string // m01, portblock or variant
	call         g0a.Call
	dir, root    string
	minAvailable string
	nftclock     string // portblock's and variant's, absolute
	pidwatch     string // variant's, absolute
	ngquery      string // variant's, absolute
	injector     string // variant's, absolute
	item         baseline.Item
	oracle       string
	purpose      string // variant's, baseline or calibration
	seed         uint64
	inst         instance          // -podman-root and -podman-runroot
	t            topology.Topology // G0a's, or the kind network's of -network
	relays       []g0a.Container   // the relays of -network
	pulled       []g0a.Image       // their images given with REF
	beside       *g0a.Call         // ua-c's call, with a second relay
	// variant has the offer flags of -network.
	variant kamailiocfg.Variant
}

func parse(args []string, t topology.Topology) (runOpts, error) {
	o := runOpts{call: g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}, t: t}
	if len(args) == 0 || !slices.Contains([]string{"m01", "portblock", "variant"}, args[0]) {
		return o, errors.New("no m01, portblock, variant, analyze or ng-sizes")
	}
	o.kind = args[0]
	f := flag.NewFlagSet(o.kind, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&o.dir, "out", "", "")
	f.StringVar(&o.root, "out-root", "", "")
	var network, subnet, caseID, variant string
	// The relay flags, once per relay.
	var relays, ngPorts, media, images, argvs []string
	add := func(l *[]string) func(string) error {
		return func(s string) error {
			*l = append(*l, s)
			return nil
		}
	}
	switch o.kind {
	case "m01":
		f.DurationVar(&o.call.Duration, "duration", 20*time.Second, "")
		f.StringVar(&network, "network", "", "")
		f.StringVar(&subnet, "subnet", "", "")
		f.Func("relay", "", add(&relays))
		f.Func("relay-ng-port", "", add(&ngPorts))
		f.Func("relay-media", "", add(&media))
		f.Func("relay-image", "", add(&images))
		f.Func("relay-argv", "", add(&argvs))
		f.Func("offer-flag", "", add(&o.variant.OfferFlags))
	case "variant":
		f.StringVar(&caseID, "case", "", "")
		f.StringVar(&variant, "variant", "", "")
		f.StringVar(&o.oracle, "oracle", "", "")
		f.StringVar(&o.purpose, "purpose", "baseline", "")
		// run.json's readers may hold numbers as doubles.
		f.Uint64Var(&o.seed, "seed", rand.Uint64N(1<<53), "")
		f.StringVar(&o.pidwatch, "pidwatch", "_output/bin/pidwatch", "")
		f.StringVar(&o.ngquery, "ngquery", "_output/bin/ngquery", "")
		f.StringVar(&o.injector, "injector", "_output/bin/injector", "")
		fallthrough
	default:
		f.StringVar(&o.nftclock, "nftclock", "_output/bin/nftclock", "")
	}
	f.StringVar(&o.minAvailable, "min-available", os.Getenv(g0a.MinAvailableVar), "")
	f.StringVar(&o.inst.root, "podman-root", "", "")
	f.StringVar(&o.inst.runRoot, "podman-runroot", "", "")
	if err := f.Parse(args[1:]); err != nil {
		return o, err
	}
	for _, p := range []*string{&o.nftclock, &o.pidwatch, &o.ngquery, &o.injector} {
		if *p == "" {
			continue
		}
		var err error
		if *p, err = filepath.Abs(*p); err != nil {
			return o, err
		}
	}
	switch {
	case (o.dir == "") == (o.root == ""):
		return o, errors.New("want one of -out and -out-root")
	case f.NArg() > 0:
		return o, fmt.Errorf("unexpected %q", f.Args())
	case (network == "") != (subnet == "") || (network == "") != (len(relays) == 0) || len(relays) > 2 ||
		len(ngPorts) != len(relays) || len(media) != len(relays) || len(images) != len(relays) || len(argvs) != len(relays):
		return o, errors.New("-network and -subnet go with -relay, -relay-ng-port, -relay-media, -relay-image and -relay-argv, once for each of one or two relays")
	case network == "" && len(o.variant.OfferFlags) > 0:
		return o, errors.New("-offer-flag goes with -network")
	case network != "" && o.inst != instance{}:
		return o, errors.New("-network runs in the default libpod instance, without -podman-root and -podman-runroot")
	case o.kind == "variant" && o.oracle == "":
		return o, errors.New("no -oracle")
	case o.kind == "variant" && o.purpose != "baseline" && o.purpose != "calibration":
		return o, fmt.Errorf("-purpose %q is not baseline or calibration", o.purpose)
	}
	if o.kind == "variant" {
		var err error
		if o.item, err = variantItem(caseID, variant); err != nil {
			return o, err
		}
	}
	if network == "" {
		o.inst.root = cmp.Or(o.inst.root, os.Getenv("DRAVOIP_PODMAN_ROOT"))
		o.inst.runRoot = cmp.Or(o.inst.runRoot, os.Getenv("DRAVOIP_PODMAN_RUNROOT"))
		if err := containers.CheckInstance(o.inst.root, o.inst.runRoot); err != nil {
			return o, err
		}
	}
	if network != "" {
		p, err := netip.ParsePrefix(subnet)
		if err != nil {
			return o, err
		}
		for i := range relays {
			ip, aerr := netip.ParseAddr(relays[i])
			ng, nerr := strconv.ParseUint(ngPorts[i], 10, 16)
			first, last, _ := strings.Cut(media[i], "-")
			lo, lerr := strconv.ParseUint(first, 10, 16)
			hi, herr := strconv.ParseUint(last, 10, 16)
			if err := errors.Join(aerr, nerr, lerr, herr); err != nil {
				return o, err
			}
			if i == 0 {
				o.t, err = topology.Kind(network, p, netip.AddrPortFrom(ip, uint16(ng)), uint16(lo), uint16(hi))
			} else {
				o.t, err = o.t.AddRelay(netip.AddrPortFrom(ip, uint16(ng)), uint16(lo), uint16(hi))
			}
			if err != nil {
				return o, err
			}
			image, ref, pulled := strings.Cut(images[i], "=")
			id, err := containers.NormalizeImageID(image)
			if err != nil {
				return o, fmt.Errorf("-relay-image: %w", err)
			}
			if pulled {
				named, _, _ := strings.Cut(ref, "@")
				name, tag, _ := strings.Cut(path.Base(named), ":")
				i := slices.IndexFunc(o.pulled, func(im g0a.Image) bool { return im.ID == id })
				// build.images lists each image once, by ID and by name.
				taken := slices.ContainsFunc(append(g0a.M01Images(), o.pulled...), func(im g0a.Image) bool { return im.Name == name && im.ID != id })
				switch {
				case tag == "" || !runjson.PinnedRef(ref).Valid() || strings.HasPrefix(ref, runjson.OurImages):
					return o, fmt.Errorf("-relay-image: %q is not the reference of an image we do not build with a tag, pinned by digest", ref)
				case i >= 0 && o.pulled[i].Ref != ref:
					return o, fmt.Errorf("-relay-image: %s is given as %s and as %s", id, o.pulled[i].Ref, ref)
				case taken:
					return o, fmt.Errorf("-relay-image: %s has the name %s of another image of the run", ref, name)
				case i < 0:
					o.pulled = append(o.pulled, g0a.Image{Name: name, Ref: ref, ID: id})
				}
			}
			var argv []string
			if err := json.Unmarshal([]byte(argvs[i]), &argv); err != nil || len(argv) == 0 {
				return o, fmt.Errorf("-relay-argv %q is not a JSON array of the relay's argv", argvs[i])
			}
			o.relays = append(o.relays, g0a.Container{Name: o.t.Relays[i].Name, Image: id, Argv: argv})
		}
		if len(relays) == 2 {
			o.beside = &g0a.Call{Caller: "ua-c", Callee: "ua-d", Duration: o.call.Duration}
		}
	}
	if err := kamailiocfg.WriteVariant(io.Discard, o.variant); err != nil {
		return o, err
	}
	if _, err := strconv.ParseUint(cmp.Or(o.minAvailable, "4"), 10, 16); err != nil {
		return o, fmt.Errorf("-min-available %q is not a whole number of GiB", o.minAvailable)
	}
	if _, err := g0a.CallerArgs(o.t, o.call); err != nil {
		return o, err
	}
	if o.dir == "" {
		return o, nil
	}
	entries, err := os.ReadDir(o.dir)
	if err == nil && len(entries) > 0 {
		err = fmt.Errorf("%s is not empty", o.dir)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return o, err
	}
	return o, nil
}

// variantItem returns the G0a item of case caseID and variant. G0a's two
// environments run the same G0 baseline items; the NAT items run on
// podman.
func variantItem(caseID, variant string) (baseline.Item, error) {
	it, ok := baseline.Find("g0a-podman", caseID, variant)
	if !ok {
		return baseline.Item{}, fmt.Errorf("no G0a item %q, variant %q", caseID, variant)
	}
	return it, nil
}
