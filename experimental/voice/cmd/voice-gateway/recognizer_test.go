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
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/proc/proctest"
)

// script writes a shell script and returns its path.
func script(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "program")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRecognizer(t *testing.T) {
	t.Setenv("VOICE_TEST_SECRET", "x")
	for _, tc := range []struct {
		name, script string
		want, ok     bool
	}{
		{"hello", "echo hello", true, true},
		{"reject", "echo reject", false, true},
		{"input", `[ "$(od -An -tx1 | tr -d ' \n')" = 0100feff0001 ] && echo hello`, true, true},
		{"no environment", `[ -z "$VOICE_TEST_SECRET" ] && [ -n "$PATH" ] && echo hello`, true, true},
		{"other output", "echo hallo", false, false},
		{"longer output", "echo hello; echo hello", false, false},
		{"endless output", "while echo hello; do :; done", false, false},
		{"no output", "true", false, false},
		{"failure", "echo hello; exit 1", false, false},
		{"child that keeps the output open", "sleep 20 2>/dev/null & echo hello", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			got, err := recognizer(script(t, tc.script))(ctx, []int16{1, -2, 256})
			if got != tc.want || (err == nil) != tc.ok {
				t.Errorf("recognizer() = %t, %v, want %t and success %t", got, err, tc.want, tc.ok)
			}
			if ctx.Err() != nil {
				t.Error("only the end of ctx stopped the program")
			}
		})
	}
}

// TestRecognizerStops ends ctx while a child of the program runs.
func TestRecognizerStops(t *testing.T) {
	path := script(t, `sleep 60 & echo $! >"$0.pid"; wait`)
	if err := syscall.Mkfifo(path+".pid", 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := recognizer(path)(ctx, nil); done <- err }()
	b, err := os.ReadFile(path + ".pid")
	if err != nil {
		t.Fatal(err)
	}
	child, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; err == nil {
		t.Error("recognizer() succeeded, want an error")
	}
	for end := time.Now().Add(10 * time.Second); !proctest.Exited(child); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("child %d of the program still runs", child)
		}
	}
}

// TestRecognizerEndsAtDeadline has the program end at about the same time as
// ctx, so that some of them are gone when they are to be killed.
func TestRecognizerEndsAtDeadline(t *testing.T) {
	recognize := recognizer(script(t, "echo hello"))
	begin := time.Now()
	if _, err := recognize(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	usual := time.Since(begin)
	for i := range 400 {
		ctx, cancel := context.WithTimeout(t.Context(), usual*time.Duration(i)/200)
		_, err := recognize(ctx, nil)
		cancel()
		if errors.Is(err, syscall.ESRCH) {
			t.Fatalf("run %d: %v, want the answer of a program that ended", i, err)
		}
	}
}
