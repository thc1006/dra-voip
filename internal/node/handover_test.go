//go:build linux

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

package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// testHandover returns the Handover of a Pod whose requests go to socket.
func testHandover(t *testing.T, pod, socket string) Handover {
	return Handover{PodUID: pod, Dir: t.TempDir(), Socket: socket}
}

// handoverSocket returns a path short enough for a unix socket.
func handoverSocket(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "dv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return filepath.Join(d, "handover")
}

func opened(t *testing.T, c Handover) *handover {
	t.Helper()
	h, err := openHandover(c)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// A holder yields to a Pod once, also after its own restart, and never to
// itself or to a request without a Pod.
func TestHandoverAnswers(t *testing.T) {
	socket := handoverSocket(t)
	c := testHandover(t, "old", socket)
	for _, step := range []struct{ pod, want string }{
		{"", ""}, {"old", "refused"}, {"new", "yield"}, {"new", "refused"}, {"newer", "yield"}, {"new", "refused"},
	} {
		h := opened(t, c)
		ctx, cancel := context.WithCancel(t.Context())
		var yielded string
		done := make(chan error, 1)
		go func() { done <- h.serve(ctx, func(pod string) { yielded = pod }) }()
		asker := &handover{Handover: Handover{PodUID: step.pod, Socket: socket}}
		// Only root may ask.
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
			fi, err := os.Stat(socket)
			if err == nil && fi.Mode().Perm() == 0o600 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("socket %v, %v after 10 s, want mode 0600", fi, err)
			}
		}
		got := asker.ask()
		if got != "yield" {
			cancel()
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		cancel()
		if got != step.want || (yielded == step.pod) != (step.want == "yield") && step.pod != "" {
			t.Errorf("request of %q: answer %q, yielded to %q; want %q", step.pod, got, yielded, step.want)
		}
		if _, err := os.Stat(socket); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("after serve: socket %v, want none", err)
		}
	}
}
