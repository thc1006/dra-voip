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

package labctl

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

var (
	rtpengineID = "sha256:" + strings.Repeat("1a", 32)
	pjsuaID     = "sha256:" + strings.Repeat("2b", 32)
)

// writeImages writes images.json and its two archives into the images
// directory of stateDir, and returns the path of images.json.
func writeImages(t *testing.T, stateDir, edit string) string {
	t.Helper()
	dir := imagesDir(stateDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"rtpengine.tar", "pjsua.tar"} {
		if err := os.WriteFile(filepath.Join(dir, a), []byte("archive "+a), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	js := `{"schema": 2, "commit": "` + testCommit + `", "images": [
  {"name": "rtpengine", "ref": "localhost/dra-voip/rtpengine:mr26.0.1.30", "kind": "archive", "configDigest": "` + rtpengineID +
		`", "archive": "rtpengine.tar", "archiveSHA256": "` + sha256Hex("archive rtpengine.tar") + `", "target": "worker"},
  {"name": "pjsua", "ref": "localhost/dra-voip/pjsua:2.18", "kind": "archive", "configDigest": "` + pjsuaID +
		`", "archive": "pjsua.tar", "archiveSHA256": "` + sha256Hex("archive pjsua.tar") + `", "target": "ua"}]}`
	if edit != "" {
		old, repl, _ := strings.Cut(edit, "=>")
		if !strings.Contains(js, old) {
			t.Fatalf("no %q", old)
		}
		js = strings.Replace(js, old, repl, 1)
	}
	p := filepath.Join(dir, "images.json")
	if err := os.WriteFile(p, []byte(js), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadImages(t *testing.T) {
	refs, err := ReadImages(writeImages(t, t.TempDir(), ""))
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 || refs[0].ConfigDigest != rtpengineID || refs[0].Target != lab.RoleWorker || refs[1].Target != lab.RoleUA ||
		refs[1].Archive != "pjsua.tar" || refs[1].Ref != "localhost/dra-voip/pjsua:2.18" {
		t.Errorf("%+v", refs)
	}
	for name, edit := range map[string]string{
		"extra key":          `"kind": "archive",=>"kind": "archive", "extra": 1,`,
		"schema 1":           `"schema": 2=>"schema": 1`,
		"short commit":       testCommit + `"=>798016d"`,
		"digest without tag": `"configDigest": "sha256:=>"configDigest": "`,
		"short digest":       rtpengineID + `"=>` + rtpengineID[:20] + `"`,
		"archive path":       `"archive": "pjsua.tar"=>"archive": "../pjsua.tar"`,
		"registry kind":      `"kind": "archive", "configDigest": "` + pjsuaID + `=>"kind": "registry", "configDigest": "` + pjsuaID,
		"target cp":          `"target": "ua"=>"target": "control-plane"`,
		"two values":         `]}=>]}{}`,
	} {
		t.Run(name, func(t *testing.T) {
			if refs, err := ReadImages(writeImages(t, t.TempDir(), edit)); err == nil {
				t.Errorf("read %+v", refs)
			}
		})
	}
}

func TestCheckArchive(t *testing.T) {
	dir := t.TempDir()
	refs, err := ReadImages(writeImages(t, dir, ""))
	if err != nil {
		t.Fatal(err)
	}
	if p, err := checkArchive(dir, refs[0]); err != nil || p != filepath.Join(dir, "images", "rtpengine.tar") {
		t.Errorf("%s %v", p, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "images", "pjsua.tar"), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := checkArchive(dir, refs[1]); err == nil || !strings.Contains(err.Error(), "not the pinned") {
		t.Errorf("changed archive: %v", err)
	}
}

// imagesHost is a build host whose phases are the ssh keys and images.
func imagesHost(t *testing.T, edit string) (*buildHost, error) {
	l := newBuildHost(t)
	writeImages(t, l.e.StateDir, edit)
	forUp(t, sshKeys, upPhase{"images", imagesPhase})
	return l, l.up()
}

func TestPushImagesArchive(t *testing.T) {
	l, err := imagesHost(t, "")
	if err != nil {
		t.Fatal(err)
	}
	for vm, want := range map[string]string{"cp": "", "worker-a": "rtpengine.tar", "worker-b": "rtpengine.tar", "ua-1": "pjsua.tar", "ua-2": "pjsua.tar"} {
		if got := strings.Join(l.tl.loaded[vm], ","); got != want {
			t.Errorf("%s loaded %q", vm, got)
		}
		for p := range l.tl.vmFS[vm] {
			if strings.HasPrefix(p, "/var/lib/dravoip/runs/image-") {
				t.Errorf("%s keeps %s", vm, p)
			}
		}
	}
	if !slices.Contains(vmCmds(l, "worker-a"), "sudo ctr -n k8s.io images import /var/lib/dravoip/runs/image-rtpengine/rtpengine.tar") ||
		!slices.Contains(vmCmds(l, "ua-2"), "sudo podman image inspect --format {{.Id}} localhost/dra-voip/pjsua:2.18") {
		t.Errorf("worker-a %q, ua-2 %q", vmCmds(l, "worker-a"), vmCmds(l, "ua-2"))
	}
	var rec struct{ Images []lab.ImageRef }
	if err := readJSONLoose(filepath.Join(l.e.StateDir, "builds", testBuild, "build.json"), &rec); err != nil {
		t.Fatal(err)
	}
	if len(rec.Images) != 2 || rec.Images[0].ConfigDigest != rtpengineID || rec.Images[1].Target != lab.RoleUA {
		t.Errorf("record %+v", rec.Images)
	}
	if left, _ := os.ReadDir(imagesDir(l.e.StateDir)); len(left) != 3 {
		t.Errorf("images directory holds %v", left)
	}
}

func TestPushImagesRefused(t *testing.T) {
	t.Run("other ID", func(t *testing.T) {
		l := newBuildHost(t)
		writeImages(t, l.e.StateDir, "")
		l.tl.ids["localhost/dra-voip/pjsua:2.18"] = "sha256:" + strings.Repeat("3c", 32)
		forUp(t, sshKeys, upPhase{"images", imagesPhase})
		err := l.up()
		if err == nil || !strings.Contains(err.Error(), "loaded with ID sha256:3c3c") || !strings.Contains(err.Error(), "not the config digest "+pjsuaID) {
			t.Errorf("up: %v", err)
		}
	})
	t.Run("archive changed", func(t *testing.T) {
		l := newBuildHost(t)
		writeImages(t, l.e.StateDir, "")
		if err := os.WriteFile(filepath.Join(imagesDir(l.e.StateDir), "rtpengine.tar"), []byte("other"), 0o600); err != nil {
			t.Fatal(err)
		}
		forUp(t, sshKeys, upPhase{"images", imagesPhase})
		if err := l.up(); err == nil || !strings.Contains(err.Error(), "not the pinned") {
			t.Errorf("up: %v", err)
		}
		if slices.ContainsFunc(l.h.calls, func(c []string) bool { return c[0] == "scp" }) {
			t.Error("copied an archive that did not match")
		}
	})
}
