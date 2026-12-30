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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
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
	nameRE    = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)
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

// keepArchive copies an archive of the images directory into dir if it
// has its SHA-256, and returns the copy's path. A copy, not a link: scp
// over the archive would change a link too.
func keepArchive(stateDir, dir string, r lab.ImageRef) (string, error) {
	src := filepath.Join(imagesDir(stateDir), r.Archive)
	b, err := os.ReadFile(src)
	if err != nil {
		return "", err
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(b)); got != r.ArchiveSHA256 {
		return "", fmt.Errorf("%s has SHA-256 %s, not the pinned %s", src, got, r.ArchiveSHA256)
	}
	p := filepath.Join(dir, r.Archive)
	return p, WriteFile(p, b)
}

// PushImages copies each image archive, checked on the lab host first, to
// every VM of its target and loads it: ctr into containerd's k8s.io
// namespace on the workers, rootful podman on the UA VMs. The loaded
// image's ID must be the config digest. Each ref comes back with the
// repo digests the node lists, none for an archive. Archives are kept
// in the pending build's images directory, which down leaves, and staged
// in its push directory, which down cleans up.
func PushImages(ctx context.Context, e Env, refs []lab.ImageRef) ([]lab.ImageRef, error) {
	s, err := LoadState(e.StateDir)
	if err != nil {
		return nil, err
	}
	if s.Pending == nil {
		return nil, errors.New("no pending lab build to load images for")
	}
	keep, stage := filepath.Join(s.Pending.dir(), "images"), filepath.Join(s.Pending.dir(), "push")
	if err := errors.Join(os.MkdirAll(keep, 0o700), os.MkdirAll(stage, 0o700)); err != nil {
		return nil, err
	}
	var out []lab.ImageRef
	for _, r := range refs {
		r, err := pushImage(ctx, e, r, keep, stage)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

func pushImage(ctx context.Context, e Env, r lab.ImageRef, keep, root string) (lab.ImageRef, error) {
	src, err := keepArchive(e.StateDir, keep, r)
	if err != nil {
		return r, err
	}
	stage, err := os.MkdirTemp(root, "image-")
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

// buildImages is a build's images.json: the images it loaded from
// archives and those pulled from registries.
type buildImages struct {
	Schema  int            `json:"schema"`
	BuildID string         `json:"buildID"`
	Images  []lab.ImageRef `json:"images"`
}

// ReadBuildImages reads the images.json of build id in stateDir, as
// imagesPhase writes it.
func ReadBuildImages(stateDir, id string) ([]lab.ImageRef, error) {
	path := filepath.Join(buildDir(stateDir, id), "images.json")
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f buildImages
	if err := decodeStrict(b, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if f.Schema != 1 || f.BuildID != id {
		return nil, fmt.Errorf("%s: schema %d of build %q, want schema 1 of build %s", path, f.Schema, f.BuildID, id)
	}
	return f.Images, nil
}

// imagesPhase loads the media images of images.json into the VMs, checks
// the images pulled from registries, and writes the build's images.json
// with all of them.
func imagesPhase(ctx context.Context, u *upRun) error {
	refs, err := ReadImages(filepath.Join(imagesDir(u.e.StateDir), "images.json"))
	if err != nil {
		return err
	}
	if u.rec.Images, err = PushImages(ctx, u.e, refs); err != nil {
		return err
	}
	pulled, err := registryImages(ctx, u.e)
	if err != nil {
		return err
	}
	u.rec.Images = append(u.rec.Images, pulled...)
	// The checks at run time read this list.
	return lab.WriteRecord(filepath.Join(u.a.dir(), "images.json"), buildImages{1, u.rec.BuildID, u.rec.Images})
}

// Media types of an image index and of a single image manifest, OCI and
// Docker.
var (
	indexTypes    = []string{"application/vnd.oci.image.index.v1+json", "application/vnd.docker.distribution.manifest.list.v2+json"}
	manifestTypes = []string{"application/vnd.oci.image.manifest.v1+json", "application/vnd.docker.distribution.manifest.v2+json"}
)

// RepoDigest is the repo digest ref, an image pinned by digest, has
// once pulled: its name without the tag, then the digest.
func RepoDigest(ref string) (string, error) {
	repo, digest, ok := strings.Cut(ref, "@")
	if !ok || !digestRE.MatchString(digest) {
		return "", fmt.Errorf("image %s is not pinned by digest", ref)
	}
	if i := strings.LastIndex(repo, ":"); i > strings.LastIndex(repo, "/") {
		repo = repo[:i]
	}
	return repo + "@" + digest, nil
}

// registryImage reads the three digests of a pulled image on vm, pulling
// it first if pull is set. ref is pinned by digest, which repoDigests
// must hold. If that digest is an index, its linux/amd64 manifest is
// taken; the manifest's config digest must be the CRI image ID. Each
// digest is of a different object and is never turned into another.
func registryImage(ctx context.Context, e Env, vm lab.VM, name, ref string, pull bool) (lab.ImageRef, error) {
	repoDigest, err := RepoDigest(ref)
	if err != nil {
		return lab.ImageRef{}, err
	}
	_, digest, _ := strings.Cut(ref, "@")
	if pull {
		if _, err := e.onVM(ctx, vm, "sudo", "crictl", "pull", ref); err != nil {
			return lab.ImageRef{}, err
		}
	}
	img, err := inspectImage(ctx, e, vm, ref)
	if err != nil {
		return lab.ImageRef{}, err
	}
	r := lab.ImageRef{Name: name, Ref: ref, Kind: "registry", ConfigDigest: img.ID, RepoDigests: img.RepoDigests}
	if !slices.Contains(img.RepoDigests, repoDigest) {
		return r, fmt.Errorf("%s lists repo digests %q, without %s", ref, img.RepoDigests, repoDigest)
	}
	top, err := content(ctx, e, vm, digest)
	if err != nil {
		return r, err
	}
	manifest := top
	switch {
	case slices.Contains(indexTypes, top.MediaType):
		r.IndexDigest = digest
		i := slices.IndexFunc(top.Manifests, func(m contentDesc) bool { return m.Platform.OS == "linux" && m.Platform.Architecture == "amd64" })
		if i < 0 {
			return r, fmt.Errorf("index %s has no linux/amd64 manifest", digest)
		}
		r.ManifestDigest = top.Manifests[i].Digest
		if manifest, err = content(ctx, e, vm, r.ManifestDigest); err != nil {
			return r, err
		}
	case slices.Contains(manifestTypes, top.MediaType):
		r.ManifestDigest = digest
	default:
		return r, fmt.Errorf("%s is of media type %q", digest, top.MediaType)
	}
	if manifest.Config.Digest != img.ID {
		return r, fmt.Errorf("manifest %s has config %s, but the CRI image ID of %s is %s", r.ManifestDigest, manifest.Config.Digest, ref, img.ID)
	}
	return r, nil
}

type contentDesc struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Platform  struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
	} `json:"platform"`
}

type contentBlob struct {
	MediaType string        `json:"mediaType"`
	Manifests []contentDesc `json:"manifests"`
	Config    contentDesc   `json:"config"`
}

// content reads an index or manifest from containerd's content store.
func content(ctx context.Context, e Env, vm lab.VM, digest string) (contentBlob, error) {
	if !digestRE.MatchString(digest) {
		return contentBlob{}, fmt.Errorf("digest %q", digest)
	}
	b, err := e.onVM(ctx, vm, "sudo", "ctr", "-n", "k8s.io", "content", "get", digest)
	if err != nil {
		return contentBlob{}, err
	}
	var c contentBlob
	if err := json.Unmarshal(b, &c); err != nil {
		return contentBlob{}, fmt.Errorf("content %s: %w", digest, err)
	}
	return c, nil
}

// registryImages pulls Kamailio by digest on cp, so that a run needs no
// registry, and checks the images kubelet pulled for flannel on every
// node, which must agree.
func registryImages(ctx context.Context, e Env) ([]lab.ImageRef, error) {
	v := versions()
	var out []lab.ImageRef
	for _, im := range []struct {
		name, ref string
		pull      bool
	}{{"kamailio", kamailiocfg.Image, true}, {"flannel", v.FlannelImage, false}, {"flannel-cni-plugin", v.FlannelCNIImage, false}} {
		var first *lab.ImageRef
		for _, vm := range e.Lab.VMs {
			if vm.Role == lab.RoleUA || im.pull && vm.Role != lab.RoleControlPlane {
				continue
			}
			r, err := registryImage(ctx, e, vm, im.name, im.ref, im.pull)
			if err != nil {
				return nil, fmt.Errorf("image %s on %s: %w", im.name, vm.Name, err)
			}
			if first == nil {
				r.Target = vm.Role
				if !im.pull {
					r.Target = "" // every node
				}
				first = &r
			} else if r.ConfigDigest != first.ConfigDigest || r.ManifestDigest != first.ManifestDigest {
				return nil, fmt.Errorf("image %s on %s is %s, on another node %s", im.name, vm.Name, r.ConfigDigest, first.ConfigDigest)
			}
		}
		out = append(out, *first)
	}
	return out, nil
}
