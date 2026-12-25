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

package g1

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// saveJudged saves in as judged/x.json in a new run directory.
func saveJudged(t *testing.T, in any) (string, []runjson.File) {
	t.Helper()
	b, err := EncodeJudged(in)
	if err != nil {
		t.Fatal(err)
	}
	return saveBytes(t, b)
}

func saveBytes(t *testing.T, b []byte) (string, []runjson.File) {
	t.Helper()
	dir, r := t.TempDir(), VariantRun{}
	if err := r.Save(dir, "judged-x", "timeline", "judged/x.json", b); err != nil {
		t.Fatal(err)
	}
	return dir, r.Files
}

// TestReadJudged changes a file before run.json lists it, so that only its
// content can show it.
func TestReadJudged(t *testing.T) {
	b, err := EncodeJudged(quarantined())
	if err != nil {
		t.Fatal(err)
	}
	good := string(b)
	for _, tc := range []struct{ name, old, new, want string }{
		{"as written", "", "", ""},
		{"no version", `"version":2,`, "", "has version 0, not 2"},
		{"another version", `"version":2`, `"version":1`, "has version 1, not 2"},
		{"no Whole", `"Whole":true,`, "", "lacks a field"},
		{"Whole renamed", `"Whole":`, `"Complete":`, `unknown field "Complete"`},
		{"a field of an event gone", `"seq":1,`, "", "lacks a field"},
		{"cut", good[len(good)/2:], "", "unexpected end"},
	} {
		if !strings.Contains(good, tc.old) {
			t.Fatalf("%s: %s is not in the file", tc.name, tc.old)
		}
		dir, files := saveBytes(t, []byte(strings.Replace(good, tc.old, tc.new, 1)))
		_, err := ReadJudged[Shared](dir, "judged/x.json", files)
		if (tc.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
		}
	}
	dir, files := saveJudged(t, quarantined())
	if _, err := ReadJudged[Shared](dir, "judged/x.json", nil); err == nil || !strings.Contains(err.Error(), "does not list") {
		t.Errorf("not listed: got %v", err)
	}
	if _, err := ReadJudged[Shared](t.TempDir(), "judged/x.json", files); !os.IsNotExist(err) {
		t.Errorf("no file: got %v", err)
	}
}

// TestReadJudgedChanged changes a file that run.json lists. The changed file
// encodes the same again, and turns the fail into holds.
func TestReadJudgedChanged(t *testing.T) {
	tainted := added()
	tainted.Watched[1].Spec.Devices[1].Taints = []resourceapi.DeviceTaint{{Key: "k", Effect: resourceapi.DeviceTaintEffectNoSchedule}}
	refuseChanged(t, "taints gone", tainted, `,"taints":[{"key":"k","effect":"NoSchedule"}]`, "", Add)

	watched := added()
	watched.Watched = append([]resourceapi.ResourceSlice{tainted.Watched[1]}, watched.Watched...)
	refuseChanged(t, "a version of a slice gone", watched, encoded(t, tainted.Watched[1])+",", "", Add)

	moved := quarantined()
	cl := *moved.Claims[len(moved.Claims)-1].DeepCopy()
	cl.Status.Allocation.Devices.Results[0].Device = "a9"
	moved.Claims = append(moved.Claims, cl)
	refuseChanged(t, "allocation gone", moved, `"allocation":`+encoded(t, cl.Status.Allocation), "", NoSecondPrepare)
	// The file keeps its size.
	refuseChanged(t, "a9 made a0", moved, `"device":"a9"`, `"device":"a0"`, NoSecondPrepare)
}

func encoded(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func refuseChanged[T any](t *testing.T, name string, in T, old, new string, judge func(T) Observation) {
	t.Helper()
	dir, files := saveJudged(t, in)
	file := filepath.Join(dir, "judged", "x.json")
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Replace(b, []byte(old), []byte(new), 1)
	changed = bytes.ReplaceAll(changed, []byte("{,"), []byte("{"))
	if err := os.WriteFile(file, changed, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadJudged[T](dir, "judged/x.json", files); err == nil || !strings.Contains(err.Error(), "but run.json lists") {
		t.Errorf("%s: got %v, want it refused", name, err)
	}
	// The change matters: listed as it is, the file is read and judged otherwise.
	dir, files = saveBytes(t, changed)
	got, err := ReadJudged[T](dir, "judged/x.json", files)
	if err != nil || judge(in).Result != "fail" || judge(got).Result != "holds" {
		t.Errorf("%s: %v; got %s, then %s, want fail, then holds", name, err, judge(in).Result, judge(got).Result)
	}
}

// TestSaveRenames saves a file twice while another name still holds the
// first one: Save replaces a file and never writes into it.
func TestSaveRenames(t *testing.T) {
	dir, r := t.TempDir(), VariantRun{}
	file := filepath.Join(dir, "a.txt")
	for _, s := range []string{"first", "second"} {
		if err := r.Save(dir, "a", "harness-log", "a.txt", []byte(s)); err != nil {
			t.Fatal(err)
		}
		if s == "first" {
			if err := os.Link(file, filepath.Join(dir, "held")); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, want := range map[string]string{"a.txt": "second", "held": "first"} {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != want {
			t.Errorf("%s holds %q, %v, want %q", name, b, err, want)
		}
	}
}
