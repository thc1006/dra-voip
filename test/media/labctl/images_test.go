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
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/lab"
)

var (
	rtpengineID = "sha256:" + strings.Repeat("1a", 32)
	pjsuaID     = "sha256:" + strings.Repeat("2b", 32)
	dtlsID      = "sha256:" + strings.Repeat("3c", 32)
	rollbackID  = "sha256:" + strings.Repeat("4d", 32)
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

// hack/lab/images.sh writes archives and an images.json that ReadImages
// takes. It refuses changes in the work tree, and leaves no images.json when
// an image is not saved.
func TestImagesScript(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("..", "..", "..", "hack", "lab", "images.sh"))
	if err != nil {
		t.Fatal(err)
	}
	root, bin := t.TempDir(), t.TempDir()
	for p, text := range map[string]string{
		filepath.Join(root, "hack", "lab", "images.sh"): string(script),
		filepath.Join(root, ".gitignore"):               "_output/\n",
		filepath.Join(root, "hack", "build-images.sh"): `#!/bin/sh
[ "$CONTAINER_RUNTIME" = podman ] || exit 1
mkdir -p "$(dirname "$0")/../_output/images"
for n; do echo "{\"image\": \"localhost/dra-voip/$n:v1\"}" >"$(dirname "$0")/../_output/images/$n.json"; done
`,
		filepath.Join(bin, "podman"): `#!/bin/sh
case "$*" in
"save --format docker-archive -o "*"/$UNSAVED.tar "*) exit 125 ;;
"save --format docker-archive -o "*) printf 'archive %s' "$(basename "$5")" >"$5" ;;
"image inspect --format {{.Id}} localhost/dra-voip/rtpengine:v1") echo ` + strings.TrimPrefix(rtpengineID, "sha256:") + ` ;;
"image inspect --format {{.Id}} localhost/dra-voip/rtpengine-26.3:v1") echo ` + strings.TrimPrefix(rollbackID, "sha256:") + ` ;;
"image inspect --format {{.Id}} localhost/dra-voip/pjsua:v1") echo ` + strings.TrimPrefix(pjsuaID, "sha256:") + ` ;;
"image inspect --format {{.Id}} localhost/dra-voip/pjsua-dtls:v1") echo ` + strings.TrimPrefix(dtlsID, "sha256:") + ` ;;
*) exit 1 ;;
esac
`,
	} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(text), 0o755)); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q", "--object-format=sha256"}, {"add", "-A"}, {"commit", "-q", "-m", "t"}} {
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %q: %v\n%s", args, err, b)
		}
	}
	run := func(out, unsaved string) ([]byte, error) {
		cmd := exec.Command(filepath.Join(root, "hack", "lab", "images.sh"), out)
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "UNSAVED="+unsaved, "CONTAINER_RUNTIME=docker")
		return cmd.CombinedOutput()
	}
	out := filepath.Join(t.TempDir(), "images")
	if b, err := run(out, "none"); err != nil {
		t.Fatalf("images.sh: %v\n%s", err, b)
	}
	got, err := ReadImages(filepath.Join(out, "images.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := []lab.ImageRef{
		{Name: "rtpengine", Ref: "localhost/dra-voip/rtpengine:v1", Kind: "archive", ConfigDigest: rtpengineID,
			Archive: "rtpengine.tar", ArchiveSHA256: sha256Hex("archive rtpengine.tar"), Target: lab.RoleWorker},
		{Name: "rtpengine-26.3", Ref: "localhost/dra-voip/rtpengine-26.3:v1", Kind: "archive", ConfigDigest: rollbackID,
			Archive: "rtpengine-26.3.tar", ArchiveSHA256: sha256Hex("archive rtpengine-26.3.tar"), Target: lab.RoleWorker},
		{Name: "pjsua", Ref: "localhost/dra-voip/pjsua:v1", Kind: "archive", ConfigDigest: pjsuaID,
			Archive: "pjsua.tar", ArchiveSHA256: sha256Hex("archive pjsua.tar"), Target: lab.RoleUA},
		{Name: "pjsua-dtls", Ref: "localhost/dra-voip/pjsua-dtls:v1", Kind: "archive", ConfigDigest: dtlsID,
			Archive: "pjsua-dtls.tar", ArchiveSHA256: sha256Hex("archive pjsua-dtls.tar"), Target: lab.RoleUA},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("images.sh wrote %+v, want %+v", got, want)
	}
	for _, unsaved := range []string{"rtpengine", "rtpengine-26.3", "pjsua", "pjsua-dtls"} {
		out := filepath.Join(t.TempDir(), "images")
		if b, err := run(out, unsaved); err == nil {
			t.Errorf("images.sh passed without %s.tar:\n%s", unsaved, b)
		}
		if _, err := os.Stat(filepath.Join(out, "images.json")); !os.IsNotExist(err) {
			t.Errorf("without %s.tar images.json: %v, want none", unsaved, err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "new"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := run(filepath.Join(t.TempDir(), "images"), "none"); err == nil || !strings.Contains(string(b), "has changes") {
		t.Errorf("images.sh in a tree with changes: %v\n%s", err, b)
	}
}

func TestKeepArchive(t *testing.T) {
	dir, keep := t.TempDir(), t.TempDir()
	refs, err := ReadImages(writeImages(t, dir, ""))
	if err != nil {
		t.Fatal(err)
	}
	if p, err := keepArchive(dir, keep, refs[0]); err != nil || p != filepath.Join(keep, "rtpengine.tar") {
		t.Errorf("%s %v", p, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "images", "pjsua.tar"), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := keepArchive(dir, keep, refs[1]); err == nil || !strings.Contains(err.Error(), "not the pinned") {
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
	for vm, want := range map[string]string{"cp": kamailiocfg.Image, "worker-a": "rtpengine.tar", "worker-b": "rtpengine.tar", "ua-1": "pjsua.tar", "ua-2": "pjsua.tar"} {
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
	if len(rec.Images) != 5 || rec.Images[0].ConfigDigest != rtpengineID || rec.Images[1].Target != lab.RoleUA {
		t.Errorf("record %+v", rec.Images)
	}
	if left, _ := os.ReadDir(imagesDir(l.e.StateDir)); len(left) != 3 {
		t.Errorf("images directory holds %v", left)
	}
	push := filepath.Join(l.e.StateDir, "builds", testBuild, "push")
	for _, c := range l.h.calls {
		if c[0] == "scp" && strings.HasSuffix(c[len(c)-2], ".tar") && !strings.HasPrefix(c[len(c)-2], push+"/") {
			t.Errorf("staged outside the build: %q", c[len(c)-2])
		}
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

func TestRegistryImageLayers(t *testing.T) {
	l, err := imagesHost(t, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(vmCmds(l, "cp"), "sudo crictl pull "+kamailiocfg.Image) || slices.ContainsFunc(vmCmds(l, "worker-a"), func(c string) bool {
		return strings.HasPrefix(c, "sudo crictl pull")
	}) {
		t.Errorf("pulls on cp %q", vmCmds(l, "cp"))
	}
	b, err := os.ReadFile(filepath.Join(l.e.StateDir, "builds", testBuild, "images.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Schema  int
		BuildID string
		Images  []lab.ImageRef
	}
	if err := json.Unmarshal(b, &f); err != nil || f.BuildID != testBuild || len(f.Images) != 5 {
		t.Fatalf("images.json %s: %v", b, err)
	}
	k := f.Images[2]
	_, pinned, _ := strings.Cut(kamailiocfg.Image, "@")
	if k.Name != "kamailio" || k.IndexDigest != pinned || k.ManifestDigest != "sha256:"+strings.Repeat("a0", 32) ||
		k.ConfigDigest != "sha256:"+strings.Repeat("c0", 32) || k.Target != lab.RoleControlPlane {
		t.Errorf("kamailio %+v", k)
	}
	if fl := f.Images[3]; fl.IndexDigest != "" || fl.ManifestDigest == "" || fl.Target != "" {
		t.Errorf("flannel %+v", fl)
	}
}

func TestRegistryImageRefused(t *testing.T) {
	_, pinned, _ := strings.Cut(kamailiocfg.Image, "@")
	amd := "sha256:" + strings.Repeat("a0", 32)
	for name, tc := range map[string]struct {
		change func(*tools)
		reason string
	}{
		"config is not the CRI ID": {func(tl *tools) {
			tl.content[amd] = `{"mediaType": "application/vnd.oci.image.manifest.v1+json", "config": {"digest": "sha256:` + strings.Repeat("dd", 32) + `"}}`
		}, "but the CRI image ID"},
		"no amd64": {func(tl *tools) {
			tl.content[pinned] = strings.Replace(tl.content[pinned], `"amd64"`, `"s390x"`, 1)
		}, "no linux/amd64 manifest"},
		"pinned digest not listed": {func(tl *tools) {
			r := tl.registry[kamailiocfg.Image]
			tl.registry[kamailiocfg.Image] = [2]string{r[0], "ghcr.io/kamailio/kamailio-ci@sha256:" + strings.Repeat("ff", 32)}
		}, "without ghcr.io/kamailio/kamailio-ci@" + pinned},
		"manifests differ": {func(tl *tools) {
			// worker-b's CNI plugin index names another amd64 manifest
			// with the same config.
			cni := strings.Split(versions().FlannelCNIImage, "@")[1]
			other := "sha256:" + strings.Repeat("bb", 32)
			index := strings.Replace(tl.content[cni], "sha256:"+strings.Repeat("a2", 32), other, 1)
			tl.vm = func(vm, cmd string) ([]byte, error) {
				switch {
				case vm == "worker-b" && cmd == "sudo ctr -n k8s.io content get "+cni:
					return []byte(index), nil
				case vm == "worker-b" && cmd == "sudo ctr -n k8s.io content get "+other:
					return []byte(tl.content["sha256:"+strings.Repeat("a2", 32)]), nil
				}
				return nil, nil
			}
		}, "on another node"},
		"nodes differ": {func(tl *tools) {
			tl.vm = func(vm, cmd string) ([]byte, error) {
				// worker-b holds another image under the same pin.
				flannel := strings.Split(versions().FlannelImage, "@")[1]
				switch {
				case vm == "worker-b" && strings.HasPrefix(cmd, "sudo crictl inspecti -o json ghcr.io/flannel-io/flannel:"):
					return []byte(`{"status": {"id": "sha256:` + strings.Repeat("99", 32) + `", "repoDigests": ["ghcr.io/flannel-io/flannel@` + flannel + `"]}}`), nil
				case vm == "worker-b" && cmd == "sudo ctr -n k8s.io content get "+flannel:
					return []byte(`{"mediaType": "application/vnd.oci.image.manifest.v1+json", "config": {"digest": "sha256:` + strings.Repeat("99", 32) + `"}}`), nil
				}
				return nil, nil
			}
		}, "on another node"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newBuildHost(t)
			writeImages(t, l.e.StateDir, "")
			tc.change(l.tl)
			forUp(t, sshKeys, upPhase{"images", imagesPhase})
			if err := l.up(); err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("up: %v", err)
			}
			if _, err := os.Stat(filepath.Join(l.e.StateDir, "builds", testBuild, "images.json")); err == nil {
				t.Error("images.json written")
			}
		})
	}
}

func TestRepoDigest(t *testing.T) {
	d := "@sha256:" + strings.Repeat("3c", 32)
	for ref, want := range map[string]string{
		"ghcr.io/kamailio/kamailio-ci:6.1.6" + d: "ghcr.io/kamailio/kamailio-ci" + d,
		"registry.lab:5000/kamailio:6.1" + d:     "registry.lab:5000/kamailio" + d,
		"registry.lab:5000/kamailio" + d:         "registry.lab:5000/kamailio" + d,
		"kamailio" + d:                           "kamailio" + d,
		"kamailio:6.1":                           "",
		"kamailio@sha256:x":                      "",
	} {
		if got, err := RepoDigest(ref); got != want || (err == nil) != (want != "") {
			t.Errorf("RepoDigest(%q) = %q, %v; want %q", ref, got, err, want)
		}
	}
}

// A build's images.json reads back as imagesPhase writes it, and only as
// the file of that build.
func TestReadBuildImages(t *testing.T) {
	state := t.TempDir()
	refs := []lab.ImageRef{{Name: "rtpengine", Ref: "localhost/dra-voip/rtpengine:mr26.0.1.30", Kind: "archive", Target: lab.RoleWorker},
		{Name: "kamailio", Ref: "ghcr.io/kamailio/kamailio-ci:6.1.6", Kind: "registry", Target: lab.RoleControlPlane}}
	for id, f := range map[string]buildImages{"b1": {1, "b1", refs}, "b2": {1, "b1", refs}, "b3": {2, "b3", refs}} {
		if err := os.MkdirAll(buildDir(state, id), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := lab.WriteRecord(filepath.Join(buildDir(state, id), "images.json"), f); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := ReadBuildImages(state, "b1"); err != nil || !slices.EqualFunc(got, refs, func(a, b lab.ImageRef) bool { return a.Name == b.Name && a.Kind == b.Kind }) {
		t.Errorf("ReadBuildImages(b1) = %+v, %v, want %+v", got, err, refs)
	}
	for _, id := range []string{"b2", "b3", "b4"} {
		if _, err := ReadBuildImages(state, id); err == nil {
			t.Errorf("ReadBuildImages(%s) = nil error, want one: another build's file, schema 2 or no file", id)
		}
	}
}
