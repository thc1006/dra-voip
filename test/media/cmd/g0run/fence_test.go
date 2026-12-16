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
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/labctl"
)

// fakeWatch stops with the record it was given, and its end, or stopped.
type fakeWatch struct{ record, end string }

func (w fakeWatch) Stop(context.Context) (g0b.EventLog, g0b.MonitorRecord) {
	l, err := g0b.ParseDomainEvents(strings.NewReader(w.record), "", g0b.MonitorURI)
	if err != nil {
		panic(err)
	}
	end := w.end
	if end == "" {
		end = g0b.EndStopped
	}
	return l, g0b.MonitorRecord{Source: "domain-events", End: end}
}

// fencedRecord is a record of every domain that proves worker-a's fence
// by a destroy at 09:00:10.
func fencedRecord() string {
	at := func(s string) string { return "2026-12-14 09:00:" + s + "+0000: event " }
	mark := func(s, uri string) string {
		return at(s) + "'metadata-change' for domain 'dravoip-lab-cp': type element, uri " + uri + "\n"
	}
	return mark("00.100", g0b.MonitorURI) + at("10.400") + "'lifecycle' for domain 'dravoip-lab-worker-a': Stopped Destroyed\n" +
		mark("59.000", g0b.MonitorURI+"/end") + "event loop interrupted\nevents received: 3\n\n"
}

func TestFenceRun(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	old, oldDestroy := watchDomains, destroy
	t.Cleanup(func() { watchDomains, destroy = old, oldDestroy })
	record := fencedRecord()
	watchDomains = func(_ context.Context, _ g0b.Deps, _, _, witness string) (domainsWatch, error) {
		if witness != "cp" {
			t.Errorf("witness %s", witness)
		}
		return fakeWatch{record: record}, nil
	}
	var destroyed string
	destroy = func(_ context.Context, _ g0b.Deps, vm string) (time.Time, time.Time, error) {
		destroyed = vm
		return time.Date(2026, 12, 14, 9, 0, 10, 0, time.UTC), time.Date(2026, 12, 14, 9, 0, 11, 0, time.UTC), nil
	}
	out := t.TempDir()
	args := []string{"fence", "-vm", "worker-a", "-witness", "cp", "-after", "10ms", "-for", "20ms", "-out", out, "-state", t.TempDir()}
	var stderr bytes.Buffer
	if rc := run(args, io.Discard, &stderr); rc != 0 || destroyed != "worker-a" {
		t.Fatalf("exit %d, destroyed %q: %s", rc, destroyed, stderr.String())
	}
	b, err := os.ReadFile(filepath.Join(out, "fence.json"))
	var rec fenceRecord
	if err == nil {
		err = json.Unmarshal(b, &rec)
	}
	if err != nil || rec.Check != "" || !rec.Stopped.Equal(time.Date(2026, 12, 14, 9, 0, 10, 400e6, time.UTC)) || rec.Fence.Domain != "dravoip-lab-worker-a" {
		t.Errorf("fence.json %s, %v", b, err)
	}

	// A record whose worker stopped before the destroy proves nothing.
	destroy = func(context.Context, g0b.Deps, string) (time.Time, time.Time, error) {
		return time.Date(2026, 12, 14, 9, 0, 20, 0, time.UTC), time.Date(2026, 12, 14, 9, 0, 21, 0, time.UTC), nil
	}
	if rc := run(args, io.Discard, &stderr); rc != 1 || !strings.Contains(stderr.String(), "before the destroy") {
		t.Errorf("exit %d, %s; want 1 and the check's reason", rc, stderr.String())
	}

	// A record that proves the fence, from a watch that was lost.
	destroy = func(context.Context, g0b.Deps, string) (time.Time, time.Time, error) {
		return time.Date(2026, 12, 14, 9, 0, 10, 0, time.UTC), time.Date(2026, 12, 14, 9, 0, 11, 0, time.UTC), nil
	}
	watchDomains = func(context.Context, g0b.Deps, string, string, string) (domainsWatch, error) {
		return fakeWatch{record: record, end: g0b.EndLost}, nil
	}
	stderr.Reset()
	if rc := run(args, io.Discard, &stderr); rc != 1 || !strings.Contains(stderr.String(), "ended lost") {
		t.Errorf("a lost watch: exit %d, %s; want 1 and the watch's end", rc, stderr.String())
	}
}

// fence waits after the destroy until -for has passed since the start.
func TestFenceWaitsFor(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	old, oldDestroy, oldDeps := watchDomains, destroy, labDeps
	t.Cleanup(func() { watchDomains, destroy, labDeps = old, oldDestroy, oldDeps })
	var waits []time.Duration
	labDeps = func(state string) g0b.Deps {
		d := defaultDeps(state)
		d.Now = func() time.Time { return time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC) }
		d.Sleep = func(_ context.Context, dt time.Duration) error {
			waits = append(waits, dt)
			return nil
		}
		return d
	}
	watchDomains = func(context.Context, g0b.Deps, string, string, string) (domainsWatch, error) {
		return fakeWatch{record: fencedRecord()}, nil
	}
	destroy = func(context.Context, g0b.Deps, string) (time.Time, time.Time, error) {
		return time.Date(2026, 12, 14, 9, 0, 10, 0, time.UTC), time.Date(2026, 12, 14, 9, 0, 11, 0, time.UTC), nil
	}
	args := []string{"fence", "-vm", "worker-a", "-witness", "cp", "-after", "10s", "-for", "50s", "-out", t.TempDir(), "-state", t.TempDir()}
	if rc := run(args, io.Discard, io.Discard); rc != 0 || !slices.Equal(waits, []time.Duration{10 * time.Second, 50 * time.Second}) {
		t.Errorf("exit %d, waits %v; want 0 and waits of 10s and 50s", rc, waits)
	}
}

func TestFenceDryRunAndUsage(t *testing.T) {
	var stdout bytes.Buffer
	if rc := run([]string{"fence", "-vm", "worker-a", "-witness", "cp", "-after", "30s", "-for", "5m", "-dry-run"}, &stdout, io.Discard); rc != 0 ||
		!strings.Contains(stdout.String(), "+30s env LC_ALL=C virsh -c qemu:///system destroy dravoip-lab-worker-a\n") {
		t.Errorf("exit %d, dry run printed\n%s", rc, stdout.String())
	}
	for name, args := range map[string][]string{
		"no witness":    {"-vm", "worker-a", "-after", "1s", "-for", "2s", "-dry-run"},
		"same VM":       {"-vm", "cp", "-witness", "cp", "-after", "1s", "-for", "2s", "-dry-run"},
		"after for":     {"-vm", "worker-a", "-witness", "cp", "-after", "2s", "-for", "2s", "-dry-run"},
		"no state":      {"-vm", "worker-a", "-witness", "cp", "-after", "1s", "-for", "2s", "-out", "x"},
		"bad duration":  {"-vm", "worker-a", "-witness", "cp", "-after", "soon", "-for", "2s", "-dry-run"},
		"more argument": {"-vm", "worker-a", "-witness", "cp", "-after", "1s", "-for", "2s", "-dry-run", "x"},
	} {
		var stderr bytes.Buffer
		if rc := run(append([]string{"fence"}, args...), io.Discard, &stderr); rc != 2 || !strings.Contains(stderr.String(), "usage: g0run fence") {
			t.Errorf("%s: exit %d, %s", name, rc, stderr.String())
		}
	}
}

// fence and apiserver take the lab lock, or the one their parent holds
// with -lock-fd, before they touch the lab.
func TestFenceAndAPIServerLock(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	old, oldChange := watchDomains, changeAPIServer
	t.Cleanup(func() { watchDomains, changeAPIServer = old, oldChange })
	var touched []string
	watchDomains = func(context.Context, g0b.Deps, string, string, string) (domainsWatch, error) {
		touched = append(touched, "fence")
		return nil, errors.New("no lab")
	}
	stop := func(context.Context, g0b.Deps, time.Duration) (g0b.APIServerChange, error) {
		touched = append(touched, "apiserver")
		return g0b.APIServerChange{}, nil
	}
	changeAPIServer = map[string]func(context.Context, g0b.Deps, time.Duration) (g0b.APIServerChange, error){"stop": stop, "start": stop}
	lock, err := labctl.Lock("up", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	for _, cmd := range [][]string{
		{"fence", "-vm", "worker-a", "-witness", "cp", "-after", "1s", "-for", "2s", "-out", t.TempDir(), "-state", t.TempDir()},
		{"apiserver", "stop", "-state", t.TempDir()},
	} {
		for _, more := range [][]string{nil, {"-lock-fd", "2"}} {
			var stderr bytes.Buffer
			rc := run(append(slices.Clone(cmd), more...), io.Discard, &stderr)
			want := "the lab is locked"
			if more != nil {
				want = "not the lab lock"
			}
			if rc != 1 || !strings.Contains(stderr.String(), want) || len(touched) > 0 {
				t.Errorf("%s %q: exit %d, %s, touched %q; want 1, %q and nothing touched", cmd[0], more, rc, stderr.String(), touched, want)
			}
		}
	}
}
