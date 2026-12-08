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
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// monitorLab is a lab every monitor of a run works on: VM files, virsh
// event on each clock VM and journals. fail, when set, answers first.
func monitorLab(t *testing.T, fail func(string, []string) (string, error, bool)) (Deps, map[string]*virshFake) {
	useHost(t, hostFiles())
	f := newLabFake(t)
	f.fs = newFSVMs(t)
	virsh := map[string]*virshFake{}
	journal := journalFake(entry(cursor, "b1", "_BOOT_ID", "b1"), "", "", "")
	f.answer = func(where string, argv []string) (string, error, bool) {
		if fail != nil {
			if out, err, ok := fail(where, argv); ok {
				return out, err, ok
			}
		}
		if i := slices.Index(argv, "metadata"); i >= 0 {
			return virsh[argv[i+1]].answer(where, argv)
		}
		return journal(where, argv)
	}
	d := testDeps(t, f)
	d.Start = func(ctx context.Context, argv []string, stdout, stderr io.Writer) (lab.Proc, error) {
		v := &virshFake{}
		virsh[argv[slices.Index(argv, "--domain")+1]] = v
		return v.start(ctx, argv, stdout, stderr)
	}
	return d, virsh
}

func TestMonitorsStartStop(t *testing.T) {
	d, _ := monitorLab(t, nil)
	rc := monRun(t)
	m, err := StartMonitors(context.Background(), d, rc)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := m.Stop(context.Background())
	if err != nil || len(recs) != 6+2+7+18 {
		t.Fatalf("%d records, %v", len(recs), err)
	}
	for _, r := range recs {
		if r.End != EndStopped || !r.Ready {
			t.Errorf("record %+v", r)
		}
	}
	b, err := os.ReadFile(filepath.Join(rc.Dir, "lab/domain-events.txt"))
	if err != nil || !strings.Contains(string(b), "'dravoip-lab-ua-1'") || !strings.Contains(string(b), "'dravoip-lab-ua-2'") {
		t.Errorf("domain-events.txt %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(rc.Dir, "lab/monitors.json")); err != nil {
		t.Error(err)
	}
	if again, _ := m.Stop(context.Background()); len(again) != len(recs) {
		t.Error("a second Stop gave other records")
	}
	if n := m.ClockEvents(); n["ua-1"] != 0 || len(n) != 2 || len(m.BootChanged()) != 0 {
		t.Errorf("clock events %v, boots %v", n, m.BootChanged())
	}
}

func TestMonitorsStopAborted(t *testing.T) {
	// A second signal while the monitors stop: their commands get a
	// canceled context, not two more minutes.
	d, _ := monitorLab(t, nil)
	var mu sync.Mutex
	var errs []error
	exec := d.Exec
	d.Exec = func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		if strings.Contains(argv[len(argv)-1], "'systemctl' 'stop'") {
			mu.Lock()
			errs = append(errs, ctx.Err())
			mu.Unlock()
		}
		return exec(ctx, argv, stdin)
	}
	m, err := StartMonitors(context.Background(), d, monRun(t))
	if err != nil {
		t.Fatal(err)
	}
	abort := make(chan struct{})
	close(abort)
	ctx, cancel := stopContext(WithAbort(context.Background(), abort))
	defer cancel()
	_, _ = m.Stop(ctx)
	mu.Lock()
	defer mu.Unlock()
	if len(errs) == 0 || slices.ContainsFunc(errs, func(err error) bool { return !errors.Is(err, context.Canceled) }) {
		t.Errorf("context errors of systemctl stop: %v, want context.Canceled", errs)
	}
}

func TestMonitorsThirdFails(t *testing.T) {
	var d Deps
	d, _ = monitorLab(t, func(where string, argv []string) (string, error, bool) {
		return "", errors.New("systemd-run failed"), where == "worker-a" && slices.Contains(argv, "systemd-run")
	})
	rc := monRun(t)
	m, err := StartMonitors(context.Background(), d, rc)
	if err == nil || !strings.HasPrefix(err.Error(), "observation-requirement/monitor-ready: ") {
		t.Fatalf("error %v", err)
	}
	recs, _ := m.Stop(context.Background())
	if len(recs) != 3 || recs[0].End != EndStopped || recs[1].End != EndStopped || recs[2].End != EndFailedToStart {
		t.Errorf("records %+v", recs)
	}
}
