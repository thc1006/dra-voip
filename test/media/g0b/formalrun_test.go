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
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/bridgenf"
	"github.com/thc1006/dra-voip/test/media/clock"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// formalOps is gatedOps of a formal run over the G2 path: its monitors
// cover the run, and the UAs, chronyd and the steal samplers leave their
// records.
type formalOps struct {
	gatedOps
	bridge bool // the bridge captured, but no call shows there either
	tries  int  // of the second call, 8 s apart and all on the first's relay, if the call fails
	fails  bool // the first call got no relay
}

func (o formalOps) call(ctx context.Context, rc RunContext, c g0a.Call, ended <-chan struct{}, redo again) (time.Time, error) {
	if o.fails {
		return time.Time{}, errors.New("no relay took the first call")
	}
	if o.tries == 0 {
		return o.fakeOps.call(ctx, rc, c, ended, redo)
	}
	at := o.t0.Add(time.Second)
	s := secondCall{First: pick{"a", "relay-1", at}}
	for n := 1; n <= o.tries; n++ {
		s.Tries = append(s.Tries, pick{"c", "relay-1", at.Add(time.Duration(n) * 8 * time.Second)})
	}
	return time.Time{}, errors.Join(lab.WriteRecord(filepath.Join(rc.Dir, secondCallFile), s), s.failed())
}

func (o formalOps) startMonitors(_ context.Context, rc RunContext) (monitorSet, error) {
	for _, m := range o.d.Lab.StealHosts() {
		writeFile(o.t, filepath.Join(rc.Dir, "lab", "steal-"+m+".txt"), "1765108800000000000 cpu 1 2 3 4 5 6 7 8 0 0\n")
	}
	for _, m := range append([]string{lab.HostRole}, rc.Sets.Clock...) {
		for _, f := range []string{"chronyd-", "chrony-tracking-"} {
			writeFile(o.t, filepath.Join(rc.Dir, "lab", f+m+".txt"), "sample\n")
		}
		for i, at := range []time.Time{o.t0.Add(-time.Minute), o.t0.Add(time.Hour)} {
			end := map[int]string{0: "start", 1: "end"}[i]
			writeFile(o.t, filepath.Join(rc.Dir, "lab", "journal-"+end+"-"+m+".json"),
				fmt.Sprintf(`{"cursor":"%s-%d","bootID":"%s-b","realtimeNS":%d,"hostNS":%d}`, m, i, m, at.UnixNano(), at.UnixNano()))
		}
	}
	writeFile(o.t, filepath.Join(rc.Dir, "lab", "domain-events.txt"), "")
	writeFile(o.t, filepath.Join(rc.Dir, "lab", "monitors.json"), "[]")
	return coveringMons{fakeMons{o.fakeOps}}, o.step("startMonitors")
}

type coveringMons struct{ fakeMons }

func (m coveringMons) Stop(ctx context.Context) ([]MonitorRecord, error) {
	recs, err := m.fakeMons.Stop(ctx)
	for _, vm := range []string{"ua-1", "ua-2"} {
		recs = append(recs, MonitorRecord{Source: "domain-events", Host: vm, Ready: true, From: m.o.t0.Add(-time.Minute), To: m.o.t0.Add(time.Hour), End: EndStopped})
	}
	return recs, err
}

func (o formalOps) pull(ctx context.Context, rc RunContext, c g0a.Call) error {
	for _, ua := range []string{c.Caller, c.Callee} {
		for _, f := range []string{"rec.wav", "stdout.log", "pjsua.log"} {
			writeFile(o.t, filepath.Join(rc.Dir, ua, "out", f), f+"\n")
		}
	}
	return o.fakeOps.pull(ctx, rc, c)
}

// writePjsuaBuild writes the records of the pjsua image's build in run dir.
func writePjsuaBuild(t *testing.T, dir string) {
	t.Helper()
	for name, body := range map[string]string{"configure-args.txt": "--disable-video\n", "conf-backend.txt": "PJMEDIA_CONF_SWITCH_BOARD_BACKEND\n",
		"config-site.sha256": strings.Repeat("c", 64) + "  config_site.h\n"} {
		writeFile(t, filepath.Join(dir, "images", "pjsua", name), body)
	}
}

// It records the pjsua build as the build does.
func (o formalOps) recordBuild(ctx context.Context, rc RunContext, workload bool) error {
	writePjsuaBuild(o.t, rc.Dir)
	// The chart's Kamailio checked and gave its g2.cfg, and the
	// SetAuthorities were read.
	writeG2Kamailio(o.t, rc.Dir)
	if err := lab.WriteRecord(filepath.Join(rc.Dir, topologyFile), topology.G0b()); err != nil {
		o.t.Fatal(err)
	}
	writeFile(o.t, filepath.Join(rc.Dir, g0a.KamailioCheckLog), "config file ok, exiting...\n")
	return o.gatedOps.recordBuild(ctx, rc, workload)
}

// Its netem leaves the records a calibrated netem leaves.
func (o formalOps) startNetem(ctx context.Context, rc RunContext, taps []netemTap) (netemSet, []string, error) {
	if len(taps) != 2 {
		o.t.Errorf("netem on %d taps, want both UAs'", len(taps))
	}
	n := &hostNetem{dir: rc.Dir, netem: *rc.Item.Netem}
	if err := n.writeCalibration(netemCalibration{Accepted: true}, nil, nil); err != nil {
		o.t.Fatal(err)
	}
	writeFile(o.t, filepath.Join(rc.Dir, tcQdiscFile), "[]")
	return o.fakeOps.startNetem(ctx, rc, taps)
}

// Its relays' VMs captured lo, filtered, but Kamailio's tap left no
// record, so no call shows in the captures.
func (o formalOps) startCaptures(ctx context.Context, rc RunContext) (captureSet, error) {
	at := func(d time.Duration) string { return o.t0.Add(d).Format(time.RFC3339Nano) }
	for _, vm := range []string{"worker-a", "worker-b"} {
		pcap, stderr, exit, record := relayFiles(rc.Dir, vm)
		writeFile(o.t, pcap, string(emptyPCAP))
		writeFile(o.t, stderr, "tcpdump: listening on lo, link-type EN10MB (Ethernet)\n0 packets captured\n0 packets dropped by kernel\n")
		writeFile(o.t, exit, "0\n")
		writeFile(o.t, relayFilterFile(rc.Dir, vm), "checked\n")
		writeFile(o.t, record, fmt.Sprintf(`{"Start":%q,"SignalAt":%q,"End":%q,"Tcpdump":"4.99.5","Libpcap":"1.10.5","Argv":["sh","-c","tcpdump --immediate-mode"],`+
			`"Filter":"tcp port 26450","Interface":"lo","LastWriteAt":%q}`, at(time.Second), at(40*time.Second), at(41*time.Second), at(2*time.Second)))
	}
	if o.bridge {
		pcap, stderr, exit, record := captureFiles(rc.Dir, lab.MediaBridge)
		writeFile(o.t, pcap, string(emptyPCAP))
		writeFile(o.t, stderr, "tcpdump: listening on "+lab.MediaBridge+", link-type EN10MB (Ethernet)\n0 packets captured\n0 packets dropped by kernel\n")
		writeFile(o.t, exit, "0\n")
		writeFile(o.t, record, fmt.Sprintf(`{"Start":%q,"End":%q,"Argv":["sudo","tcpdump","--immediate-mode"]}`, at(time.Second), at(41*time.Second)))
	}
	return o.gatedOps.startCaptures(ctx, rc)
}

// lossOf is a direction's loss that the bridge capture showed: none of 1000.
func lossOf() runjson.DirectionLoss {
	l := runjson.LossResult{Denominator: 1000, Segments: 1, Sender: &runjson.Side{Packets: 1000}, Receiver: &runjson.Side{Packets: 1000}}
	return runjson.DirectionLoss{SenderToRelay: l, RelayToReceiver: l, EndToEnd: l}
}

// A fake formal run over the G2 path writes a run.json that Encode takes,
// also when no call shows at the bridge either, when M20's second call got
// no relay of its own, or when the first call failed.
func TestRunM01FormalG2RunJSON(t *testing.T) {
	for _, tc := range []struct {
		name   string
		bridge bool // an empty bridge capture, which RecordBridgeCalls judges
		tries  int  // of the second call
		fails  bool
		health []string
	}{
		{"no call at Kamailio's tap", false, 0, false, []string{"relay-worker-a ng-backend ready false", "relay-worker-b ng-backend ready false"}},
		{"no call at the bridge", true, 0, false, []string{"bridge  ready false", "relay-worker-a ng-backend ready false", "relay-worker-b ng-backend ready false"}},
		{"no relay of its own", true, 11, false, []string{"bridge  ready false", "relay-worker-a ng-backend ready false", "relay-worker-b ng-backend ready false"}},
		{"no relay for the first call", true, 0, true, []string{"bridge  ready false", "relay-worker-a ng-backend ready false", "relay-worker-b ng-backend ready false"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldRules, oldLoaded := checkModules, checkLoaded
			t.Cleanup(func() { checkModules, checkLoaded = oldRules, oldLoaded })
			loaded := func(...string) (runjson.Reason, error) { return "", nil }
			checkModules, checkLoaded = loaded, loaded
			s, d, rc := evidenceRun(t)
			d.G2, d.Topology.G2 = true, true
			// The machines of the run, as g0run lab -g2 takes them.
			sets, err := MachineSets(d.Lab, d.Topology, evidenceCall, nil)
			if err != nil {
				t.Fatal(err)
			}
			rc.Sets = sets
			td := testDeps(t, newLabFake(t))
			d.Sleep, d.Now, d.Mono = td.Sleep, td.Now, td.Mono
			for i := range d.Build.Images[:2] {
				d.Build.Images[i].Kind = "archive"
			}
			g := s.Gates
			g.Host.Kernel.Release, g.Host.Clocksource = testRelease, "kvm-clock"
			g.Host.Bridge = bridgenf.State{Bridges: map[string]bridgenf.Flags{lab.MediaBridge: {}, lab.MgmtBridge: {}}}
			for _, vm := range rc.Sets.Clock {
				f := g.VMs[vm]
				// The fake probes start 9.8 s into the host's clock.
				f.Convergence = clock.Convergence{From: time.Unix(1, 0), To: time.Unix(9, 0), Converged: true,
					Last: clock.Tracking{RefID: "0A4E0001", Leap: "Normal", Skew: 1.5, SystemTime: 0.0002}}
				g.VMs[vm] = f
			}
			o := formalOps{gatedOps: gatedOps{fakeOps: &fakeOps{t: t, t0: s.Start}, d: d, gates: g}, bridge: tc.bridge, tries: tc.tries, fails: tc.fails}
			if !tc.bridge {
				var calls []string
				fakeBridgeCalls(t, &calls)
				bridge := recordBridgeCalls
				recordBridgeCalls = func(r *runjson.Run, dir string, top topology.Topology, cs []g0a.Call, m []runjson.Marker, n *nat.NAT) error {
					err := bridge(r, dir, top, cs, m, n)
					for i := range r.Directions {
						r.Directions[i].Loss = lossOf()
					}
					return err
				}
			}
			nm := lab.Netem{DelayMs: 150, JitterMs: 70}
			rc.Dir = filepath.Join(t.TempDir(), "run")
			rc.Item = &Item{Item: baseline.Item{CaseID: "M01", Declared: "pass"}, Oracle: testOracle, Purpose: "formal", Series: 1, Attempt: 1,
				PlanSHA256: strings.Repeat("a", 64), OracleSHA256: strings.Repeat("b", 64), Netem: &nm}
			uas, why := 2, "path judge has not judged the run"
			if tc.tries > 0 {
				rc.Item.CaseID, rc.Item.Variant = "M20", "stop-relay"
				uas, why = 0, "the second call's try 11 came 1m28s after the first call"
			}
			if tc.fails {
				uas, why = 0, "call: no relay took the first call"
			}
			if _, err := runM01(t.Context(), o, d, rc, evidenceCall); err != nil {
				t.Fatal(err)
			}
			// run.json exists only if Encode took it; lab/verdict.json says why not.
			b, err := os.ReadFile(filepath.Join(rc.Dir, "run.json"))
			if err != nil {
				v, _ := os.ReadFile(filepath.Join(rc.Dir, "lab", "verdict.json"))
				t.Fatalf("%v; lab/verdict.json: %s", err, v)
			}
			r, err := runjson.Decode(bytes.NewReader(b))
			if err != nil {
				t.Fatal(err)
			}
			cfg := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.TrimSuffix(string(kamailio.G2), "\n"))))
			// The relays' captures are recorded, each with health that is not
			// ready: there is no call to judge them by.
			var relays []string
			for _, h := range r.CaptureHealth {
				relays = append(relays, fmt.Sprintf("%s %s ready %v", h.Capture, h.Expect, h.Ready.OK))
			}
			if len(r.Captures) != len(tc.health) || !slices.Equal(relays, tc.health) {
				t.Errorf("run.json: %d captures, health %q; want %q", len(r.Captures), relays, tc.health)
			}
			if r.Purpose != "formal" || r.Environment != "lab" || len(r.NotStarted) > 0 || len(r.UAs) != uas || r.Kamailio == nil ||
				r.Kamailio.CfgSHA256 != runjson.SHA256(cfg) || r.Lab.NetemCalibration == "" || r.Verdict.Value != "INVALID" || !strings.Contains(string(r.Verdict.Reasons[0]), why) {
				t.Errorf("run.json: %s %s, not started %q, %d UAs, kamailio %+v, netem %q, verdict %+v", r.Purpose, r.Environment,
					r.NotStarted, len(r.UAs), r.Kamailio, r.Lab.NetemCalibration, r.Verdict)
			}
		})
	}
}
