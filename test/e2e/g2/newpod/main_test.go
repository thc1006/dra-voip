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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// t0 is when the replacement starts in the runs of these tests.
var t0 = time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// good writes a run with nothing wrong.
func good(t *testing.T) string {
	dir := t.TempDir()
	var times strings.Builder
	for _, m := range []struct {
		name string
		s    int64
	}{{"replace", 0}, {"gone", 1}, {"replaced", 2}, {"closed", 2}, {"closed", 4}, {"open", 5}, {"drain", 60}, {"drained", 960}} {
		fmt.Fprintf(&times, "%s %d\n", m.name, t0.Unix()*1e9+m.s*1e9)
	}
	write(t, dir, "times.txt", times.String())
	write(t, dir, "dialogs-before.txt", answered+"\n")
	write(t, dir, "dialogs-after.txt", "a-new-call\n")
	write(t, dir, "pods.txt", "upgrade: Kamailio Pod old, then new\n")
	write(t, dir, "notes.txt", "a note\n")
	return dir
}

// check judges dir and wants the result, with why in its fails or voids.
func check(t *testing.T, dir, result, why string) {
	t.Helper()
	r := judge(dir)
	got, _, _ := strings.Cut(r.result(), "\n")
	if all := strings.Join(append(r.fails, r.voids...), "\n"); got != result || !strings.Contains(all, why) {
		t.Errorf("got %s %q, want %s with %q", got, all, result, why)
	}
}

func TestGood(t *testing.T) {
	r := judge(good(t))
	want := []string{
		"upgrade: Kamailio Pod old, then new",
		"a note",
		"the ControlTerm said Open 4s after the old Pod was gone",
	}
	if r.result() != "PASS" || !slices.Equal(r.report, want) {
		t.Errorf("got %s %q %q, want PASS %q", r.result(), r.voids, r.report, want)
	}
}

// A file that is missing, empty or cut voids a good run.
func TestIncomplete(t *testing.T) {
	src := good(t)
	for _, f := range []string{
		"times.txt", "pods.txt", "dialogs-before.txt", "dialogs-after.txt",
	} {
		for _, how := range []string{"missing", "empty", "cut"} {
			// No dialog is what a new Pod has.
			if how != "missing" && f == "dialogs-after.txt" {
				continue
			}
			t.Run(f+" "+how, func(t *testing.T) {
				dir := t.TempDir()
				if err := os.CopyFS(dir, os.DirFS(src)); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(dir, f)
				b, err := os.ReadFile(path)
				switch how {
				case "missing":
					err = errors.Join(err, os.Remove(path))
				case "empty":
					err = errors.Join(err, os.Truncate(path, 0))
				case "cut":
					err = errors.Join(err, os.Truncate(path, int64(len(b)-3)))
				}
				if err != nil {
					t.Fatal(err)
				}
				check(t, dir, "void", "")
			})
		}
	}
}

// Each run is good but for one change of a file.
func TestJudge(t *testing.T) {
	src := good(t)
	mark := func(name string, s int64) string { return fmt.Sprintf("%s %d\n", name, t0.Unix()*1e9+s*1e9) }
	for name, tc := range map[string]struct {
		file, old, new string
		result, why    string
	}{
		"never opened":         {"times.txt", mark("closed", 4) + mark("open", 5), mark("closed", 303), "FAIL", "did not say Open within 5m0s"},
		"opened too late":      {"times.txt", mark("closed", 4) + mark("open", 5), mark("closed", 303) + mark("open", 305), "FAIL", "did not say Open within 5m0s"},
		"driver stopped early": {"times.txt", mark("closed", 4) + mark("open", 5), mark("closed", 6), "void", "times.txt has no open"},
		"no look before Open":  {"times.txt", mark("closed", 2) + mark("closed", 4), "", "void", "times.txt has no closed"},
		"dialog kept":          {"dialogs-after.txt", "a-new-call", answered, "void", "dialogs-after.txt: dialogs"},
		"ringing answered":     {"dialogs-before.txt", "\n", "\n" + ringing + "\n", "void", "dialogs-before.txt: dialogs"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.CopyFS(dir, os.DirFS(src)); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(filepath.Join(dir, tc.file))
			if err != nil || !strings.Contains(string(b), tc.old) {
				t.Fatalf("%s has no %q: %v", tc.file, tc.old, err)
			}
			write(t, dir, tc.file, strings.ReplaceAll(string(b), tc.old, tc.new))
			check(t, dir, tc.result, tc.why)
		})
	}
}
