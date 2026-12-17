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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/labctl"
)

// newBuild makes build d.Build.BuildID the state directory's current one,
// or only its pending one, with the fake's lab table.
func newBuild(t *testing.T, d Deps, publish bool) {
	newBuildWithTable(t, d, publish, fakeLabListing)
}

// newBuildWithTable is newBuild with a lab table that lists as listing
// when loaded.
func newBuildWithTable(t *testing.T, d Deps, publish bool, listing string) {
	a, err := labctl.NewAttempt(d.StateDir, d.Build.BuildID, labctl.HostRaw{Phase: "before:prereq",
		EtcBaseline: []byte(`{"appArmor":{},"qemu":{}}`)})
	if err == nil {
		r := labctl.Resource{Kind: labctl.KindTable, Name: "bridge dravoip_lab"}
		err = a.Intent(r)
		r.Detail = map[string]string{"sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(listing)))}
		err = errors.Join(err, a.Created(r), os.WriteFile(filepath.Join(d.StateDir, "builds", d.Build.BuildID, "table.nft"),
			[]byte(lab.LabTable(lab.TableConfig{ProbeTap: "lm-ua-1"})), 0o600))
	}
	if err != nil {
		t.Fatal(err)
	}
	if publish {
		if err := a.Publish(); err != nil {
			t.Fatal(err)
		}
	}
}

// progress writes a snapshot.json or revert.json of the build.
func progress(t *testing.T, d Deps, op, state string, started time.Time) {
	p := labctl.SnapshotProgress{Schema: 1, BuildID: d.Build.BuildID, Name: "dravoip-base", Op: op,
		Generation: d.Build.BuildID + "/1", State: state, Started: started, Updated: started.Add(time.Minute)}
	for _, vm := range []string{"ua-2", "ua-1", "worker-b", "worker-a", "cp"} {
		p.VMs = append(p.VMs, labctl.VMStep{VM: vm, Step: "done"})
	}
	name := map[string]string{labctl.OpCreate: "snapshot.json", labctl.OpRevert: "revert.json"}[op]
	writeJSONFile(t, filepath.Join(d.StateDir, "builds", d.Build.BuildID, name), p)
}

func TestPreCheckPass(t *testing.T) {
	f := newLabFake(t)
	d := testDeps(t, f)
	newBuild(t, d, true)
	why, err := PreCheck(context.Background(), d, RunContext{})
	if err != nil || len(why) > 0 {
		t.Fatalf("a clean lab: %q, %v", why, err)
	}
	if !slices.Equal(PreCheckRan(why), PreCheckGates) {
		t.Errorf("ran %q", PreCheckRan(why))
	}
}

func TestGateStateFiles(t *testing.T) {
	for _, tc := range []struct {
		want  string
		setup func(t *testing.T, d Deps)
	}{
		{"precondition/lab-build: no current lab build; build lab-20261207T100000Z-a1b2 is pending",
			func(t *testing.T, d Deps) { newBuild(t, d, false) }},
		{"precondition/lab-build: no current lab build", func(*testing.T, Deps) {}},
		{"precondition/needs-revert: run 20261207T110000Z-c3d4 left the lab", func(t *testing.T, d Deps) {
			newBuild(t, d, true)
			n := labctl.NeedsRevert{Schema: 1, RunID: "20261207T110000Z-c3d4", Reason: "run-in-progress", At: time.Now()}
			if err := labctl.MarkNeedsRevert(d.StateDir, d.Build.BuildID, n); err != nil {
				t.Fatal(err)
			}
		}},
		{"precondition/needs-revert: ", func(t *testing.T, d Deps) {
			newBuild(t, d, true)
			if err := os.WriteFile(filepath.Join(d.StateDir, "builds", d.Build.BuildID, "needs-revert"), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"precondition/lab-snapshot-state: a snapshot or revert", func(t *testing.T, d Deps) {
			newBuild(t, d, true)
			progress(t, d, labctl.OpCreate, labctl.ProgressInProgress, time.Now())
		}},
		{"precondition/lab-snapshot-state: a snapshot or revert", func(t *testing.T, d Deps) {
			newBuild(t, d, true)
			progress(t, d, labctl.OpCreate, labctl.ProgressComplete, time.Now())
			progress(t, d, labctl.OpRevert, labctl.ProgressInProgress, time.Now())
		}},
	} {
		t.Run(tc.want, func(t *testing.T) {
			f := newLabFake(t)
			d := testDeps(t, f)
			tc.setup(t, d)
			why, err := PreCheck(context.Background(), d, RunContext{})
			if err != nil || len(why) != 1 || !strings.HasPrefix(why[0], tc.want) {
				t.Fatalf("reasons %q, %v; want one starting %q", why, err, tc.want)
			}
			ran := PreCheckRan(why)
			if ran[len(ran)-1] != gateOf(why[0]) {
				t.Errorf("ran %q", ran)
			}
			if len(f.calls) > 0 {
				t.Errorf("a gate on local files reached the lab: %q", f.calls)
			}
		})
	}
}

func TestPreCheckLeftovers(t *testing.T) {
	f := newLabFake(t)
	f.answer = func(where string, argv []string) (string, error, bool) {
		switch cmd := strings.Join(argv, " "); {
		case strings.Contains(cmd, "get pods -n dravoip-g0b"):
			return "pod/relay-1\n", nil, true
		case strings.HasPrefix(cmd, "sudo -n ls -1A -- /etc/kubernetes/manifests"):
			return "kamailio.json\nkube-apiserver.yaml\n", nil, true
		case where == "ua-2" && strings.HasPrefix(cmd, "sudo -n podman ps"):
			return "dravoip-g0b-ua-b\nother\n", nil, true
		case where == "worker-a" && strings.HasPrefix(cmd, "systemctl list-units"):
			return "dravoip-mon-20261207T110000Z-c3d4-steal.service loaded active running /bin/sh -c dravoip-mon-x\n", nil, true
		case where == "worker-a" && cmd == "ls -1A -- "+RunsDir:
			return "20261207T110000Z-c3d4\n20261207T110000Z-c3d4-tools.partial-0a1b\n", nil, true
		}
		return "", nil, false
	}
	d := testDeps(t, f)
	newBuild(t, d, true)
	why, err := PreCheck(context.Background(), d, RunContext{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"precondition/clean-start: cp: pod/relay-1 is left; delete it with kubectl delete -n dravoip-g0b pod/relay-1",
		"precondition/clean-start: cp: /etc/kubernetes/manifests/kamailio.json is left; remove it with sudo rm /etc/kubernetes/manifests/kamailio.json",
		"precondition/clean-start: worker-a: unit dravoip-mon-20261207T110000Z-c3d4-steal.service is left; remove it with sudo systemctl stop dravoip-mon-20261207T110000Z-c3d4-steal.service; sudo systemctl reset-failed dravoip-mon-20261207T110000Z-c3d4-steal.service",
		"precondition/clean-start: worker-a: /var/lib/dravoip/runs/20261207T110000Z-c3d4-tools.partial-0a1b is left; remove it with rm -rf /var/lib/dravoip/runs/20261207T110000Z-c3d4-tools.partial-0a1b",
		"precondition/clean-start: ua-2: container dravoip-g0b-ua-b is left; remove it with sudo podman rm -f dravoip-g0b-ua-b",
	}
	if !slices.Equal(why, want) {
		t.Errorf("reasons\n%q\nwant\n%q", why, want)
	}
	if c := f.called("systemctl stop"); len(c) > 0 {
		t.Errorf("PreCheck stopped units itself: %q", c)
	}
}

func writeJSONFile(t *testing.T, path string, v any) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPreCheckBuildRecordOfCurrent(t *testing.T) {
	d := testDeps(t, newLabFake(t))
	newBuild(t, d, true)
	d.Build.BuildID = "lab-20261207T090000Z-0000"
	why, err := PreCheck(context.Background(), d, RunContext{})
	if err != nil || len(why) != 1 || !strings.HasPrefix(why[0], "precondition/lab-build: current is build lab-20261207T100000Z-a1b2") {
		t.Errorf("a record of another build: %q, %v", why, err)
	}
}

func TestPreCheckRanIsACopy(t *testing.T) {
	_ = append(PreCheckRan(nil), "x")
	_ = append(PreCheckRan([]string{"precondition/needs-revert: x"}), "x")
	if lab.GateNames[4] != "monitor-ready" || lab.GateNames[2] != "lab-snapshot-state" {
		t.Errorf("lab.GateNames changed: %q", lab.GateNames)
	}
}

// A G2 run starts on the mark of the run that installed the chart, only
// that one, and leaves it.
func TestPreCheckG2Mark(t *testing.T) {
	for _, tc := range []struct {
		g2Mark string
		ok     bool
	}{{"g2path-7", true}, {"g2path-8", false}, {"", false}} {
		f := newLabFake(t)
		d := testDeps(t, f)
		d.G2, d.G2Mark = true, tc.g2Mark
		newBuild(t, d, true)
		n := labctl.NeedsRevert{Schema: 1, RunID: "g2path-7", Reason: "g2path.sh installs the chart", At: time.Now()}
		if err := labctl.MarkNeedsRevert(d.StateDir, d.Build.BuildID, n); err != nil {
			t.Fatal(err)
		}
		why, err := PreCheck(context.Background(), d, RunContext{})
		if err != nil || (len(why) == 0) != tc.ok {
			t.Errorf("G2Mark %q: reasons %q, %v; want ok %v", tc.g2Mark, why, err, tc.ok)
		}
		if !tc.ok {
			continue
		}
		// Without the mark of the run that installed the chart, the lab is not that run's.
		if err := labctl.ClearNeedsRevert(d.StateDir, d.Build.BuildID, "g2path-7"); err != nil {
			t.Fatal(err)
		}
		if why, err := PreCheck(context.Background(), d, RunContext{}); err != nil || len(why) != 1 || !strings.Contains(why[0], "no mark of run g2path-7") {
			t.Errorf("G2Mark %q without the mark: reasons %q, %v; want the mark missing", tc.g2Mark, why, err)
		}
		if err := labctl.MarkNeedsRevert(d.StateDir, d.Build.BuildID, n); err != nil {
			t.Fatal(err)
		}
		o := labOps{d}
		if err := errors.Join(o.markNeedsRevert(testRunID), o.clearNeedsRevert(testRunID)); err != nil {
			t.Fatal(err)
		}
		if got, err := labctl.ReadNeedsRevert(d.StateDir, d.Build.BuildID); err != nil || got == nil || got.RunID != "g2path-7" {
			t.Errorf("G2Mark %q: mark after the run %+v, %v; want g2path-7's", tc.g2Mark, got, err)
		}
	}
}
