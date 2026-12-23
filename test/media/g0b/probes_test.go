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

// fakeProc is a started command that exits when interrupted.
type fakeProc struct {
	mu          sync.Mutex
	interrupted int
	waited      bool
	onInterrupt func()
}

func (p *fakeProc) Interrupt() error {
	p.mu.Lock()
	p.interrupted++
	f := p.onInterrupt
	p.mu.Unlock()
	if f != nil {
		f()
	}
	return nil
}

func (p *fakeProc) Wait() (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.waited = true
	return 0, nil
}

// fakeStarter starts fakeProcs; start number fail, from 1, fails.
type fakeStarter struct {
	mu    sync.Mutex
	argvs [][]string
	procs []*fakeProc
	fail  int
}

func (s *fakeStarter) start(_ context.Context, argv []string, _, _ io.Writer) (lab.Proc, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.argvs = append(s.argvs, argv)
	if len(s.argvs) == s.fail {
		return nil, errors.New("cannot start")
	}
	p := &fakeProc{}
	s.procs = append(s.procs, p)
	return p, nil
}

// useProbe makes /bin/probe the probe for the test.
func useProbe(t *testing.T) {
	old := probeBinary
	probeBinary = func() (string, error) { return "/bin/probe", nil }
	t.Cleanup(func() { probeBinary = old })
}

func TestStartProbes(t *testing.T) {
	useProbe(t)
	s := &fakeStarter{}
	d := testDeps(t, newLabFake(t))
	d.Start = s.start
	rc := RunContext{Dir: t.TempDir(), Sets: Sets{Clock: []string{"ua-1"}, Probe: []string{"ua-1", "ua-2"}}}
	p, err := StartProbes(context.Background(), d, rc)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/bin/probe", "10.78.0.21", "9500", "2000", filepath.Join(rc.Dir, "clock/probe-ua-1.txt")}
	if len(s.argvs) != 2 || !slices.Equal(s.argvs[0], want) || s.argvs[1][1] != "10.78.0.22" || !slices.Equal(p.clock, rc.Sets.Clock) {
		t.Errorf("argvs %q, clock %q", s.argvs, p.clock)
	}
	if _, err := os.Stat(filepath.Join(rc.Dir, "clock/probe-ua-2.stderr")); err != nil || p == nil {
		t.Error(err)
	}
	s = &fakeStarter{fail: 2}
	d.Start = s.start
	if _, err := StartProbes(context.Background(), d, rc); err == nil || !strings.Contains(err.Error(), "ua-2") {
		t.Errorf("second probe failed: %v", err)
	}
	if p := s.procs[0]; p.interrupted != 1 || !p.waited {
		t.Errorf("the first probe was not stopped: %+v", p)
	}
}

// probeLines writes a probe record: a probe every 2 ms by the host's
// clock from fromMs for n probes, answered at once by a VM whose clock is
// thetaMs ahead of the host's, with delayMs each way.
func probeLines(fromMs float64, n int, thetaMs, delayMs float64) string {
	var b strings.Builder
	b.WriteString("host hostboot 100 5\n")
	for i := range n {
		t1 := int64((fromMs + 2*float64(i)) * 1e6)
		t2 := t1 + int64((delayMs+thetaMs)*1e6)
		t4 := t1 + int64(2*delayMs*1e6)
		fmt.Fprintf(&b, "%d %d %d %d %d 0 0 vmboot 200 7\n", i, t1, t2, t2, t4)
	}
	return b.String()
}

func TestPreRunReadsWholeLines(t *testing.T) {
	f := filepath.Join(t.TempDir(), "probe.txt")
	rec := probeLines(0, 3, 0, 0)
	if err := os.WriteFile(f, []byte(rec+"3 6000000 60"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := readRecord(f)
	if err != nil || len(r.Probes) != 3 {
		t.Errorf("read %d probes, %v; want 3", len(r.Probes), err)
	}
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if r, err := readRecord(f); err != nil || len(r.Probes) != 0 {
		t.Errorf("an empty record: %+v, %v", r, err)
	}
}
