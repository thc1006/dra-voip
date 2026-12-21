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

package g0a

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
)

// ImageRecords is where hack/build-images.sh leaves the build record of
// each image, relative to the working directory.
var ImageRecords = "_output/images"

// runImage is an image a run uses. We build the ours; pkg names the main
// package of one we build from Debian packages alone.
type runImage struct {
	name, ref string
	ours      bool
	pkg       string
}

// runImages are the images of a run in the order it resolves them.
var runImages = []runImage{{"rtpengine", RTPengineImage, true, ""}, {"kamailio", kamailiocfg.Image, false, ""}, {"pjsua", PjsuaImage, true, ""}}

// M01Images are the name and reference of each image an m01 run uses.
func M01Images() []Image {
	var out []Image
	for _, im := range runImages {
		out = append(out, Image{Name: im.name, Ref: im.ref})
	}
	return out
}

// nftHelperImage is the image a port-block run adds.
var nftHelperImage = runImage{"nft-helper", NftHelperImage, true, "nftables"}

// runImages are the images of this run.
func (r *runner) runImages() []runImage {
	if r.d.nft {
		return append(slices.Clone(runImages), nftHelperImage)
	}
	return runImages
}

// inputsDir is where our images keep what they were built from.
const inputsDir = "/usr/share/dra-voip/build-inputs"

// recordBuildInputs records the images of the run with their labels, and
// copies the build inputs of ours to images/<name>/ in the run directory.
// A build record that is not of the image the run uses is a problem of
// the run, which goes on.
func (r *runner) recordBuildInputs(ctx context.Context) error {
	for _, im := range r.runImages() {
		id, err := containers.NormalizeImageID(r.images[im.ref])
		if err != nil {
			return err
		}
		rec := Image{Name: im.name, Ref: im.ref, ID: id}
		if im.ours {
			if rec.Labels, err = r.rt.ImageLabels(ctx, r.images[im.ref]); err != nil {
				return err
			}
			if err := r.copyInputs(ctx, im.name, im.ref, rec.Labels); err != nil {
				return fmt.Errorf("build inputs of %s: %w", im.ref, err)
			}
			if p := recordProblem(r.d.records, im.name, im.ref, id); p != "" {
				r.problem(p)
			}
		}
		r.rec.Setup.Images = append(r.rec.Setup.Images, rec)
	}
	return nil
}

// inputLabels are the build inputs a label pins by hash, and those labels:
// the patch to pjproject and our own main of pjsua.
var inputLabels = []struct{ file, label string }{
	{"flush-patch.txt", "dra-voip.upstream.patch.sha256"},
	{"jbmain.c", "dra-voip.pjsua.main.sha256"},
}

// copyInputs copies the build inputs out of image ref and checks each
// input inputLabels names against its label.
func (r *runner) copyInputs(ctx context.Context, name, ref string, labels map[string]string) error {
	s := containers.Spec{Name: containerName(r.t, "inputs-"+name), Image: ref, Labels: r.labels,
		Args: []string{"tar", "-C", inputsDir, "-cf", "-", "."}}
	out, err := r.runToEnd(ctx, s)
	files, terr := untar(out)
	if err = errors.Join(err, terr); err != nil {
		return fmt.Errorf("%s: %w", s.Name, err)
	}
	for _, p := range inputLabels {
		if want := labels[p.label]; want != "" {
			if got := fmt.Sprintf("%x", sha256.Sum256(files[p.file])); got != want {
				return fmt.Errorf("%s has sha256 %s, its label %s %s", p.file, got, p.label, want)
			}
		}
	}
	dir := filepath.Join(r.dir, "images", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for f, b := range files {
		if err := os.WriteFile(filepath.Join(dir, f), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// runToEnd runs s to its end and removes it, recorded first so that down
// stops and removes it if the client is killed.
func (r *runner) runToEnd(ctx context.Context, s containers.Spec) ([]byte, error) {
	if err := r.room(); err != nil {
		return nil, err
	}
	r.containers = append(r.containers, s.Name)
	out, err := r.rt.Run(ctx, r.byID(s))
	if ctx.Err() == nil {
		if label, lerr := r.rt.Label(ctx, s.Name, runLabel); lerr == nil && label == r.runID && r.rt.Remove(ctx, s.Name) == nil {
			r.containers = slices.DeleteFunc(r.containers, func(n string) bool { return n == s.Name })
		}
	}
	return out, err
}

var inputName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// untar returns the files of a tar of one directory, refusing any other
// entry. Data after the archive's end, such as stderr, is ignored.
func untar(b []byte) (map[string][]byte, error) {
	files := map[string][]byte{}
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return files, nil
		}
		if err != nil {
			return nil, err
		}
		name := strings.TrimPrefix(h.Name, "./")
		switch {
		case name == "" && h.Typeflag == tar.TypeDir:
		case !inputName.MatchString(name) || h.Typeflag != tar.TypeReg || h.Size > 16<<20:
			return nil, fmt.Errorf("unexpected tar entry %q", h.Name)
		default:
			if files[name], err = io.ReadAll(tr); err != nil {
				return nil, err
			}
		}
	}
}

// recordProblem says how the build record of our image name differs from
// image ref with ID id, or is "" if it does not.
func recordProblem(records, name, ref, id string) string {
	path := filepath.Join(records, name+".json")
	var rec struct{ Image, ImageID string }
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &rec)
	}
	want, _ := containers.NormalizeImageID(id)
	got, nerr := containers.NormalizeImageID(rec.ImageID)
	switch {
	case err != nil:
		return fmt.Sprintf("image %s: no build record: %v", ref, err)
	case rec.Image != ref:
		return fmt.Sprintf("image %s: build record %s is of %s", ref, path, rec.Image)
	case nerr != nil:
		return fmt.Sprintf("image %s: build record %s: %v", ref, path, nerr)
	case got != want:
		return fmt.Sprintf("image %s: build record %s has ID %s, the run used %s, built after it", ref, path, got, want)
	}
	return ""
}

// problem records what went wrong without stopping the run.
func (r *runner) problem(p string) {
	r.logf("problem: %s", p)
	r.rec.Problems = append(r.rec.Problems, p)
}
