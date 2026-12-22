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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// g2Record copies testdata/g2record to a new run directory, applies each
// edit to the file it names, and returns the directory and its pods.json.
// A nil edit removes the file.
func g2Record(t *testing.T, edits map[string]func(string) string) (string, []byte) {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "g2record"))); err != nil {
		t.Fatal(err)
	}
	for name, f := range edits {
		name = filepath.Join(dir, name)
		if f == nil {
			if err := os.Remove(name); err != nil {
				t.Fatal(err)
			}
			continue
		}
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(f(string(b))), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pods, err := os.ReadFile(filepath.Join(dir, "pods.json"))
	if err != nil {
		t.Fatal(err)
	}
	return dir, pods
}

func replace(old, new string) func(string) string {
	return func(s string) string { return strings.Replace(s, old, new, 1) }
}

// testdata/g2record holds a lab run's record/g2, and its Kamailio Pod
// with another Pod and a ResourceSlice in pods.json. kubectl cat of the
// Pod's g2.cfg has no final newline, and stage-g2.cfg.sha256 is
// g2cfg_sha256 of the stage's file, which has one.
func TestNoteG2(t *testing.T) {
	const (
		cfg       = "record/g2/kamailio/g2.cfg"
		forbidden = "\t\txlog(\"L_WARN\", \"G2-FORBIDDEN src=$proto:$si:$sp ci=$ci\\n\");\n"
		kamailio  = "sha256:232dffbfb979cb74400df0df4c0519470aeb096acb3380388f28627b811084c4"
		executor  = "sha256:b83f84d822b15003781b43877bff3a472860822f939795c2b4be5ff65a32da41"
	)
	for _, tc := range []struct {
		name  string
		edits map[string]func(string) string
		image runjson.ImageID
		want  string
	}{
		{name: "as the lab recorded it", image: kamailio},
		{name: "a Pod copy with final newlines", edits: map[string]func(string) string{cfg: func(s string) string { return s + "\n\n" }},
			image: kamailio},
		{name: "kind's image ID", edits: map[string]func(string) string{"pods.json": replace(`"imageID": "ghcr.io/kamailio/kamailio-ci@`+kamailio+`"`,
			`"imageID": "sha256:2bf345ca641c467474ec150d7d7d6ee22490220b3c0ba453dce636f6bd58d436"`)},
			image: "sha256:2bf345ca641c467474ec150d7d7d6ee22490220b3c0ba453dce636f6bd58d436"},
		{name: "a changed line", edits: map[string]func(string) string{cfg: replace(`t_reply("403", "Forbidden")`, `t_reply("403", "Refused")`)},
			want: "the Kamailio Pod's g2.cfg has SHA-256 "},
		// A stage from before g2.cfg logged its 403 replies.
		{name: "no G2-FORBIDDEN line", edits: map[string]func(string) string{cfg: replace(forbidden, ""),
			"record/g2/stage-g2.cfg.sha256": func(string) string { return "815903035b24a488322122d6db2a7b950d19965e1475250bfdf16d0d6d6ac991\n" }},
			want: "the Kamailio Pod's g2.cfg logs no G2-FORBIDDEN line"},
		{name: "no Kamailio Pod", edits: map[string]func(string) string{"pods.json": replace(`"app.kubernetes.io/name": "kamailio"`, `"app.kubernetes.io/name": "other"`)},
			want: "the snapshot has 0 Kamailio Pods, want 1"},
		{name: "no UA list", edits: map[string]func(string) string{"record/g2/kamailio/ua.list": nil}, want: "ua.list: no such file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, pods := g2Record(t, tc.edits)
			var r VariantRun
			err := r.NoteG2(dir, pods)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("NoteG2() = %v, want %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatalf("NoteG2() = %v, want nil", err)
			}
			want := runjson.Kamailio{Image: tc.image, CfgSHA256: "9b5568195d26ec9a3d98c17df123adbe97668981a671fec77e5f10935be0372b"}
			if k := r.Kamailio; k == nil || k.Image != want.Image || k.CfgSHA256 != want.CfgSHA256 {
				t.Errorf("kamailio = %+v, want %+v", k, want)
			}
			wantG2 := runjson.G2{WitnessSource: "kamailio", UAListSHA256: "55510ba27f17c792016ef17727a5401bddaf5a9a2dee5911e01796fa3a1bf78a",
				ExecutorImage: runjson.PodImage{Ref: "localhost/dra-voip/voip-kamailio-executor@" + executor, Digest: executor}}
			if g := r.G2; g == nil || g.WitnessSource != wantG2.WitnessSource || g.UAListSHA256 != wantG2.UAListSHA256 || g.ExecutorImage != wantG2.ExecutorImage {
				t.Errorf("g2 = %+v, want %+v", g, wantG2)
			}
		})
	}
}
