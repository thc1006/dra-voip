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
	_, _ = fmt.Fprintf(v.out, "%sevent 'metadata-change' for domain 'dravoip-lab-ua-1': type element, uri %s\n", evTime, uri)
	v.lines++
	return "", nil, true
}

func TestDomainEventSubscription(t *testing.T) {
	want := []string{"env", "LC_ALL=C", "virsh", "-c", "qemu:///system", "event", "--domain", "dravoip-lab-ua-1", "--all", "--loop", "--timestamp"}
	for _, tc := range []struct {
		v    *virshFake
		ok   bool
		sent int
	}{
		// Three marks missed, the fourth shown.
		{&virshFake{miss: 3}, true, 4},
		{&virshFake{}, true, 1},
		{&virshFake{miss: 100}, false, markTries},
	} {
		f := newLabFake(t)
		f.answer = tc.v.answer
		d := testDeps(t, f)
		d.Start = tc.v.start
		w := newEventWatch(d, monRun(t), "ua-1")
		err := w.start(context.Background())
		if (err == nil) != tc.ok || w.rec.Ready != tc.ok || w.sent != tc.sent || !slices.Equal(tc.v.argv, want) {
			t.Errorf("miss %d: %v, ready %v, sent %d, argv %q", tc.v.miss, err, w.rec.Ready, w.sent, tc.v.argv)
		}
		if !tc.ok && (!tc.v.stopped || w.rec.End != EndFailedToStart) {
			t.Errorf("a failed subscription left virsh running: %+v", w.rec)
		}
		if err := w.halt(); err != nil {
			t.Error(err)
		}
	}
}
