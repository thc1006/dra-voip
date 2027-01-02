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

// Command path is the Go side of the kind job's path case, which
// test/e2e/g2/path.sh runs: ualist prints the chart's kamailio.uaList for
// the case's UAs, or the first N of ua-a to ua-j, and the -extra ones, call
// places the case's call, or call A or B of the active-drain case, and
// leaves it in DIR, with -lose-callee a call whose callee is killed once it
// is up, and judge judges the run in DIR, of the path case,
// with -stopped of the path case whose relay the run stopped in the call
// (M20's stop-relay), with -blocked of the path case that dropped the
// caller's media (M20's port-block), with -refreshed of the path case whose
// UAs refresh the session (M15-P2), with -demo of hack/demo/demo.sh, with
// -callee of the path case whose call UA answered in ua-b's place, with
// -drain of the active-drain case, or with -transfer of the transfer case,
// and exits 1 unless it passes.
// A run of the path case that fails nothing is INVALID when its evidence
// does not show all that a check judges.
// A lab run, one with a run.json, that would pass is INVALID when its
// record/g2/cfg-reads.json, which cfg-reads writes, lacks a setting of
// g2.cfg.
// judge -control judges each case of a run of control.sh, judge -forced a
// run of forcestop.sh, and probe
// sends Kamailio INVITEs until one gets through and prints each answer.
// lab-ualist and lab-call do the same in the lab, where SSH is the build's
// ssh directory; -load adds SIPp's UAs.
// run-json writes DIR/record/run.json of a run on kind, with its seed and
// the blocks of DIR/manifests.yaml.
// judge -formal judges DIR/call, a formal G0b-format run, by the oracle
// its run.json names and by the checks of the run but heard, with those
// of -refreshed for M15-P2, nat-callee-bye for N01 and N02 and path-rollback
// for M19 and NG15, which go into its run.json with their files,
// copied to DIR/call/g2, and for an M01 run writes M02's run of the call
// to DIR/m02/run.json, M15-MVP's to DIR/m15/run.json, M21's to
// DIR/m21/run.json and NG01's to DIR/ng01/run.json, with the gate's other
// messages to RTPengine in DIR/ng01/notes.txt. For M19 and NG15 it writes the
// DTLS and the longest RTP gaps after the refusal, which it does not judge,
// to DIR/dtls.txt.
//
// Usage:
//
//	path ualist -subnet CIDR -kamailio IP [-uas N] [-extra LAST_OCTET:PORT]...
//	path call -network NAME -subnet CIDR -kamailio IP -out DIR [-uas N] [-call path|active|new|third] [-duration D] [-lose-callee]
//	path lab-ualist [-load|-ten]
//	path lab-call -ssh SSH -out DIR [-call path|active|new] [-duration D]
//	path cfg-reads DIR
//	path probe -addr IP:PORT -callee IP:PORT -kamailio IP:PORT [-limit 1m]
//	path run-json -case NAME -seed SEED -commit SHA DIR
//	path judge [-drain|-transfer|-control|-forced|-stopped|-blocked|-refreshed|-demo|-formal|-callee UA] DIR
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0b"
	mediag2 "github.com/thc1006/dra-voip/test/media/g2"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sipua"
	"github.com/thc1006/dra-voip/test/media/topology"
)

const usage = `usage: path ualist -subnet CIDR -kamailio IP [-uas N] [-extra LAST_OCTET:PORT]...
       path call -network NAME -subnet CIDR -kamailio IP -out DIR [-uas N] [-call path|active|new|third] [-duration D] [-lose-callee]
       path lab-ualist [-load|-ten]
       path lab-call -ssh SSH -out DIR [-call path|active|new] [-duration D]
       path cfg-reads DIR
       path probe -addr IP:PORT -callee IP:PORT -kamailio IP:PORT [-limit 1m]
       path run-json -case NAME -seed SEED -commit SHA DIR
       path judge [-drain|-transfer|-control|-forced|-stopped|-blocked|-refreshed|-demo|-formal|-callee UA] DIR`

var calls = map[string]g0a.Call{"path": g2.PathCall, "active": g2.ActiveCall, "new": g2.NewCall,
	"third": {Caller: "ua-e", Callee: "ua-f", Duration: 10 * time.Second}}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 3 && args[0] == "judge" && args[1] == "-formal" {
		return judgeFormal(args[2], stdout, stderr)
	}
	if len(args) == 2 && args[0] == "judge" || len(args) == 3 && args[0] == "judge" && slices.Contains([]string{"-drain", "-transfer", "-forced", "-stopped", "-blocked", "-refreshed", "-demo"}, args[1]) ||
		len(args) == 4 && args[0] == "judge" && args[1] == "-callee" {
		name, judge := "path", g2.Path
		switch {
		case len(args) == 4:
			judge = func(dir string) (fail, void error) { return g2.Answered(dir, args[2]) }
		case len(args) == 3 && args[1] == "-drain":
			name, judge = "active-drain", g2.ActiveDrain
		case len(args) == 3 && args[1] == "-transfer":
			name, judge = "transfer", func(dir string) (fail, void error) { return g2.Transfer(dir), nil }
		case len(args) == 3 && args[1] == "-forced":
			name, judge = "force-stop-no-executor", func(dir string) (fail, void error) { return g2.ForceStopNoExecutor(dir), nil }
		case len(args) == 3 && args[1] == "-blocked":
			name, judge = "path-blocked", g2.Blocked
		case len(args) == 3 && args[1] == "-refreshed":
			name, judge = "path-refreshed", g2.Refreshed
		case len(args) == 3 && args[1] == "-demo":
			name, judge = "demo", g2.Demo
		case len(args) == 3:
			name, judge = "path-stopped", g2.Stopped
		}
		dir := args[len(args)-1]
		var unread error
		if _, err := os.Stat(filepath.Join(dir, "run.json")); !errors.Is(err, fs.ErrNotExist) {
			unread = g2.CheckCfgReads(dir)
		}
		fail, void := judge(dir)
		void = errors.Join(void, unread)
		if fail != nil {
			_, _ = fmt.Fprintf(stdout, "%s: FAIL\n%v\n", name, errors.Join(fail, void))
			return 1
		}
		if void != nil {
			_, _ = fmt.Fprintf(stdout, "%s: INVALID\n%v\n", name, void)
			return 1
		}
		_, _ = fmt.Fprintf(stdout, "%s: PASS\n", name)
		return 0
	}
	if len(args) == 3 && args[0] == "judge" && args[1] == "-control" {
		return judgeControl(args[2], stdout)
	}
	if len(args) > 0 && args[0] == "probe" {
		return probe(ctx, args[1:], stdout, stderr)
	}
	if len(args) == 2 && args[0] == "cfg-reads" {
		if err := g2.WriteCfgReads(args[1]); err != nil {
			_, _ = fmt.Fprintf(stderr, "path: %v\n", err)
			return 1
		}
		return 0
	}
	switch strings.Join(args, " ") {
	case "lab-ualist":
		_, _ = io.WriteString(stdout, g2.UAList(topology.G0b()))
		return 0
	case "lab-ualist -load":
		_, _ = io.WriteString(stdout, g2.UAList(topology.G0b())+g2.LabLoadUAs)
		return 0
	case "lab-ualist -ten":
		_, _ = io.WriteString(stdout, g2.UAList(g2.LabTopology()))
		return 0
	}
	if len(args) > 0 && args[0] == "lab-call" {
		return labCall(ctx, args[1:], stderr)
	}
	if len(args) > 0 && args[0] == "run-json" {
		return runJSON(args[1:], stderr)
	}
	if len(args) == 0 || args[0] != "ualist" && args[0] != "call" {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	network := fs.String("network", "", "")
	subnet := fs.String("subnet", "", "")
	kamailio := fs.String("kamailio", "", "")
	out := fs.String("out", "", "")
	uas := fs.Int("uas", 2, "")
	name := fs.String("call", "path", "")
	d := fs.Duration("duration", 0, "")
	lose := fs.Bool("lose-callee", false, "")
	var extra []string
	fs.Func("extra", "", func(s string) error { extra = append(extra, s); return nil })
	err := fs.Parse(args[1:])
	c, ok := callOf(fs, *name, *d)
	if err != nil || !ok || fs.NArg() > 0 || args[0] == "call" && (*network == "" || *out == "" || len(extra) > 0) || args[0] == "ualist" && *lose {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	if err := place(ctx, args[0] == "call", *network, *subnet, *kamailio, *out, *uas, extra, c, *lose, stdout); err != nil {
		_, _ = fmt.Fprintf(stderr, "path: %v\n", err)
		return 1
	}
	return 0
}

// judgeControl prints the verdict of each of control.sh's cases on dir, and
// exits 0 only if all pass.
func judgeControl(dir string, stdout io.Writer) int {
	code := 0
	for _, c := range g2.ControlCases {
		if err := c.Judge(dir); err != nil {
			_, _ = fmt.Fprintf(stdout, "%s: FAIL\n%v\n", c.Name, err)
			code = 1
			continue
		}
		_, _ = fmt.Fprintf(stdout, "%s: PASS\n", c.Name)
	}
	return code
}

// probe runs sipua.Probe from -addr to -callee and prints the answers.
func probe(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	addr := fs.String("addr", "", "")
	callee := fs.String("callee", "", "")
	kamailio := fs.String("kamailio", "", "")
	limit := fs.Duration("limit", time.Minute, "")
	err := fs.Parse(args)
	a, aerr := netip.ParseAddrPort(*addr)
	b, berr := netip.ParseAddrPort(*callee)
	k, kerr := netip.ParseAddrPort(*kamailio)
	if err := errors.Join(err, aerr, berr, kerr); err != nil || fs.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	from, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(a))
	to, terr := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(b))
	if err = errors.Join(err, terr); err == nil {
		ctx, cancel := context.WithTimeout(ctx, *limit)
		defer cancel()
		err = errors.Join(sipua.Probe(ctx, from, to, k, stdout), from.Close(), to.Close())
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "path: %v\n", err)
		return 1
	}
	return 0
}

// runJSON writes the run.json of the kind run in the directory args name.
func runJSON(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("run-json", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	name := fs.String("case", "", "")
	seed := fs.Uint64("seed", 0, "")
	commit := fs.String("commit", "", "")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 || *name == "" || *seed == 0 || *commit == "" {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	if err := g2.WriteKindRun(fs.Arg(0), *name, *seed, *commit); err != nil {
		_, _ = fmt.Fprintf(stderr, "path: %v\n", err)
		return 1
	}
	return 0
}

// callOf returns the call that -call name names, lasting d if -duration
// was given and as long as its kind does otherwise, and whether it is one
// with a length.
func callOf(fs *flag.FlagSet, name string, d time.Duration) (g0a.Call, bool) {
	c, ok := calls[name]
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "duration" {
			c.Duration = d
		}
	})
	return c, ok && c.Duration > 0
}

// place prints the UA list of the first uas UAs and the extra ones, or
// with call places c between them, with lose until its callee is killed,
// and leaves it in out.
func place(ctx context.Context, call bool, network, subnet, kamailio, out string, uas int, extra []string, c g0a.Call, lose bool, stdout io.Writer) error {
	p, err := netip.ParsePrefix(subnet)
	k, kerr := netip.ParseAddr(kamailio)
	if err := errors.Join(err, kerr); err != nil {
		return err
	}
	t, err := g2.CallTopology(network, p, k, uas)
	if err != nil {
		return err
	}
	if !call {
		lines, err := g2.ExtraUAs(t, extra)
		if err != nil {
			return err
		}
		_, err = io.WriteString(stdout, g2.UAList(t)+lines)
		return err
	}
	rt, err := containers.New()
	if err != nil {
		return err
	}
	dir, err := filepath.Abs(out)
	if err != nil {
		return err
	}
	return g2.Place(ctx, rt, t, dir, c, lose)
}

// labCall places the call that -call names, as call does, between the
// UAs of the lab's G0b topology, through the Kamailio of the chart on cp.
func labCall(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("lab-call", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sshDir := fs.String("ssh", "", "")
	out := fs.String("out", "", "")
	name := fs.String("call", "path", "")
	d := fs.Duration("duration", 0, "")
	err := fs.Parse(args)
	c, ok := callOf(fs, *name, *d)
	if err != nil || !ok || fs.NArg() > 0 || *sshDir == "" || *out == "" {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	dir, err := filepath.Abs(*out)
	if err == nil {
		s := lab.SSH{User: "dravoip", Key: filepath.Join(*sshDir, "id_ed25519"), KnownHosts: filepath.Join(*sshDir, "known_hosts")}
		err = placeLab(ctx, lab.LocalExec(), s, lab.G0b(), topology.G0b(), dir, lab.NewRunID(), c)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "path: %v\n", err)
		return 1
	}
	return 0
}

// writeDTLS writes g0b.DTLSNotes of the run r in call, or why there are none,
// to dir/dtls.txt.
func writeDTLS(dir, call string, r runjson.Run) error {
	notes, err := g0b.DTLSNotes(call, r)
	if err != nil {
		notes = []string{"not measured: " + g0a.MaskText(call, err.Error())}
	}
	return os.WriteFile(filepath.Join(dir, "dtls.txt"), []byte(strings.Join(notes, "\n")+"\n"), 0o600)
}

// placeLab places a lab call; tests replace it.
var placeLab = g2.PlaceLab

// judgeFormal judges the formal run in dir/call, writes M02's, M15-MVP's,
// M21's and NG01's runs of it if it is M01's, and prints its verdict; it
// exits 0 only for a PASS.
// Another case's call, such as M20's, may be meant to fail its RTCP.
func judgeFormal(dir string, stdout, stderr io.Writer) int {
	call := filepath.Join(dir, "call")
	unmarked := unholdDerived(dir)
	r, err := formal(dir, call)
	if err == nil && r.CaseID == "M01" {
		err = writeDerived(dir, call, r)
	}
	if err == nil && g0b.Reoffers(r.CaseID) && len(r.NotStarted) == 0 {
		err = writeDTLS(dir, call, r)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "path: %v\n", errors.Join(err, unmarked))
		return 1
	}
	v := r.Verdict
	_, _ = fmt.Fprintf(stdout, "path: %s\n", v.Value)
	for _, why := range v.Reasons {
		_, _ = fmt.Fprintln(stdout, why)
	}
	if v.Value != "PASS" {
		return 1
	}
	return 0
}

// judgeRun is g0b.JudgeFormal; tests replace it, since it analyzes the
// run's captures.
var judgeRun = g0b.JudgeFormal

// otherJudges are the cases that g0run runs formally too and whose own judges
// see what they add to the path case. g2path.sh refuses the same.
var otherJudges = []string{"M04", "M10", "M11", "M16", "M17", "NG05", "NG11"}

// formal judges the formal run in call by the oracle its run.json names
// and the checks of the path run in dir, and returns the judged run.
func formal(dir, call string) (runjson.Run, error) {
	r, err := decodeRun(call)
	if err != nil {
		return runjson.Run{}, err
	}
	if r.Purpose != "formal" {
		return runjson.Run{}, fmt.Errorf("run %s is not a formal run", r.RunID)
	}
	if slices.Contains(otherJudges, r.CaseID) {
		return runjson.Run{}, fmt.Errorf("run %s is of case %s, which has another judge", r.RunID, r.CaseID)
	}
	// A run that did not start keeps its verdict: there is no call to judge.
	if len(r.NotStarted) > 0 {
		return r, nil
	}
	// Nor does one that ended before its fault.
	if v := g0b.Unprepared(call, r); v != nil {
		r.Verdict = v
		return r, nil
	}
	// Nor one without UAs: its verdict names the step that failed.
	if r.Uncalled() {
		return r, nil
	}
	if err := offline.Unhold(call, r); err != nil {
		return runjson.Run{}, err
	}
	o, err := oracle.LoadByHash(string(r.OracleSHA256))
	if err != nil {
		return runjson.Run{}, err
	}
	judgments := g2.Judgments
	if r.CaseID == "M20" {
		judgments = g2.RTPJudgments
	}
	if r.CaseID == "M20" && r.Variant == "stop-relay" {
		stopped, err := relayStopped(dir, r)
		if err != nil {
			return runjson.Run{}, err
		}
		if stopped {
			judgments = g2.StoppedJudgments
		}
	}
	if c := g0b.Answered(r, g2.PathCall); c != g2.PathCall {
		judgments = func(dir, call string, from, to time.Time) ([]runjson.Judgment, []runjson.File, error) {
			return g2.AnsweredJudgments(dir, call, c.Callee, from, to)
		}
	}
	if r.CaseID == "M15-P2" {
		judgments = func(dir, call string, _, _ time.Time) ([]runjson.Judgment, []runjson.File, error) {
			return g2.RefreshedJudgments(dir, call, r)
		}
	}
	if r.CaseID == "N01" || r.CaseID == "N02" {
		judgments = func(dir, call string, _, _ time.Time) ([]runjson.Judgment, []runjson.File, error) {
			return g2.NATJudgments(dir, call, r)
		}
	}
	if g0b.Reoffers(r.CaseID) {
		judgments = func(dir, call string, _, _ time.Time) ([]runjson.Judgment, []runjson.File, error) {
			return sip.RolledBackJudgments(dir, call, r)
		}
	}
	js, files, err := judgments(dir, call, r.Start, r.End)
	if err != nil {
		return runjson.Run{}, err
	}
	rec, kept, err := g2.Record(dir, call)
	// The same log voids path-kamailio-guards, so the run is judged with
	// the record but its guard counts and is INVALID; Validate holds that
	// pairing.
	if err != nil && !errors.Is(err, g2.ErrKamailioLog) {
		return runjson.Run{}, err
	}
	return judgeRun(call, o, append(js, g2.StageJudgment(dir, r)), append(files, kept...), rec)
}

// relayStopped reports whether the relay ended in the call of r, the run of
// M20's stop-relay in dir: its stop was observed, or it ended and not as
// planned. g2path.sh drains a relay that the run did not stop.
func relayStopped(dir string, r runjson.Run) (bool, error) {
	var re v1alpha1.RelayEpoch
	err := g2.ReadJSON(dir, "relayepoch.json", &re)
	return !slices.Contains([]string{"", "PlannedEnd"}, re.Status.Node.EndReason) || slices.ContainsFunc(r.Injections, func(in runjson.Injection) bool {
		return in.Kind == "stop-relay" && in.Observed
	}), err
}

// writeM02 writes M02's run of the call that r, a judged formal run, made
// to dir/m02/run.json.
func writeM02(dir string, r runjson.Run) error {
	m, err := mediag2.M02(r)
	if err != nil {
		return err
	}
	return writeRun(filepath.Join(dir, "m02"), m)
}

// writeM15 writes M15-MVP's run of the call that r, a judged formal run
// of M01, made to dir/m15/run.json.
func writeM15(dir string, r runjson.Run) error {
	m, err := g2.M15(filepath.Join(dir, "call"), r)
	if err != nil {
		return err
	}
	return writeRun(filepath.Join(dir, "m15"), m)
}

// writeRun writes r to dir/run.json and makes dir.
func writeRun(dir string, r runjson.Run) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return g0a.WriteRunJSON(dir, r)
}

// writeM21 writes M21's run of the call that r, a judged formal run of
// M01, made to dir/m21/run.json.
func writeM21(dir string, r runjson.Run) error {
	m, err := g2.M21(dir, filepath.Join(dir, "call"), r)
	if err != nil {
		return err
	}
	return writeRun(filepath.Join(dir, "m21"), m)
}

// writeNG01 writes NG01's run of the call that r, a judged formal run of
// M01, made to dir/ng01/run.json, and its notes to dir/ng01/notes.txt.
func writeNG01(dir string, r runjson.Run) error {
	m, notes, err := g2.NG01(dir, filepath.Join(dir, "call"), r)
	if err != nil {
		return err
	}
	ng01 := filepath.Join(dir, "ng01")
	if err := os.MkdirAll(ng01, 0o755); err != nil {
		return err
	}
	var b strings.Builder
	for _, n := range notes {
		b.WriteString(n + "\n")
	}
	if err := os.WriteFile(filepath.Join(ng01, "notes.txt"), []byte(b.String()), 0o644); err != nil {
		return err
	}
	return g0a.WriteRunJSON(ng01, m)
}

// environmentOf is g0b.Environment; tests replace it, as judgeRun.
var environmentOf = g0b.Environment

// decodeRun reads the run.json in dir.
func decodeRun(dir string) (runjson.Run, error) {
	f, err := os.Open(filepath.Join(dir, "run.json"))
	if err != nil {
		return runjson.Run{}, err
	}
	r, err := runjson.Decode(f)
	return r, errors.Join(err, f.Close())
}

// unholdDerived marks the runs that writeDerived wrote to dir before as not
// judged, as offline.Unhold does.
func unholdDerived(dir string) error {
	var errs []error
	for _, sub := range []string{"m02", "m15", "m21", "ng01"} {
		r, err := decodeRun(filepath.Join(dir, sub))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil {
			err = offline.Unhold(filepath.Join(dir, sub), r)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", sub, err))
		}
	}
	return errors.Join(errs...)
}

// sharedRows are the judgments of M01's run that judge what the rules for
// every lab case ask of each run, so also of the runs that writeDerived writes.
var sharedRows = []runjson.ID{"path-kamailio-guards", "path-cfg-reads", "path-control-objects", "path-evidence", "path-stage-commit"}

// writeDerived writes the runs that the call of r, a judged formal run of
// M01 in call, also makes. They get r as INVALID when its environment did
// not hold or one of sharedRows is void, as the failure that r's verdict
// names may be M01's alone.
func writeDerived(dir, call string, r runjson.Run) error {
	if len(r.NotStarted) == 0 && !r.Uncalled() {
		why, err := environmentOf(call, r)
		if err != nil {
			return err
		}
		for _, j := range r.Judgments {
			if j.Result == "void" && slices.Contains(sharedRows, j.ID) {
				why = append(why, j.Reasons...)
			}
		}
		if len(why) > 0 {
			r.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "environment", Reasons: why}
		}
	}
	for _, write := range []func(string, runjson.Run) error{writeM02, writeM15, writeM21, writeNG01} {
		if err := write(dir, r); err != nil {
			return err
		}
	}
	return nil
}
