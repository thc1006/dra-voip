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
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestUsage(t *testing.T) {
	script := filepath.Join(t.TempDir(), "script.json")
	if err := os.WriteFile(script, []byte(`[{"id": "end", "action": "bye"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	// with is a good command line with flag k set to v.
	with := func(k, v string) []string {
		args := []string{"-ua", "ua-a", "-addr", "127.0.0.1:0", "-proxy", "127.0.0.1:5060", "-tone", "0", "-out", t.TempDir(), "-rtp", "0", "-script", script}
		args[slices.Index(args, k)+1] = v
		return args
	}
	for _, args := range [][]string{nil, with("-ua", ""), with("-out", ""), with("-addr", "nohost"), with("-proxy", "nohost"),
		with("-tone", "4"), with("-tone", "-1"), with("-rtp", "65536"), with("-script", "/nonexistent"), append(with("-ua", "ua-a"), "extra")} {
		if code := run(t.Context(), args, &strings.Builder{}); code != 2 {
			t.Errorf("sipua %q: exit status %d, want 2", args, code)
		}
	}
}

func TestExitStatus(t *testing.T) {
	// args is a command line for a UA on loopback ports the system picks.
	args := func(out string, more ...string) []string {
		return append([]string{"-ua", "ua-a", "-addr", "127.0.0.1:0", "-proxy", "127.0.0.1:5060", "-tone", "0", "-out", out, "-rtp", "0"}, more...)
	}
	// A BYE with no call to end fails its step.
	script := filepath.Join(t.TempDir(), "script.json")
	if err := os.WriteFile(script, []byte(`[{"id": "end", "action": "bye"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	failed, stopped := t.TempDir(), t.TempDir()
	if code := run(t.Context(), args(failed, "-script", script), &strings.Builder{}); code != 1 {
		t.Errorf("sipua with a step not met: exit status %d, want 1", code)
	}
	// A UA without a script waits for a call until it is stopped.
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan int, 1)
	go func() { done <- run(ctx, args(stopped), &strings.Builder{}) }()
	tick, end := time.NewTicker(10*time.Millisecond), time.After(30*time.Second)
	defer tick.Stop()
	for _, err := os.Stat(filepath.Join(stopped, "sip.log")); err != nil; _, err = os.Stat(filepath.Join(stopped, "sip.log")) {
		select {
		case <-tick.C:
		case <-end:
			t.Fatal("no sip.log after 30 s")
		}
	}
	cancel()
	if code := <-done; code != 0 {
		t.Errorf("sipua stopped while it waits: exit status %d, want 0", code)
	}
	for dir, want := range map[string]string{failed: "1\n", stopped: "0\n"} {
		for _, name := range []string{"sip.log", "steps.jsonl", "rtp-out.tsv", "rtp-in.tsv", "recv.wav"} {
			if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
				t.Error(err)
			}
		}
		if b, err := os.ReadFile(filepath.Join(dir, "exit-status")); err != nil || string(b) != want {
			t.Errorf("exit-status %q, %v; want %q", b, err, want)
		}
	}
}
