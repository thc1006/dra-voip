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

package soak

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var noon = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

// files are the text files of a run directory, by path.
type files map[string]string

// replace returns a change of the first old in file name to new.
func replace(name, old, new string) func(files) {
	return func(f files) { f[name] = strings.Replace(f[name], old, new, 1) }
}

func remove(name string) func(files) { return func(f files) { delete(f, name) } }

// goodRun is a run in which relays u1 and u2 had block b1 one after the
// other, u1 carried a call of 4 s that ended at second 6, and block b2 was
// added.
func goodRun(t *testing.T) files {
	f := files{"stuck.txt": "", "rounds.jsonl": `{"round":1,"fault":"pod-delete","start":"2026-12-17T12:00:00Z","struck":"2026-12-17T12:00:01Z"}` + "\n"}
	for _, add := range []func(*testing.T, files){ownerFiles, staleFiles, callFiles, drainFiles, additionFiles, leakFiles} {
		add(t, f)
	}
	return f
}

// write lays the run out in a directory.
func (f files) write(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range f {
		file := filepath.Join(dir, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), os.WriteFile(file, []byte(text), 0o644), os.Chtimes(file, noon, noon)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// runCase is goodRun with a change, and what then does not hold.
type runCase struct {
	name   string
	change func(files)
	kind   string // the observations that do not hold; "" for none
	result string // of each
	want   string // in the first reason of each
}

func (tc runCase) run(t *testing.T) {
	f := goodRun(t)
	if tc.change != nil {
		tc.change(f)
	}
	var kinds []string
	for _, o := range Judge(f.write(t)) {
		if o.Result == "holds" {
			continue
		}
		kinds = append(kinds, o.Kind)
		if string(o.Result) != tc.result || !strings.Contains(string(o.Reasons[0]), tc.want) {
			t.Errorf("%s: %s %q, want %s %q", o.Kind, o.Result, o.Reasons, tc.result, tc.want)
		}
	}
	if got := strings.Join(kinds, " "); got != tc.kind {
		t.Errorf("not holding: %q, want %q", got, tc.kind)
	}
}

func TestSettled(t *testing.T) {
	for _, tc := range []runCase{
		{name: "good"},
		{name: "a wait ran out", change: func(f files) { f["stuck.txt"] = "round 3, node-drain: no Ended RelayEpoch of relay-4 within 300 s\n" },
			kind: "soak-settled", result: "fail", want: "round 3, node-drain"},
		{name: "no rounds", change: remove("rounds.jsonl"), kind: "soak-quarantines soak-settled", result: "void", want: "rounds.jsonl"},
	} {
		t.Run(tc.name, tc.run)
	}
}
