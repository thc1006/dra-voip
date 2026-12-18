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
	applied := slices.IndexFunc(f.calls, func(c string) bool { return strings.Contains(c, "logs -n dravoip-g0b relay-2") })
	staged := slices.IndexFunc(f.calls, func(c string) bool { return strings.Contains(c, "dravoip-kamailio.json.new") })
	if len(f.called("apply -f -")) != 2 || applied < 0 || staged < applied {
		t.Errorf("relays must be up before Kamailio: %q", f.calls)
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
	_, err := (labOps{d}).call(WithAbort(t.Context(), abort), rc, m01, nil)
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

func TestLabOpsG2Workload(t *testing.T) {
	for _, admission := range []string{"Open", "Closed"} {
		f := newLabFake(t)
		f.answer = func(_ string, argv []string) (string, error, bool) {
			if strings.Contains(strings.Join(argv, " "), "get controlterm kamailio-0 -o jsonpath={.status.admission}") {
				return admission, nil, true
			}
			return "", nil, false
		}
		d := testDeps(t, f)
		d.G2 = true
		err := labOps{d}.startWorkload(t.Context(), RunContext{RunID: testRunID, Dir: t.TempDir()}, m01)
		if (err == nil) != (admission == "Open") || len(f.called("apply")) > 0 {
			t.Errorf("admission %s: startWorkload = %v after %q", admission, err, f.calls)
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
