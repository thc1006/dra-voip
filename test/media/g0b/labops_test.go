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
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestLabOpsWorkload(t *testing.T) {
	const runID = "20261207T120000Z-a1b2"
	m, err := KamailioStaticPod(runID)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(m)
	var cfgErr error
	f := newLabFake(t)
	f.answer = func(where string, argv []string) (string, error, bool) {
		switch cmd := strings.Join(argv, " "); {
		case strings.Contains(cmd, "apply -f -"), strings.HasPrefix(cmd, "sudo -n sh -c"), strings.HasPrefix(cmd, "sudo -n mv"):
			return "", nil, true
		case strings.Contains(cmd, "logs -n dravoip-g0b relay-"):
			return "Startup complete\n", nil, true
		case strings.HasPrefix(cmd, "sudo -n sha256sum"):
			return hex.EncodeToString(sum[:]) + "  x\n", nil, true
		case strings.Contains(cmd, "get pod kamailio-cp"):
			return mirrorJSON("api-1", "static-1", runID, "containerd://c1"), nil, true
		case strings.HasPrefix(cmd, "sudo -n crictl logs c1"):
			return "G0-READY\n", nil, true
		case strings.Contains(cmd, "get pod relay-"):
			return relayPodJSON("u1", runID, "containerd://c0ffee", "sha256:1"), nil, true
		case strings.HasPrefix(cmd, "sudo -n crictl inspect -o json c0ffee"):
			return `{"info": {"pid": 4242}}`, nil, true
		case cmd == "sh -c cat /proc/4242/task/*/stat":
			return statLine(4242, "rtpengine", 0, 0) + statLine(4243, "poller", 20, 1), nil, true
		case strings.HasSuffix(cmd, "exec -n kube-system kamailio-cp -c kamailio -- cat /cfg/g0.cfg /cfg/g0-sets.cfg /cfg/g0-variant.cfg"):
			return "g0 and sets\n", cfgErr, true
		}
		return "", nil, false
	}
	d := testDeps(t, f)
	rc := RunContext{RunID: runID, Dir: t.TempDir()}
	if err := (labOps{d}).startWorkload(context.Background(), rc, m01); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(rc.Dir, schedulingFile)); err != nil || strings.Count(string(b), `"SCHED_FIFO 20": 1`) != 2 {
		t.Errorf("scheduling record %s, %v; want both relays SCHED_FIFO", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(rc.Dir, "kamailio/read-start.cfg")); err != nil || string(b) != "g0 and sets\n" {
		t.Errorf("config at the start: %q, %v", b, err)
	}
	applied := slices.IndexFunc(f.calls, func(c string) bool { return strings.Contains(c, "logs -n dravoip-g0b relay-2") })
	staged := slices.IndexFunc(f.calls, func(c string) bool { return strings.Contains(c, "dravoip-kamailio.json.new") })
	if len(f.called("apply -f -")) != 2 || applied < 0 || staged < applied {
		t.Errorf("relays must be up before Kamailio: %q", f.calls)
	}
	cfgErr = errors.New("no container")
	if err := (labOps{d}).startWorkload(context.Background(), rc, m01); !errors.Is(err, cfgErr) {
		t.Errorf("startWorkload with a config not read = %v, want %v", err, cfgErr)
	}
}

func TestLabOpsGiveConnect(t *testing.T) {
	f := newLabFake(t)
	f.fs = newFSVMs(t)
	d := testDeps(t, f)
	vm, _ := d.Lab.HostOf("ua-b")
	in := f.fs.local(vm.Mgmt.String(), path.Join(RunsDir, testRunID, "ua-b", "in"))
	rc := RunContext{RunID: testRunID, Dir: t.TempDir()}
	for _, dir := range []string{in, filepath.Join(rc.Dir, "ua-b", "in")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 12, 7, 12, 0, 5, 123456789, time.UTC)
	err := labOps{d}.giveConnect(t.Context(), rc, "ua-b", func(context.Context) (time.Time, error) { return at, nil })
	b, rerr := os.ReadFile(filepath.Join(in, "connect"))
	fi, serr := os.Stat(filepath.Join(in, "connect"))
	if err = errors.Join(err, rerr, serr); err != nil || string(b) != "1796644805.123456\n" || fi.Mode().Perm()&0o004 == 0 {
		t.Fatalf("connect file %q, %v; want the connect's time, readable by the wrapper", b, err)
	}
	if local, err := os.ReadFile(filepath.Join(rc.Dir, "ua-b", "in", "connect")); err != nil || !bytes.Equal(local, b) {
		t.Errorf("run directory's connect file %q, %v; want %q", local, err, b)
	}
	if err := (labOps{d}).giveConnect(t.Context(), rc, "ua-b", func(context.Context) (time.Time, error) {
		return time.Time{}, errors.New("no ACK")
	}); err == nil {
		t.Error("gave a connect that did not come")
	}
}

func TestLabOpsTeardown(t *testing.T) {
	for _, left := range []string{"", "pod/relay-1\n", "no log"} {
		f := newLabFake(t)
		f.answer = func(_ string, argv []string) (string, error, bool) {
			switch cmd := strings.Join(argv, " "); {
			case strings.Contains(cmd, "logs -n kube-system kamailio-cp") && left == "no log":
				return "", errors.New(`pods "kamailio-cp" not found`), true
			case strings.Contains(cmd, "logs -n kube-system kamailio-cp"):
				return "kamailio log\n", nil, true
			case strings.Contains(cmd, "get pods -n dravoip-g0b") && left != "no log":
				return left, nil, true
			case strings.Contains(cmd, "delete pods"), strings.HasPrefix(cmd, "sudo -n rm -f"), argv[0] == "sh" && strings.Contains(cmd, "podman"):
				return "", nil, true
			}
			return "", nil, false
		}
		d := testDeps(t, f)
		rc := RunContext{RunID: "20261207T120000Z-a1b2", Dir: t.TempDir()}
		if err := os.MkdirAll(filepath.Join(rc.Dir, "logs"), 0o755); err != nil {
			t.Fatal(err)
		}
		cleanup, evidence := labOps{d}.teardown(context.Background(), rc)
		if (cleanup != nil) != (left == "pod/relay-1\n") || (evidence != nil) != (left == "no log") {
			t.Errorf("left %q: cleanup %v, evidence %v", left, cleanup, evidence)
		}
		if b, _ := os.ReadFile(filepath.Join(rc.Dir, "logs/dravoip-g0b-kamailio.log")); (string(b) == "kamailio log\n") == (left == "no log") {
			t.Errorf("Kamailio log %q", b)
		}
		if n := len(f.called("rm -f dravoip-g0b-ua-")); n != 4 {
			t.Errorf("%d UA containers removed, want 4: %q", n, f.calls)
		}
	}
}

// TestLabOpsCallRemovesTools checks that a call removes the tools it pushed
// as the teardown stops, ended by the run's abort, and returns the error.
func TestLabOpsCallRemovesTools(t *testing.T) {
	old := pushTool
	pushTool = func(context.Context, Deps, string, lab.VM, string, string) error { return nil }
	t.Cleanup(func() { pushTool = old })
	errRM := errors.New("rm failed")
	var removed bool
	exec := func(ctx context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
		if strings.Join(unquote(t, argv[len(argv)-1]), " ") != "rm -rf -- /var/lib/dravoip/runs/r1-tools" {
			return nil, nil, nil
		}
		_, bounded := ctx.Deadline()
		if removed = true; !bounded || ctx.Err() == nil {
			t.Errorf("removal ran with deadline %v, error %v; want the teardown's, ended by the abort", bounded, ctx.Err())
		}
		return nil, nil, errRM
	}
	errUA := errors.New("the UAs start")
	d := Deps{Exec: exec, SSH: testSSH(t), Lab: lab.G0b(), Topology: topology.G0b(),
		Sleep: func(context.Context, time.Duration) error { return errUA }}
	rc := RunContext{RunID: "r1", Dir: t.TempDir(), Item: &Item{Item: baseline.Item{CaseID: "selftest", Variant: "5"}}}
	abort := make(chan struct{})
	close(abort)
	_, err := (labOps{d}).call(WithAbort(t.Context(), abort), rc, m01, nil, nil)
	if !removed || !errors.Is(err, errUA) || !errors.Is(err, errRM) {
		t.Errorf("call: removed %v, %v; want the tools removed and both errors", removed, err)
	}
}

func TestLabOpsWantImages(t *testing.T) {
	var d Deps
	d.Build.Images = []lab.ImageRef{{Ref: g0a.RTPengineImage, ConfigDigest: cfgRelay}, {Ref: kamailiocfg.Image, ConfigDigest: cfgKam}}
	// A repo digest never carries the tag the pin has.
	if got := (labOps{d}).wantImages(); !slices.Equal(got, wantImages) {
		t.Errorf("wantImages() = %+v, want %+v", got, wantImages)
	}
}

func TestLabOpsAnalyzeMasksPaths(t *testing.T) {
	rc := RunContext{Dir: t.TempDir()}
	o := labOps{Deps{Topology: topology.G0b()}}
	n := 0
	for _, c := range o.analyze(rc, m01) {
		text := c.Detail
		if c.Err != nil {
			text += c.Err.Error()
		}
		if strings.Contains(text, "capture/tcpdump.stderr") {
			n++
		}
		if strings.Contains(text, rc.Dir) {
			t.Errorf("%s names the run directory: %s", c.Name, text)
		}
	}
	if n == 0 {
		t.Error("no check names capture/tcpdump.stderr, which is missing")
	}
}

// A run pushed to empty VMs pulls back the UAs' recorded outputs that the
// fake lab plays back, file for file.
func TestLabOpsPullsRecordedOutputs(t *testing.T) {
	f := newLabFake(t)
	f.fs, f.outputs = newFSVMs(t), recordedM01
	o := labOps{testDeps(t, f)}
	rc := RunContext{RunID: testRunID, Dir: prepared(t)}
	if err := o.push(t.Context(), rc, m01); err != nil {
		t.Fatal(err)
	}
	if err := o.pull(t.Context(), rc, m01); err != nil {
		t.Fatal(err)
	}
	for _, ua := range []string{"ua-a", "ua-b"} {
		got, err1 := lab.LocalManifest(filepath.Join(rc.Dir, ua, "out"))
		want, err2 := lab.LocalManifest(filepath.Join(recordedM01, ua, "out"))
		if err := errors.Join(err1, err2); err != nil || len(want) == 0 || !slices.Equal(got, want) {
			t.Errorf("%s pulled %v, %v; want the recorded %v", ua, got, err, want)
		}
	}
}

// A run of X01 pushes ua-d's play file to its VM and pulls its outputs.
func TestLabOpsPushesFork(t *testing.T) {
	f := newLabFake(t)
	f.fs = newFSVMs(t)
	o := labOps{testDeps(t, f)}
	o.d.G2 = true
	rc := RunContext{RunID: testRunID, Dir: prepared(t), Item: &Item{Item: baseline.Item{CaseID: "X01", Variant: "second"}}}
	fc := g0a.Call{Caller: "ua-a", Callee: "ua-d", Duration: m01.Duration}
	if err := g0a.LayOutUAs(rc.Dir, topology.G0b(), fc, 7, g0a.DefaultTone, "podman"); err != nil {
		t.Fatal(err)
	}
	if err := o.push(t.Context(), rc, m01); err != nil {
		t.Fatal(err)
	}
	run := RunsDir + "/" + testRunID + "/ua-d/"
	if _, err := os.Stat(f.fs.local("10.78.0.22", run+"in/tone.wav")); err != nil {
		t.Errorf("ua-d's play file is not on ua-2: %v", err)
	}
	if err := os.WriteFile(f.fs.local("10.78.0.22", run+"out/stdout.log"), []byte("ringing\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := o.pull(t.Context(), rc, m01); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(rc.Dir, "ua-d", "out", "stdout.log")); string(b) != "ringing\n" {
		t.Errorf("ua-d's pulled stdout.log = %q, %v; want ringing", b, err)
	}
}

func TestLabOpsG2Workload(t *testing.T) {
	for _, admission := range []string{"Open", "Closed"} {
		f := newLabFake(t)
		f.answer = func(_ string, argv []string) (string, error, bool) {
			if strings.Contains(strings.Join(argv, " "), "get controlterm kamailio-0 -o jsonpath={.status.admission}") {
				return admission, nil, true
			}
			if strings.HasSuffix(strings.Join(argv, " "), "exec -n kamailio deploy/kamailio -c kamailio -- cat /cfg/g2.cfg") {
				return "g2\n", nil, true
			}
			if strings.HasSuffix(strings.Join(argv, " "), "exec -n kamailio deploy/kamailio -c kamailio -- kamailio -c -f /cfg/g2.cfg -M 16") {
				return "config file ok, exiting...\n", nil, true
			}
			return "", nil, false
		}
		d := testDeps(t, f)
		d.G2 = true
		rc := RunContext{RunID: testRunID, Dir: t.TempDir()}
		err := labOps{d}.startWorkload(t.Context(), rc, m01)
		if b, _ := os.ReadFile(filepath.Join(rc.Dir, "kamailio/read-start.cfg")); (string(b) == "g2\n") != (admission == "Open") {
			t.Errorf("admission %s: config at the start %q", admission, b)
		}
		if (err == nil) != (admission == "Open") || len(f.called("apply")) > 0 {
			t.Errorf("admission %s: startWorkload = %v after %q", admission, err, f.calls)
		}
		if admission != "Open" {
			continue
		}
		// Kamailio checks the config at the start when a helm step changes it.
		log := filepath.Join(rc.Dir, g0a.KamailioStartCheckLog)
		if _, err := os.Stat(log); !os.IsNotExist(err) {
			t.Errorf("%s of a call that no helm step crosses: %v", g0a.KamailioStartCheckLog, err)
		}
		writeFile(t, log, "")
		rc.G2CfgFrom = "older"
		err = labOps{d}.startWorkload(t.Context(), rc, m01)
		if b, _ := os.ReadFile(log); err != nil || string(b) != "config file ok, exiting...\n" {
			t.Errorf("%s: %q, %v", g0a.KamailioStartCheckLog, b, err)
		}
	}
}

func TestLabOpsG2TeardownLog(t *testing.T) {
	f := newLabFake(t)
	f.answer = func(_ string, argv []string) (string, error, bool) {
		switch cmd := strings.Join(argv, " "); {
		case strings.Contains(cmd, "logs -n kamailio deploy/kamailio -c kamailio"):
			return "G2-READY\n", nil, true
		case strings.Contains(cmd, "delete pods"), strings.HasPrefix(cmd, "sudo -n rm -f"), argv[0] == "sh" && strings.Contains(cmd, "podman"):
			return "", nil, true
		}
		return "", nil, false
	}
	d := testDeps(t, f)
	d.G2 = true
	rc := RunContext{RunID: testRunID, Dir: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(rc.Dir, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, evidence := (labOps{d}).teardown(t.Context(), rc); evidence != nil {
		t.Fatal(evidence)
	}
	if b, _ := os.ReadFile(filepath.Join(rc.Dir, "logs/dravoip-g0b-kamailio.log")); string(b) != "G2-READY\n" {
		t.Errorf("Kamailio log %q, want the chart's Kamailio's", b)
	}
}

// On the G2 path the chart's Kamailio Pod and the relays' Pods are checked
// against the stage's images, Kamailio's own against the lab build's.
func TestLabOpsG2Images(t *testing.T) {
	relay, exec := "localhost/dra-voip/voip-relay@"+cfgOld, "localhost/dra-voip/executor@"+cfgOld
	pod := func(ns, name, node, uid string, init, cs [][2]string) string {
		var specs, statuses []string
		for i, c := range slices.Concat(init, cs) {
			specs = append(specs, fmt.Sprintf(`{"name":%q,"image":%q}`, c[0], c[1]))
			statuses = append(statuses, fmt.Sprintf(`{"name":%q,"containerID":"containerd://%s-%d"}`, c[0], name, i))
		}
		n := len(init)
		return fmt.Sprintf(`{"metadata":{"name":%q,"namespace":%q,"uid":%q,"labels":{"app.kubernetes.io/name":%q}},"spec":{"nodeName":%q,
			"initContainers":[%s],"containers":[%s]},"status":{"initContainerStatuses":[%s],"containerStatuses":[%s]}}`,
			name, ns, uid, name, node, strings.Join(specs[:n], ","), strings.Join(specs[n:], ","), strings.Join(statuses[:n], ","), strings.Join(statuses[n:], ","))
	}
	kam := pod("kamailio", "kamailio", "cp", "k1", nil, [][2]string{{"kamailio", kamailiocfg.Image}, {"executor", exec}})
	relay1 := pod("voip-ns1", "relay-1", "worker-a", "r1", [][2]string{{"install", relay}}, [][2]string{{"relay", relay}})
	// Not the chart's: not checked.
	dns := pod("kube-system", "coredns", "cp", "d1", nil, [][2]string{{"coredns", "registry.k8s.io/coredns@" + cfgOld}})
	relay2 := strings.ReplaceAll(strings.ReplaceAll(relay1, "relay-1", "relay-2"), `"r1"`, `"r2"`)
	// A relay is its RelayEpoch's Pod, whatever its name; a Pending relay
	// has no epoch yet and is not checked.
	relayA := strings.ReplaceAll(relay1, `"relay-1"`, `"relay-a"`)
	pending := `{"metadata":{"name":"relay-1","namespace":"voip-ns2","uid":"p9"},"spec":{"containers":[{"name":"relay","image":"` + relay + `"}]},"status":{}}`
	for _, tc := range []struct {
		name, repo, kam string
		pods            []string
		want            []string
	}{
		{"stage's images", relay, cfgKam, []string{dns, kam, relay1, relay2}, nil},
		{"relays by their epochs' Pods", relay, cfgKam, []string{kam, relayA, relay2, pending}, nil},
		{"no relay-2", relay, cfgKam, []string{kam, relay1}, []string{"no Pod of relay relay-2"}},
		{"relay-2 not started", relay, cfgKam, []string{kam, relay1, strings.Replace(relay2, "containerd://relay-2-1", "", 1)},
			[]string{"voip-ns1/relay-2: relay-2/relay has no container ID yet", "relay-2/relay runs image"}},
		{"relay-2's image not pulled", relay, cfgKam, []string{kam, relay1, strings.Replace(relay2, `"containerID":"containerd://relay-2-1"`, `"state":{"waiting":{"reason":"ErrImagePull"}}`, 1)},
			[]string{"voip-ns1/relay-2: relay-2/relay has no container ID yet: ErrImagePull", "relay-2/relay runs image"}},
		{"another image", "localhost/dra-voip/voip-relay@" + cfgRelay, cfgKam, []string{kam, relay1}, []string{"relay-1/install runs image", "relay-1/relay runs image", "no Pod of relay relay-2"}},
		{"Kamailio of another build", relay, cfgOld, []string{kam, relay1}, []string{"kamailio/kamailio runs config digest", "no Pod of relay relay-2"}},
		{"M19, RTPengine 26.3 is " + cfgRelay, relay, cfgKam, []string{kam, relay1, relay2}, nil},
		{"M19, RTPengine 26.3 is " + cfgOld, relay, cfgKam, []string{kam, relay1, relay2}, []string{"relay-1/relay has config digest", "relay-2/relay has config digest"}},
	} {
		f := newLabFake(t)
		f.answer = func(where string, argv []string) (string, error, bool) {
			switch cmd := strings.Join(argv, " "); {
			case strings.HasSuffix(cmd, "get pods -A -o json"):
				return `{"items":[` + strings.Join(tc.pods, ",") + `]}`, nil, true
			case strings.HasPrefix(cmd, "sudo -n crictl inspect -o json "):
				id := argv[len(argv)-1]
				if id == "" {
					return "", errors.New("crictl: empty container ID"), true
				}
				name, _, _ := strings.Cut(id, "-")
				if want := map[string]string{"kamailio": "cp", "relay": "worker-a"}[name]; where != want {
					t.Errorf("%s: %s inspected on %s, want its node %s", tc.name, id, where, want)
				}
				uid := map[string]string{"kamailio": "k1", "relay": "r1"}[name]
				if strings.HasPrefix(id, "relay-2") {
					uid = "r2"
				}
				c := map[string]string{"kamailio-0": "kamailio", "kamailio-1": "executor", "relay-1-0": "install", "relay-1-1": "relay",
					"relay-2-0": "install", "relay-2-1": "relay", "relay-a-0": "install", "relay-a-1": "relay"}[id]
				img := map[bool]string{true: tc.kam, false: cfgRelay}[id == "kamailio-0"]
				return criJSON(id, uid, c, img), nil, true
			case strings.HasPrefix(cmd, "sudo -n crictl inspecti -o json "+tc.kam):
				return `{"status":{"id":"` + tc.kam + `","repoDigests":["` + kamIndex + `"]}}`, nil, true
			case strings.HasPrefix(cmd, "sudo -n crictl inspecti -o json "+cfgRelay):
				return `{"status":{"id":"` + cfgRelay + `","repoDigests":["` + tc.repo + `","` + exec + `"]}}`, nil, true
			}
			return "", nil, false
		}
		d := testDeps(t, f)
		d.G2, d.G2Images = true, []string{relay, exec}
		d.Topology.Relays[0].PodUID, d.Topology.Relays[1].PodUID = "r1", "r2"
		d.Build.Images = []lab.ImageRef{{Name: "kamailio", Ref: kamailiocfg.Image, ConfigDigest: cfgKam}}
		rc := RunContext{RunID: testRunID, Dir: t.TempDir()}
		if want, ok := strings.CutPrefix(tc.name, "M19, RTPengine 26.3 is "); ok {
			d.Build.Images = append(d.Build.Images, lab.ImageRef{Ref: g0a.RTPengine263Image, ConfigDigest: want})
			rc.Item = &Item{Item: baseline.Item{CaseID: "M19"}}
		}
		var chart []string
		for _, p := range (labOps{d}).checkImages(t.Context(), rc, m01) {
			if !strings.HasPrefix(p, "ua-") {
				chart = append(chart, p)
			}
		}
		if len(chart) != len(tc.want) || slices.ContainsFunc(tc.want, func(w string) bool {
			return !slices.ContainsFunc(chart, func(p string) bool { return strings.Contains(p, w) })
		}) {
			t.Errorf("%s: problems %q, want %q", tc.name, chart, tc.want)
		}
	}
}

// Of two relays on one worker, the one without a Pod is reported.
func TestRunPodsOneWorker(t *testing.T) {
	f := newLabFake(t)
	f.answer = func(_ string, argv []string) (string, error, bool) {
		return `{"items":[{"metadata":{"name":"relay-1","namespace":"voip-ns1","uid":"r1"},"spec":{"nodeName":"worker-a"}}]}`, nil, strings.HasSuffix(strings.Join(argv, " "), "get pods -A -o json")
	}
	d := testDeps(t, f)
	d.G2 = true
	d.Topology.Relays = []topology.Relay{{Host: topology.Host{Name: "relay-1"}, PodUID: "r1"}, {Host: topology.Host{Name: "relay-1-set-1101"}, PodUID: "r3"}}
	pods, bad := labOps{d}.runPods(t.Context())
	if len(pods) != 1 || !slices.Equal(bad, []string{"no Pod of relay relay-1-set-1101"}) {
		t.Errorf("runPods() = %d Pods, problems %q; want relay-1's Pod and no Pod of relay-1-set-1101", len(pods), bad)
	}
}

// Of the Pods that are no relay's, only the chart's Kamailio is the run's.
func TestRunPodsKamailio(t *testing.T) {
	f := newLabFake(t)
	f.answer = func(_ string, argv []string) (string, error, bool) {
		return `{"items":[{"metadata":{"name":"kam-1","namespace":"kamailio","labels":{"app.kubernetes.io/name":"kamailio"}},"spec":{"nodeName":"cp"}},
			{"metadata":{"name":"job","namespace":"kamailio","labels":{"app.kubernetes.io/name":"job"}},"spec":{"nodeName":"cp"}},
			{"metadata":{"name":"kam-2","namespace":"other","labels":{"app.kubernetes.io/name":"kamailio"}},"spec":{"nodeName":"cp"}}]}`, nil, strings.HasSuffix(strings.Join(argv, " "), "get pods -A -o json")
	}
	d := testDeps(t, f)
	d.G2, d.Topology.Relays = true, nil
	if pods, bad := (labOps{d}).runPods(t.Context()); len(pods) != 1 || pods[0].vm != "cp" || !strings.Contains(string(pods[0].json), "kam-1") || len(bad) > 0 {
		t.Errorf("runPods() = %+v, problems %q; want kam-1 alone", pods, bad)
	}
}

// A Pod of Node worker-a runs on worker-c once that has replaced worker-a,
// and one of a Node that no VM is is reported.
func TestRunPodsWorkerC(t *testing.T) {
	f := newLabFake(t)
	f.answer = func(_ string, argv []string) (string, error, bool) {
		return `{"items":[{"metadata":{"name":"relay-2","namespace":"voip-ns1","uid":"r2"},"spec":{"nodeName":"worker-a"}},
			{"metadata":{"name":"relay-3","namespace":"voip-ns1","uid":"r3"},"spec":{"nodeName":"worker-x"}}]}`, nil, strings.HasSuffix(strings.Join(argv, " "), "get pods -A -o json")
	}
	d := testDeps(t, f)
	d.G2, d.Lab = true, d.Lab.WithWorkerC()
	d.Topology.Relays = []topology.Relay{{Host: topology.Host{Name: "relay-1"}, PodUID: "r2"}, {Host: topology.Host{Name: "relay-2"}, PodUID: "r3"}}
	pods, bad := labOps{d}.runPods(t.Context())
	if len(pods) != 1 || pods[0].vm != "worker-c" || !slices.Equal(bad, []string{`voip-ns1/relay-3: no lab VM is Node "worker-x"`}) {
		t.Errorf("runPods() = %+v, problems %q; want relay-2's Pod on worker-c and no VM for relay-3", pods, bad)
	}
}

// On the G2 path an item's run keeps the topology with the relay of the
// call's offer, whatever set the run gave the caller.
func TestLabOpsChooseRelay(t *testing.T) {
	pcap, err := os.ReadFile(filepath.Join(recordedM01, "capture", "bridge.pcap"))
	if err != nil {
		t.Fatal(err)
	}
	for _, g2 := range []bool{false, true} {
		d := Deps{Topology: topology.G0b(), G2: g2}
		d.Topology.Sets = maps.Clone(d.Topology.Sets)
		d.Topology.Sets["ua-a"] = d.Topology.Sets["ua-c"]
		rc := RunContext{Dir: t.TempDir()}
		writeFile(t, filepath.Join(rc.Dir, "capture", "bridge.pcap"), string(pcap))
		err := labOps{d}.chooseRelay(rc, m01)
		got, ok, rerr := runTopology(rc.Dir)
		if err != nil || rerr != nil || ok != g2 || g2 && got.Sets["ua-a"] != topology.G0b().Sets["ua-a"] {
			t.Errorf("G2 %v: %v, %v; topology kept %v, caller's set %d", g2, err, rerr, ok, got.Sets["ua-a"])
		}
	}
	rc := RunContext{Dir: t.TempDir()}
	if err := (labOps{Deps{Topology: topology.G0b(), G2: true}}).chooseRelay(rc, m01); err == nil {
		t.Error("chooseRelay() without a capture: no error")
	}
}
