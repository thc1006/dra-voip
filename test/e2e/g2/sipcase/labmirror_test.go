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
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// newTriggers makes dir/triggers holding the files names.
func newTriggers(t *testing.T, dir string, names ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "triggers"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, "triggers", n), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// tsvFields returns the file and VM of each line of dir/triggers.tsv and
// checks that each has two times, around at[i] for line i if given.
func tsvFields(t *testing.T, dir string, at []time.Time) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "triggers.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for l := range strings.Lines(string(b)) {
		f := strings.Split(strings.TrimSuffix(l, "\n"), "\t")
		if len(f) != 4 || !ordered(f[2], f[3]) {
			t.Errorf("triggers.tsv line %q, want the file, the VM and two times in order", l)
			continue
		}
		if i := len(got); i < len(at) && !ordered(f[2], at[i].UTC().Format(time.RFC3339Nano), f[3]) {
			t.Errorf("triggers.tsv line %q, want its times around its ssh at %s", l, at[i].UTC().Format(time.RFC3339Nano))
		}
		got = append(got, f[0]+" "+f[1])
	}
	return got
}

// ordered: each of ts is a time, not before the one before it.
func ordered(ts ...string) bool {
	var last time.Time
	for _, v := range ts {
		x, err := time.Parse(time.RFC3339Nano, v)
		if err != nil || x.Before(last) {
			return false
		}
		last = x
	}
	return true
}

func TestLabMirrorTriggers(t *testing.T) {
	var ran []string
	s, e := fakeSSH(t, &ran, "")
	var at []time.Time
	timed := func(ctx context.Context, argv []string, in []byte) ([]byte, []byte, error) {
		at = append(at, time.Now())
		return e(ctx, argv, in)
	}
	dir := t.TempDir()
	newTriggers(t, dir, "m13-reinvite-1", "m13-bye")
	m := &labMirror{e: timed, s: s, l: lab.G0b(), uas: []string{"ua-a", "ua-b", "ua-d", "ua-c"}, dir: dir, runID: "r1"}
	if err := m.triggers(t.Context()); err != nil {
		t.Fatalf("triggers() = %v", err)
	}
	newTriggers(t, dir, "m13-reinvite-2")
	if err := m.triggers(t.Context()); err != nil {
		t.Fatalf("triggers() again = %v", err)
	}
	touch := func(vm, name string) string {
		return "dravoip@10.78.0." + vm + " 'touch' '--' '/var/lib/dravoip/runs/r1/triggers/" + name + "'"
	}
	want := []string{touch("21", "m13-bye"), touch("22", "m13-bye"), touch("21", "m13-reinvite-1"), touch("22", "m13-reinvite-1"),
		touch("21", "m13-reinvite-2"), touch("22", "m13-reinvite-2")}
	if !slices.Equal(ran, want) {
		t.Errorf("triggers() ran %q, want %q", ran, want)
	}
	wantTSV := []string{"m13-bye ua-1", "m13-bye ua-2", "m13-reinvite-1 ua-1", "m13-reinvite-1 ua-2", "m13-reinvite-2 ua-1", "m13-reinvite-2 ua-2"}
	if got := tsvFields(t, dir, at); !slices.Equal(got, wantTSV) {
		t.Errorf("triggers.tsv holds %q, want %q", got, wantTSV)
	}
}

func TestLabMirrorTriggerFails(t *testing.T) {
	var ran []string
	s, e := fakeSSH(t, &ran, "dravoip@10.78.0.22")
	dir := t.TempDir()
	newTriggers(t, dir, "m13-bye")
	m := &labMirror{e: e, s: s, l: lab.G0b(), uas: []string{"ua-a", "ua-b", "ua-d", "ua-c"}, dir: dir, runID: "r1"}
	for i := range 2 {
		if err := m.triggers(t.Context()); err == nil || !strings.Contains(err.Error(), "trigger m13-bye on ua-2") {
			t.Errorf("triggers() call %d = %v, want the failure on ua-2", i+1, err)
		}
	}
	// Not sent: the second call touches both VMs again.
	if len(ran) != 4 {
		t.Errorf("triggers() ran %q, want ua-1 and ua-2 twice", ran)
	}
	if got, want := tsvFields(t, dir, nil), []string{"m13-bye ua-1", "m13-bye ua-1"}; !slices.Equal(got, want) {
		t.Errorf("triggers.tsv holds %q, want %q", got, want)
	}
}

func TestLabMirrorRefusesName(t *testing.T) {
	var ran []string
	s, e := fakeSSH(t, &ran, "")
	dir := t.TempDir()
	newTriggers(t, dir, "a b")
	m := &labMirror{e: e, s: s, l: lab.G0b(), uas: []string{"ua-a", "ua-b", "ua-d", "ua-c"}, dir: dir, runID: "r1"}
	if err := m.triggers(t.Context()); err == nil || len(ran) != 0 {
		t.Errorf("triggers() of %q = %v after %q, want an error and no ssh", "a b", err, ran)
	}
}

func TestLabMirrorSteps(t *testing.T) {
	s, _ := fakeSSH(t, new([]string), "")
	files := map[string]string{"ua-a": `{"id": "call"}` + "\n"} // steps.jsonl on the VMs, by UA
	fail := ""                                                  // the UA whose read fails with ssh's 255
	e := func(_ context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
		for _, ua := range []string{"ua-a", "ua-b"} {
			if !strings.Contains(argv[len(argv)-1], "/var/lib/dravoip/runs/r1/"+ua+"/out/steps.jsonl") {
				continue
			}
			if ua == fail {
				return nil, nil, &lab.ExitError{Code: 255}
			}
			if b, ok := files[ua]; ok {
				return []byte(b), nil, nil
			}
			return nil, nil, &lab.ExitError{Code: 3}
		}
		return nil, nil, fmt.Errorf("unexpected %q", argv)
	}
	dir := t.TempDir()
	m := &labMirror{e: e, s: s, l: lab.G0b(), uas: []string{"ua-b", "ua-a"}, dir: dir, runID: "r1"}
	live := func(ua string) string {
		b, err := os.ReadFile(filepath.Join(dir, "live", ua, "steps.jsonl"))
		if errors.Is(err, fs.ErrNotExist) {
			return "none"
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if err := m.steps(t.Context()); err != nil {
		t.Fatalf("steps() = %v", err)
	}
	if a, b := live("ua-a"), live("ua-b"); a != files["ua-a"] || b != "none" {
		t.Errorf("steps() copied %q and %q, want ua-a's %q and none of ua-b", a, b, files["ua-a"])
	}
	files["ua-a"] += `{"id": "end"}` + "\n"
	files["ua-b"] = `{"id": "answer"}` + "\n"
	if err := m.steps(t.Context()); err != nil {
		t.Fatalf("steps() again = %v", err)
	}
	if a, b := live("ua-a"), live("ua-b"); a != files["ua-a"] || b != files["ua-b"] {
		t.Errorf("steps() again copied %q and %q, want %q and %q", a, b, files["ua-a"], files["ua-b"])
	}
	fail = "ua-b"
	if err := m.steps(t.Context()); err == nil || !strings.Contains(err.Error(), "reading ua-b's steps") {
		t.Errorf("steps() with ua-b's VM not answering = %v, want an error naming ua-b", err)
	}
}
