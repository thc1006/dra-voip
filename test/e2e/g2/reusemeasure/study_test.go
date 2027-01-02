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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestPlan(t *testing.T) {
	var out, again bytes.Buffer
	if err := errors.Join(run([]string{"plan", "9048"}, &out, io.Discard), run([]string{"plan", "9048"}, &again, io.Discard)); err != nil {
		t.Fatal(err)
	}
	if out.String() != again.String() {
		t.Error("seed 9048 gave two plans")
	}
	var runs []planned
	if err := json.Unmarshal(out.Bytes(), &runs); err != nil {
		t.Fatal(err)
	}
	if slices.Equal(runs, plan(9049)) {
		t.Error("seeds 9048 and 9049 gave the same plan")
	}
	got := map[string]int{}
	for p := range slices.Chunk(runs, 2) {
		if p[0].Run[:3] != p[1].Run[:3] || p[0].Restart != p[1].Restart {
			t.Fatalf("%v and %v are not a pair", p[0], p[1])
		}
		kind := p[0].Run[3:] + p[1].Run[3:]
		if p[0].Restart {
			kind += " restart"
		}
		got[kind]++
	}
	if want := map[string]int{"AB": 14, "BA": 14, "AB restart": 7, "BA restart": 7}; !maps.Equal(got, want) {
		t.Errorf("pairs %v, want %v", got, want)
	}
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{{}, {"plan"}, {"plan", "x"}, {"plan", "1", "2"}, {"read"}, {"x", "1"}, {"watch", "d"}, {"watch", "-node=n", "-block=b", "-kubeconfig=k"}} {
		if err := run(args, io.Discard, io.Discard); !errors.Is(err, errUsage) {
			t.Errorf("run(%q) = %v, want the usage", args, err)
		}
	}
}

// later moves the times in a file of a run by s seconds.
func later(text string, s int64) string {
	text = strings.ReplaceAll(text, "[1005.", fmt.Sprintf("[%d.", 1005+s))
	return regexp.MustCompile(`(boot|real)time":\d+`).ReplaceAllStringFunc(text, func(m string) string {
		key, at, _ := strings.Cut(m, ":")
		ns, _ := strconv.ParseInt(at, 10, 64)
		return fmt.Sprintf("%s:%d", key, ns+s*sec)
	})
}

// writeStudy makes the directory of a study of two pairs. In B's runs the
// block is Available 8 s earlier than in A's, and 5 s with a restart. Each
// pair has its own boot, and its claims 0, 1 and 2 hold the block in turn.
// The first run is 200 s and the second 310 s after nodeLogs' times.
func writeStudy(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runs := []planned{{"01-A", false}, {"01-B", false}, {"02-B", true}, {"02-A", true}}
	b, err := json.Marshal(runs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plan.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	for i, p := range runs {
		pair, n := p.Run[:2], i%2
		files := runFiles(t, map[bool]string{true: "Cooling"}[p.Restart])
		for name, text := range files {
			text = strings.NewReplacer(`"boot"`, `"boot-`+pair+`"`, `"old"`, fmt.Sprintf(`"%s-%d"`, pair, n), `"next"`, fmt.Sprintf(`"%s-%d"`, pair, n+1), `"img"`, `"img-`+p.Run[3:]+`"`).Replace(text)
			if p.Run[3:] == "B" {
				at := map[bool]string{false: "42", true: "45"}[p.Restart]
				text = strings.ReplaceAll(text, `"boottime":50000000000,"realtime":1050`, `"boottime":`+at+`000000000,"realtime":10`+at)
			}
			files[name] = later(text, int64(200+110*n))
		}
		writeRun(t, filepath.Join(dir, p.Run), files)
	}
	return dir
}

func TestCompare(t *testing.T) {
	dir := writeStudy(t)
	if err := os.Mkdir(filepath.Join(dir, "01-A.void"), 0o700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run([]string{"compare", dir}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	var c comparison
	if err := json.Unmarshal(out.Bytes(), &c); err != nil {
		t.Fatal(err)
	}
	if want := []string{"01-A.void"}; !slices.Equal(c.Unplanned, want) {
		t.Errorf("unplanned %q, want %q", c.Unplanned, want)
	}
	if len(c.Groups) != 3 {
		t.Errorf("%d groups, want 3", len(c.Groups))
	}
	for name, want := range map[string]struct {
		pairs              int
		cooling, candidate median
	}{
		"noRestart": {1, median{known(30 * sec), known(22 * sec), known(-8 * sec)}, median{bounds{10 * sec, 21 * sec}, bounds{18 * sec, 29 * sec}, bounds{-3 * sec, 19 * sec}}},
		"restart":   {1, median{known(30 * sec), known(25 * sec), known(-5 * sec)}, median{bounds{10 * sec, 21 * sec}, bounds{15 * sec, 26 * sec}, bounds{-6 * sec, 16 * sec}}},
		"all": {2, median{known(30 * sec), known(47 * sec / 2), known(-13 * sec / 2)},
			median{bounds{10 * sec, 21 * sec}, bounds{33 * sec / 2, 55 * sec / 2}, bounds{-9 * sec / 2, 35 * sec / 2}}},
	} {
		g := c.Groups[name]
		if g.Pairs != want.pairs || g.Medians["coolingToAvailable"] != want.cooling || g.Medians["availableToCandidate"] != want.candidate {
			t.Errorf("%s: %+v, want %+v", name, g, want)
		}
	}
}

func TestMedianOf(t *testing.T) {
	for _, c := range []struct {
		v    []bounds
		want bounds
	}{
		{[]bounds{{5, 6}, {1, 9}, {3, 4}}, bounds{3, 6}},
		{[]bounds{{8, 8}, {2, 2}, {6, 6}, {3, 3}}, bounds{4, 4}},
	} {
		if got := medianOf(c.v); got != c.want {
			t.Errorf("medianOf(%v) = %v, want %v", c.v, got, c.want)
		}
	}
}

func TestCompareRefuses(t *testing.T) {
	for _, c := range []struct {
		name      string
		run, file string
		old, new  string // all of old in file
		err, why  string // why of the run, if it does not count
	}{
		{"run without the relay's end", "02-A", "relay.log", "shutting down", "x", "1 of 4 runs", "0 shutdowns"},
		{"next relay of another run", "02-B", "", `"02-1"`, `"01-1"`, "1 of 4 runs", "its next relay is that of run 01-A"},
		{"two images of a build", "02-A", "samples.jsonl", `"img-A"`, `"img-C"`, "run 02-A has dra-voip-node of image img-C", ""},
		{"one image", "", "samples.jsonl", `"img-B"`, `"img-A"`, "the same image", ""},
		{"two blocks", "01-B", "", `"b"`, `"b2"`, "runs 01-A and 01-B are of two blocks", ""},
		{"pair of two sessions", "01-B", "", `"boot-01"`, `"boot-x"`, "runs 01-A and 01-B are of two boots", ""},
		{"second run before the first", "01-B", "", `"boottime":3`, `"boottime":1`, "run 01-B began before run 01-A ended", ""},
		{"second run during the first", "01-B", "", `"boottime":3`, `"boottime":2`, "run 01-B began before run 01-A ended", ""},
		{"second run made again alone", "01-B", "", `"01-1"`, `"01-9"`, "run 01-B did not end the relay that came in run 01-A", ""},
	} {
		dir := writeStudy(t)
		files, err := filepath.Glob(filepath.Join(dir, "*", "*"))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if c.run != "" && filepath.Base(filepath.Dir(f)) != c.run || c.file != "" && filepath.Base(f) != c.file {
				continue
			}
			if err := os.WriteFile(f, bytes.ReplaceAll(b, []byte(c.old), []byte(c.new)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		got, err := compare(dir)
		if err == nil || !strings.Contains(err.Error(), c.err) || got.Groups != nil {
			t.Errorf("%s: %v with groups %v, want %q and none", c.name, err, got.Groups, c.err)
		}
		i := slices.IndexFunc(got.Runs, func(s studied) bool { return s.Excluded != "" })
		if c.why != "" && (i < 0 || got.Runs[i].Run != c.run || !strings.Contains(got.Runs[i].Excluded, c.why)) {
			t.Errorf("%s: runs %+v, want %s excluded for %q", c.name, got.Runs, c.run, c.why)
		}
	}
	dir := writeStudy(t)
	plan := `[{"run":"01-A"},{"run":"01-B","restart":true}]`
	if err := os.WriteFile(filepath.Join(dir, "plan.json"), []byte(plan), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := compare(dir); err == nil || !strings.Contains(got.Runs[1].Excluded, "restarted 0 times") {
		t.Errorf("a restart missed: %+v, %v", got.Runs, err)
	}
}
