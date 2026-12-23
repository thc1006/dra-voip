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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// monRun is a run context whose lab directory exists. It probes ua-2,
// which is no clock VM.
func monRun(t *testing.T) RunContext {
	rc := RunContext{RunID: "20261207T120000Z-a1b2", Dir: t.TempDir(),
		Sets: Sets{Boot: lab.G0b().Names(), Steal: lab.G0b().StealHosts(), Clock: []string{"ua-1"}, Probe: []string{"ua-1", "ua-2"}}}
	if err := os.MkdirAll(filepath.Join(rc.Dir, "lab"), 0o700); err != nil {
		t.Fatal(err)
	}
	return rc
}

func TestHostSampler(t *testing.T) {
	useHost(t, hostFiles())
	d := testDeps(t, newLabFake(t))
	// The sampler sleeps after each sample.
	sleep, slept := d.Sleep, make(chan struct{})
	d.Sleep = func(ctx context.Context, dur time.Duration) error {
		select {
		case slept <- struct{}{}:
		case <-ctx.Done():
		}
		return sleep(ctx, dur)
	}
	rc := monRun(t)
	rc.Sets.Steal = []string{lab.HostRole}
	ws := stealMonitors(d, rc)
	if len(ws) != 1 || ws[0].start(context.Background()) != nil {
		t.Fatalf("%d watches", len(ws))
	}
	// Also when a wait below fails, before the fake's own cleanup.
	t.Cleanup(func() { ws[0].stop(context.Background()) })
	// Ten samples: a sampler that ends by itself after a few must not pass.
	for i, limit := 0, time.After(10*time.Second); i < 10; i++ {
		select {
		case <-slept:
		case <-ws[0].(*hostSampler).done:
			t.Fatalf("the sampler ended by itself after %d sleeps, want it to go on", i)
		case <-limit:
			t.Fatalf("the sampler slept %d times in 10 s, want 10", i)
		}
	}
	r := ws[0].stop(context.Background())[0]
	if r.Source != "steal-time" || r.Host != lab.HostRole || !r.Ready || r.End != EndStopped || r.Samples < 10 ||
		r.LastSample.Before(r.From.Add(-time.Second)) || r.To.Before(r.LastSample) || r.File != "lab/steal-lab-host.txt" {
		t.Errorf("record %+v", r)
	}
	f, err := os.Open(filepath.Join(rc.Dir, r.File))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }() // read only
	if s, err := lab.ParseStealSamples(f); err != nil || len(s) != r.Samples {
		t.Errorf("%d samples, %v; the record has %d", len(s), err, r.Samples)
	}

	// A read that fails is a sample of "error", not an end.
	s := &hostSampler{d: d, file: filepath.Join(rc.Dir, "x.txt"), rec: MonitorRecord{Source: "x"},
		read: func(context.Context) (string, error) { return "", errors.New("no") }}
	if err := s.start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r := s.stop(context.Background())[0]; r.End != EndStopped {
		t.Errorf("%+v", r)
	}
	if b, _ := os.ReadFile(s.file); len(b) == 0 || string(b[len(b)-6:]) != "error\n" {
		t.Errorf("x.txt %q", b)
	}
	bad := &hostSampler{d: d, file: filepath.Join(rc.Dir, "missing", "y.txt"), rec: MonitorRecord{Source: "y"}}
	if err := bad.start(context.Background()); err == nil {
		t.Error("a sampler without its file started")
	}
	if r := bad.stop(context.Background())[0]; r.Ready || r.End != EndFailedToStart {
		t.Errorf("%+v", r)
	}
}

// runWatches starts ws, lets the host sampler take samples and stops them,
// collecting each VM's files.
func runWatches(t *testing.T, d Deps, rc RunContext, ws []watch) []MonitorRecord {
	ctx := context.Background()
	for _, w := range ws {
		if err := w.start(ctx); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(20 * time.Millisecond) //nolint:forbidigo // lets the sampler take samples
	var recs []MonitorRecord
	for _, w := range ws {
		r := w.stop(ctx)
		if u, ok := w.(*vmUnit); ok {
			r = collect(ctx, d, rc, u.vm, r)
		}
		recs = append(recs, r...)
	}
	return recs
}

func TestStealSix(t *testing.T) {
	useHost(t, hostFiles())
	f := newLabFake(t)
	f.fs = newFSVMs(t)
	d := testDeps(t, f)
	rc := monRun(t)
	recs := runWatches(t, d, rc, stealMonitors(d, rc))
	if len(recs) != 6 {
		t.Fatalf("%d records, want 6", len(recs))
	}
	for i, r := range recs {
		if r.Source != "steal-time" || r.Host != rc.Sets.Steal[i] || !r.Ready || r.End != EndStopped ||
			r.Samples < 1 || r.LastSample.IsZero() || r.To.Before(r.From) || r.File != "lab/steal-"+r.Host+".txt" {
			t.Errorf("record %+v", r)
		}
		b, err := os.Open(filepath.Join(rc.Dir, r.File))
		if err != nil {
			t.Fatal(err)
		}
		if s, err := lab.ParseStealSamples(b); err != nil || len(s) != r.Samples {
			t.Errorf("%s: %d samples, %v; record has %d", r.File, len(s), err, r.Samples)
		}
		_ = b.Close()
	}
	if c := f.called("systemd-run --unit dravoip-mon-20261207T120000Z-a1b2-steal --collect --property RuntimeMaxSec=3600"); len(c) != 5 {
		t.Errorf("units started: %q", c)
	}
}

func TestVMUnitEnds(t *testing.T) {
	for _, tc := range []struct {
		end    string
		answer func(string, []string) (string, error, bool)
	}{
		{EndFailedToStart, func(_ string, argv []string) (string, error, bool) {
			return "", &lab.ExitError{Code: 1}, argv[0] == "test"
		}},
		{EndExitedEarly, func(_ string, argv []string) (string, error, bool) {
			return "failed\n", nil, strings.Contains(strings.Join(argv, " "), "is-active")
		}},
		{EndLost, func(_ string, argv []string) (string, error, bool) {
			return "", errors.New("ssh: 255"), strings.Contains(strings.Join(argv, " "), "systemctl stop")
		}},
		{EndLost, func(_ string, argv []string) (string, error, bool) {
			return "active\n", nil, strings.Contains(strings.Join(argv, " "), "is-active")
		}},
	} {
		f := newLabFake(t)
		f.answer = tc.answer
		d := testDeps(t, f)
		u := newVMUnit(d, monRun(t), "ua-1", "steal", stealScript, []string{"steal-time"}, []string{"steal.txt"})
		err := u.start(context.Background())
		if r := u.stop(context.Background()); r[0].End != tc.end || (err != nil) != (tc.end == EndFailedToStart) {
			t.Errorf("want %s: %+v, %v", tc.end, r[0], err)
		}
		// Sent once, stopped and confirmed, ready or not.
		if len(f.called("systemd-run --unit dravoip-mon-20261207T120000Z-a1b2-steal --collect")) != 1 ||
			len(f.called("systemctl stop")) != 1 || len(f.called("is-active")) < 1 {
			t.Errorf("want %s: calls %q", tc.end, f.calls)
		}
	}
}

func TestChronySamples(t *testing.T) {
	useHost(t, hostFiles())
	f := newLabFake(t)
	f.fs = newFSVMs(t)
	d := testDeps(t, f)
	rc := monRun(t)
	recs := runWatches(t, d, rc, chronyMonitors(d, rc))
	var files []string
	for _, r := range recs {
		if r.Source != ChronySource || r.End != EndStopped || r.Samples < 1 {
			t.Errorf("record %+v", r)
		}
		files = append(files, r.File)
	}
	want := []string{"lab/chrony-tracking-lab-host.txt",
		"lab/chrony-tracking-ua-1.txt", "lab/chrony-sources-ua-1.txt", "lab/chrony-sourcestats-ua-1.txt",
		"lab/chrony-tracking-ua-2.txt", "lab/chrony-sources-ua-2.txt", "lab/chrony-sourcestats-ua-2.txt"}
	if strings.Join(files, " ") != strings.Join(want, " ") {
		t.Errorf("files %q", files)
	}
	b, err := os.ReadFile(filepath.Join(rc.Dir, want[0]))
	masked := "<refid>,<source>," + strings.SplitN(testTracking, ",", 3)[2]
	if line, _, _ := strings.Cut(string(b), "\n"); err != nil || !strings.HasSuffix(line, " "+masked) || strings.Contains(string(b), "10.78.0.1") {
		t.Errorf("host tracking %q, %v", b, err)
	}
	if c := f.called("dravoip-mon-20261207T120000Z-a1b2-chrony"); len(c) < 2 {
		t.Errorf("chrony units: %q", c)
	}
}
