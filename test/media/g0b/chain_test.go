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
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/bridgenf"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/clock"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// chainOps is gatedOps whose push, config reads, pull, analysis and
// teardown are labOps' on a fake lab of empty VMs, which plays back the
// recorded call: its captures, its UAs' outputs and Kamailio's log.
type chainOps struct {
	gatedOps
	called *bool
}

func (o chainOps) lab() labOps { return labOps{o.d} }

// The run starts before the recorded call and ends after it.
func (o chainOps) now() time.Time {
	if *o.called {
		return o.t0.Add(48 * time.Second)
	}
	return o.t0
}

func (o chainOps) push(ctx context.Context, rc RunContext, c g0a.Call) error {
	return o.lab().push(ctx, rc, c)
}

func (o chainOps) startMonitors(ctx context.Context, rc RunContext) (monitorSet, error) {
	return formalOps{gatedOps: o.gatedOps}.startMonitors(ctx, rc)
}

func (o chainOps) startCaptures(_ context.Context, rc RunContext) (captureSet, error) {
	if err := os.CopyFS(filepath.Join(rc.Dir, "capture"), os.DirFS(filepath.Join(recordedM01, "capture"))); err != nil {
		return nil, err
	}
	for _, f := range g0a.LinkStatsFiles {
		writeFile(o.t, filepath.Join(rc.Dir, f), `[{"ifname":"lab-media","stats64":{"tx":{"dropped":0}}}]`)
	}
	at := func(d time.Duration) string { return o.t0.Add(d).Format(time.RFC3339Nano) }
	for _, iface := range CaptureIfaces(o.d.Lab) {
		pcap, stderr, exit, record := captureFiles(rc.Dir, iface)
		_, st, err := capture.ReadUDP(pcap)
		if err != nil {
			return nil, err
		}
		writeFile(o.t, stderr, fmt.Sprintf("tcpdump: listening on %s, link-type EN10MB (Ethernet), snapshot length 262144 bytes\n"+
			"%d packets captured\n%d packets received by filter\n0 packets dropped by kernel\n", iface, st.Frames, st.Frames))
		writeFile(o.t, exit, "0\n")
		writeFile(o.t, record, fmt.Sprintf(`{"Start":%q,"SignalAt":%q,"End":%q,"Argv":["sudo","tcpdump","--immediate-mode"]}`,
			at(time.Second), at(45*time.Second), at(46*time.Second)))
	}
	return fakeCaps{o.fakeOps}, nil
}

func (o chainOps) startWorkload(ctx context.Context, rc RunContext, _ g0a.Call) error {
	_, err := o.lab().readKamailioCfg(ctx, rc, "start")
	return err
}

func (o chainOps) call(context.Context, RunContext, g0a.Call, <-chan struct{}, again) (time.Time, error) {
	*o.called = true
	return o.t0.Add(44 * time.Second), nil
}

func (o chainOps) pull(ctx context.Context, rc RunContext, c g0a.Call) error {
	return o.lab().pull(ctx, rc, c)
}

func (o chainOps) recordBuild(ctx context.Context, rc RunContext, workload bool) error {
	writePjsuaBuild(o.t, rc.Dir)
	writeFile(o.t, filepath.Join(rc.Dir, g0a.KamailioCheckLog), "config file ok, exiting...\n")
	if _, err := o.lab().readKamailioCfg(ctx, rc, "end"); err != nil {
		return err
	}
	return o.gatedOps.recordBuild(ctx, rc, workload)
}

func (o chainOps) teardown(ctx context.Context, rc RunContext) (error, error) {
	return o.lab().teardown(ctx, rc)
}

func (o chainOps) analyze(rc RunContext, c g0a.Call) []g0a.Check { return o.lab().analyze(rc, c) }

// Its probes answer from the run's start until after the call.
func (o chainOps) startProbes(_ context.Context, rc RunContext) (probeSet, error) {
	for _, vm := range rc.Sets.Clock {
		writeFile(o.t, probeFile(rc, vm), probeLines(float64(o.t0.UnixMilli()), 25000, 0, 0)+"final 0 0 vmboot 200 7\n")
	}
	return chainProbes{fakeProbes{o.fakeOps}}, nil
}

type chainProbes struct{ fakeProbes }

func (p chainProbes) PreRun(ctx context.Context) ([]PreRunResult, error) {
	r, err := p.fakeProbes.PreRun(ctx)
	for i := range r {
		r[i].From, r[i].To = HostNS(p.o.t0.Add(time.Second).UnixNano()), HostNS(p.o.t0.Add(11*time.Second).UnixNano())
	}
	return r, err
}

// A run of M01 on a lab whose VMs hold nothing yet, from the push to its
// run.json: what each step writes, the next one finds.
func TestRunM01Chain(t *testing.T) {
	s, d, rc := evidenceRun(t)
	for i := range d.Build.Images[:2] {
		d.Build.Images[i].Kind = "archive"
	}
	f := newLabFake(t)
	f.fs, f.outputs = newFSVMs(t), recordedM01
	log, err := os.ReadFile(filepath.Join(recordedM01, "logs", "dravoip-g0b-kamailio.log"))
	if err != nil {
		t.Fatal(err)
	}
	f.answer = func(where string, argv []string) (string, error, bool) {
		cmd := strings.Join(argv, " ")
		switch _, files, cat := strings.Cut(cmd, " -c kamailio -- cat "); {
		case where == "cp" && cat:
			// The running Kamailio has the files the push left on cp.
			var out []byte
			for name := range strings.FieldsSeq(files) {
				b, err := os.ReadFile(f.fs.local("10.78.0.10", filepath.Join(KamailioDir, rc.RunID, filepath.Base(name))))
				if err != nil {
					return "", err, true
				}
				out = append(out, b...)
			}
			return string(out), nil, true
		case where == "cp" && strings.Contains(cmd, "logs -n kube-system kamailio-cp"):
			return string(log), nil, true
		case strings.Contains(cmd, "get pods -n "+lab.Namespace), strings.Contains(cmd, "delete pods"), strings.HasPrefix(cmd, "sudo -n rm -f"),
			argv[0] == "sh" && strings.Contains(cmd, "podman"):
			return "", nil, true
		}
		return "", nil, false
	}
	td := testDeps(t, f)
	d.Exec, d.SSH, d.Sleep, d.Now, d.Mono = td.Exec, td.SSH, td.Sleep, td.Now, td.Mono
	g := s.Gates
	g.Host.Kernel.Release, g.Host.Clocksource = testRelease, "kvm-clock"
	g.Host.Bridge = bridgenf.State{Bridges: map[string]bridgenf.Flags{lab.MediaBridge: {}, lab.MgmtBridge: {}}}
	t0 := time.Date(2026, 12, 12, 12, 55, 40, 0, time.UTC)
	g.Host.BridgeAt = t0.Add(time.Second)
	for _, vm := range rc.Sets.Clock {
		v := g.VMs[vm]
		v.Convergence = clock.Convergence{From: t0.Add(-20 * time.Second), To: t0.Add(-10 * time.Second), Converged: true,
			Last: clock.Tracking{RefID: "0A4E0001", Leap: "Normal", Skew: 1.5, SystemTime: 0.0002}}
		g.VMs[vm] = v
	}
	o := chainOps{gatedOps{fakeOps: &fakeOps{t: t, t0: t0}, d: d, gates: g}, new(bool)}
	rc.Dir = filepath.Join(t.TempDir(), "run")
	got, err := runM01(t.Context(), o, d, rc, evidenceCall)
	if err != nil || !got.Verdict.OK {
		t.Fatalf("verdict %+v, %v", got.Verdict, err)
	}
	r := readRun(t, rc.Dir)
	if err := r.Validate(); err != nil {
		t.Errorf("run.json: %v", err)
	}
	if len(r.UAs) != 2 || len(r.Resolved.CallIDs) != 1 || len(r.Directions) != 2 || len(r.Kamailio.CfgReads) == 0 {
		t.Fatalf("run.json: %d UAs, calls %q, %d directions, config reads %+v", len(r.UAs), r.Resolved.CallIDs, len(r.Directions), r.Kamailio.CfgReads)
	}
	for _, dir := range r.Directions {
		if l := dir.Loss.EndToEnd; l.Denominator != 999 || l.Lost != 0 {
			t.Errorf("%s to %s: lost %d of %d packets, want 0 of 999", dir.From, dir.To, l.Lost, l.Denominator)
		}
	}
	for _, path := range []string{"ua-a/out/rec.wav", "ua-b/out/rec.wav", "capture/bridge.pcap"} {
		want, err := os.ReadFile(filepath.Join(recordedM01, path))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(r.Files, func(f runjson.File) bool { return string(f.Path) == path && string(f.SHA256) == sha(want) }) {
			t.Errorf("run.json does not list the recorded %s", path)
		}
	}
	if got, err := os.ReadFile(filepath.Join(rc.Dir, "logs", "dravoip-g0b-kamailio.log")); err != nil || !slices.Equal(got, log) {
		t.Errorf("Kamailio's log in the run directory: %d bytes, %v; want the recorded %d", len(got), err, len(log))
	}
}
