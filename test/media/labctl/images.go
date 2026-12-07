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
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// imagesFile is images.json, written next to the image archives before
// labctl runs.
type imagesFile struct {
	Schema int          `json:"schema"`
	Commit string       `json:"commit"`
	Images []imageEntry `json:"images"`
}

type imageEntry struct {
	Name          string `json:"name"`
	Ref           string `json:"ref"`
	Kind          string `json:"kind"`
	ConfigDigest  string `json:"configDigest"`
	Archive       string `json:"archive"`
	ArchiveSHA256 string `json:"archiveSHA256"`
	Target        string `json:"target"`
}

var (
	digestRE  = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	archiveRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*\.tar$`)
	nameRE    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
)

// imagesDir holds images.json and the image archives.
func imagesDir(stateDir string) string { return filepath.Join(stateDir, "images") }

// ReadImages reads images.json. Every image is an archive for the workers
// or the UA VMs, named by its config digest, which is podman's image ID
// and CRI's ImageId; Archive is a file name next to images.json.
func ReadImages(path string) ([]lab.ImageRef, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f imagesFile
	if err := decodeStrict(b, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if f.Schema != 2 || !commitRE.MatchString(f.Commit) || len(f.Images) == 0 {
		return nil, fmt.Errorf("%s: schema %d, commit %q and %d images, want schema 2, a full commit and images", path, f.Schema, f.Commit, len(f.Images))
	}
	var refs []lab.ImageRef
	for _, im := range f.Images {
		target := lab.Role(im.Target)
		switch {
		case !nameRE.MatchString(im.Name) || im.Ref == "":
			return nil, fmt.Errorf("%s: image %q with ref %q", path, im.Name, im.Ref)
		case im.Kind != "archive":
			return nil, fmt.Errorf("%s: image %s is of kind %q, not archive", path, im.Name, im.Kind)
		case !digestRE.MatchString(im.ConfigDigest):
			return nil, fmt.Errorf("%s: image %s has config digest %q, not sha256: and 64 hex digits", path, im.Name, im.ConfigDigest)
		case !archiveRE.MatchString(im.Archive) || !commitRE.MatchString(im.ArchiveSHA256):
			return nil, fmt.Errorf("%s: image %s has archive %q with SHA-256 %q", path, im.Name, im.Archive, im.ArchiveSHA256)
		case target != lab.RoleWorker && target != lab.RoleUA:
			return nil, fmt.Errorf("%s: image %s is for %q, not worker or ua", path, im.Name, im.Target)
		}
		refs = append(refs, lab.ImageRef{Name: im.Name, Ref: im.Ref, Kind: im.Kind, ConfigDigest: im.ConfigDigest,
			Archive: im.Archive, ArchiveSHA256: im.ArchiveSHA256, Target: target})
	}
	return refs, nil
}

// checkArchive checks an archive in the images directory against its
// SHA-256 before it leaves the lab host.
func checkArchive(stateDir string, r lab.ImageRef) (string, error) {
	p := filepath.Join(imagesDir(stateDir), r.Archive)
	return p, checkSHA256(p, r.ArchiveSHA256)
}

// PushImages copies each image archive, checked on the lab host first, to
// every VM of its target and loads it: ctr into containerd's k8s.io
// namespace on the workers, rootful podman on the UA VMs. The loaded
// image's ID must be the config digest. Each ref comes back with the
// repo digests the node lists, none for an archive.
func PushImages(ctx context.Context, e Env, refs []lab.ImageRef) ([]lab.ImageRef, error) {
	var out []lab.ImageRef
	for _, r := range refs {
		r, err := pushImage(ctx, e, r)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

func pushImage(ctx context.Context, e Env, r lab.ImageRef) (lab.ImageRef, error) {
	src, err := checkArchive(e.StateDir, r)
	if err != nil {
		return r, err
	}
	stage, err := os.MkdirTemp(imagesDir(e.StateDir), ".push-")
	if err != nil {
		return r, err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	// A link, not a copy: archives are large and on the same file system.
	if err := os.Link(src, filepath.Join(stage, r.Archive)); err != nil {
		return r, err
	}
	for _, vm := range e.Lab.VMs {
		if vm.Role != r.Target {
			continue
		}
		if r.RepoDigests, err = loadImage(ctx, e, vm, r, stage); err != nil {
			return r, fmt.Errorf("image %s on %s: %w", r.Name, vm.Name, err)
		}
	}
	return r, nil
}

func loadImage(ctx context.Context, e Env, vm lab.VM, r lab.ImageRef, stage string) ([]string, error) {
	remote := "/var/lib/dravoip/runs/image-" + r.Name
	if _, err := lab.PushFiles(ctx, e.Exec, e.SSH, vm.Mgmt, stage, remote); err != nil {
		return nil, err
	}
	tar := remote + "/" + r.Archive
	var id string
	var repo []string
	if r.Target == lab.RoleUA {
		if _, err := e.onVM(ctx, vm, "sudo", "podman", "load", "-i", tar); err != nil {
			return nil, err
		}
		b, err := e.onVM(ctx, vm, "sudo", "podman", "image", "inspect", "--format", "{{.Id}}", r.Ref)
		if err != nil {
			return nil, err
		}
		id = "sha256:" + strings.TrimSpace(string(b))
	} else {
		if _, err := e.onVM(ctx, vm, "sudo", "ctr", "-n", "k8s.io", "images", "import", tar); err != nil {
			return nil, err
		}
		img, err := inspectImage(ctx, e, vm, r.Ref)
		if err != nil {
			return nil, err
		}
		id, repo = img.ID, img.RepoDigests
	}
	if id != r.ConfigDigest {
		return nil, fmt.Errorf("loaded with ID %s, not the config digest %s", id, r.ConfigDigest)
	}
	if _, err := e.onVM(ctx, vm, "rm", "-r", "--", remote); err != nil {
		return nil, err
	}
	return repo, nil
}

func inspectImage(ctx context.Context, e Env, vm lab.VM, ref string) (criImage, error) {
	b, err := e.onVM(ctx, vm, "sudo", "crictl", "inspecti", "-o", "json", ref)
	if err != nil {
		return criImage{}, err
	}
	var v struct {
		Status criImage `json:"status"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return criImage{}, fmt.Errorf("crictl inspecti %s: %w", ref, err)
	}
	return v.Status, nil
}

// imagesPhase loads the media images of images.json into the VMs.
func imagesPhase(ctx context.Context, u *upRun) error {
	refs, err := ReadImages(filepath.Join(imagesDir(u.e.StateDir), "images.json"))
	if err != nil {
		return err
	}
	u.rec.Images, err = PushImages(ctx, u.e, refs)
	return err
}
