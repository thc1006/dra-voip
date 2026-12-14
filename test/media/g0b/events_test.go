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
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// virshFake is virsh event on ua-1 and the commands that mark it: it
// misses the first miss marks and prints events before the end mark.
type virshFake struct {
	mu          sync.Mutex
	argv        []string
	out         io.Writer
	miss, marks int
	lines       int
	events      []string
	noTrailer   bool
	dupStart    bool // each start mark shows twice
	done        chan struct{}
	stopped     bool
}

const evTime = "2026-12-07 12:00:01.000+0000: "

func (v *virshFake) start(_ context.Context, argv []string, stdout, _ io.Writer) (lab.Proc, error) {
	v.argv, v.out, v.done = argv, stdout, make(chan struct{})
	return v, nil
}

func (v *virshFake) Interrupt() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.stopped && !v.noTrailer {
		_, _ = fmt.Fprintf(v.out, "event loop interrupted\nevents received: %d\n", v.lines)
	}
	if !v.stopped {
		v.stopped = true
		close(v.done)
	}
	return nil
}

func (v *virshFake) Wait() (int, error) { <-v.done; return 0, nil }

func (v *virshFake) answer(_ string, argv []string) (string, error, bool) {
	if !slices.Contains(argv, "metadata") {
		return "", nil, false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.marks++; v.marks <= v.miss || v.stopped {
		return "", nil, true
	}
	uri := argv[slices.Index(argv, "--uri")+1]
	if strings.HasSuffix(uri, "/end") {
		for _, e := range v.events {
			_, _ = fmt.Fprintf(v.out, "%sevent %s\n", evTime, e)
			v.lines++
		}
	}
	for range 1 + btoi(v.dupStart && !strings.HasSuffix(uri, "/end")) {
		_, _ = fmt.Fprintf(v.out, "%sevent 'metadata-change' for domain '%s': type element, uri %s\n", evTime, argv[slices.Index(argv, "metadata")+1], uri)
		v.lines++
	}
	return "", nil, true
}

func watchEvents(t *testing.T, v *virshFake, early bool) (*eventWatch, MonitorRecord, error) {
	f := newLabFake(t)
	f.answer = v.answer
	d := testDeps(t, f)
	d.Start = v.start
	w := newEventWatch(d, monRun(t), "ua-1")
	err := w.start(context.Background())
	if early && err == nil {
		v.mu.Lock()
		v.stopped = true
		close(v.done)
		v.mu.Unlock()
		<-w.exited
	}
	return w, w.stop(context.Background())[0], err
}

func TestDomainEventOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		v      *virshFake
		early  bool
		end    string
		events int
	}{
		// Three marks missed, the fourth shown, then the end mark.
		{"subscribed late", &virshFake{miss: 3}, false, EndStopped, 0},
		{"a quiet run", &virshFake{}, false, EndStopped, 0},
		{"a pause and resume", &virshFake{events: []string{
			"'lifecycle' for domain 'dravoip-lab-ua-1': Suspended Paused",
			"'lifecycle' for domain 'dravoip-lab-ua-1': Resumed Unpaused"}}, false, EndStopped, 2},
		{"never subscribed", &virshFake{miss: 100}, false, EndFailedToStart, 0},
		{"virsh exited by itself", &virshFake{}, true, EndExitedEarly, 0},
		{"no closing lines", &virshFake{noTrailer: true}, false, EndLost, 0},
		{"more marks than sent", &virshFake{dupStart: true}, false, EndLost, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, r, err := watchEvents(t, tc.v, tc.early)
			if r.End != tc.end || (err != nil) != (tc.end == EndFailedToStart) || w.clockEvents() != tc.events {
				t.Errorf("record %+v, %v, %d clock events", r, err, w.clockEvents())
			}
			want := []string{"env", "LC_ALL=C", "virsh", "-c", "qemu:///system", "event", "--domain", "dravoip-lab-ua-1", "--all", "--loop", "--timestamp"}
			if !slices.Equal(tc.v.argv, want) || tc.v.miss == 3 && (w.sent != 5 || r.Samples != 2) {
				t.Errorf("argv %q, sent %d, samples %d", tc.v.argv, w.sent, r.Samples)
			}
			if tc.end == EndFailedToStart && (!tc.v.stopped || w.sent != markTries) {
				t.Errorf("sent %d marks; virsh stopped %v", w.sent, tc.v.stopped)
			}
		})
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func TestWatchDomains(t *testing.T) {
	v := &virshFake{miss: 1, events: []string{"'lifecycle' for domain 'dravoip-lab-worker-a': Stopped Destroyed"}}
	f := newLabFake(t)
	f.answer = v.answer
	d := testDeps(t, f)
	d.Start = v.start
	dir := t.TempDir()
	w, err := WatchDomains(context.Background(), d, "r1", dir, "cp")
	if err != nil {
		t.Fatal(err)
	}
	l, r := w.Stop(context.Background())
	want := []string{"env", "LC_ALL=C", "virsh", "-c", "qemu:///system", "event", "--all", "--loop", "--timestamp"}
	if !slices.Equal(v.argv, want) || r.End != EndStopped || r.File != "lab/domain-events.txt" {
		t.Errorf("argv %q, record %+v", v.argv, r)
	}
	if len(l.Events) != 1 || l.Events[0].Domain != "dravoip-lab-worker-a" || l.Covered() != nil {
		t.Errorf("events %+v, covered %v", l.Events, l.Covered())
	}
	b, err := os.ReadFile(filepath.Join(dir, "lab", "domain-events.txt"))
	if err != nil || !strings.Contains(string(b), "for domain 'dravoip-lab-cp': type element, uri "+MonitorURI+"/end") {
		t.Errorf("record without the witness's end mark: %q, %v", b, err)
	}
}
