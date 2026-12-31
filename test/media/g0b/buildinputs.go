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

package g0b

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/thc1006/dra-voip/test/media/g0a"
)

// inputsPrefix is where our images keep what they were built from, as a
// layer names it.
const inputsPrefix = "usr/share/dra-voip/build-inputs/"

// labelsFile holds the labels of an image the build loaded from an
// archive, next to its build inputs.
const labelsFile = "labels.json"

// copyBuildInputs copies the build inputs and the labels of each image
// the build loaded from an archive to dir/images/<name>/. It reads the
// build's own copy of the archive: the state directory's may be newer.
func copyBuildInputs(d Deps, dir string) error {
	for _, im := range d.Build.Images {
		if im.Kind != "archive" {
			continue
		}
		labels, inputs, err := archiveImage(buildFile(d, filepath.Join("images", im.Archive)), im.ConfigDigest)
		if err != nil {
			return fmt.Errorf("image %s: %w", im.Name, err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "images", im.Name), 0o700); err != nil {
			return err
		}
		if inputs[labelsFile], err = json.Marshal(labels); err != nil {
			return err
		}
		for f, b := range inputs {
			if err := os.WriteFile(filepath.Join(dir, "images", im.Name, f), b, 0o600); err != nil {
				return err
			}
		}
	}
	return nil
}

// buildImages are the images the build loaded, with the labels the run
// copied to dir of those from an archive.
func buildImages(d Deps, dir string) ([]g0a.Image, error) {
	var out []g0a.Image
	for _, im := range d.Build.Images {
		rec := g0a.Image{Name: im.Name, Ref: im.Ref, ID: im.ConfigDigest}
		b, err := os.ReadFile(filepath.Join(dir, "images", im.Name, labelsFile))
		switch {
		case im.Kind != "archive" || errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return nil, err
		default:
			if err := json.Unmarshal(b, &rec.Labels); err != nil {
				return nil, fmt.Errorf("image %s: %w", im.Name, err)
			}
		}
		out = append(out, rec)
	}
	return out, nil
}

// archiveImage reads the docker archive at name of the image whose config
// has digest: its labels, and each file under inputsPrefix as the last
// layer that holds it has it.
func archiveImage(name, digest string) (map[string]string, map[string][]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = f.Close() }() // read-only
	var manifest, config []byte
	layers := map[string]map[string][]byte{}
	tr := tar.NewReader(f)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		switch {
		case h.Typeflag != tar.TypeReg:
		case h.Name == "manifest.json":
			manifest, err = io.ReadAll(tr)
		case h.Name == strings.TrimPrefix(digest, "sha256:")+".json":
			config, err = io.ReadAll(tr)
		case strings.HasSuffix(h.Name, ".tar"):
			layers[h.Name], err = layerInputs(tr)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", h.Name, err)
		}
	}
	if config == nil || "sha256:"+sha(config) != digest {
		return nil, nil, fmt.Errorf("%s has no config %s", name, digest)
	}
	var m []struct {
		Config string
		Layers []string
	}
	var c struct {
		Config struct{ Labels map[string]string }
	}
	if err := errors.Join(json.Unmarshal(manifest, &m), json.Unmarshal(config, &c)); err != nil {
		return nil, nil, err
	}
	if len(m) != 1 || m[0].Config != strings.TrimPrefix(digest, "sha256:")+".json" {
		return nil, nil, fmt.Errorf("the manifest of %s is not of config %s", name, digest)
	}
	inputs := map[string][]byte{}
	for _, l := range m[0].Layers {
		maps.Copy(inputs, layers[l])
	}
	return c.Config.Labels, inputs, nil
}

// wrapperInput names the pjsua wrapper among the build inputs: the
// wrapper settings a run gives the callee rest on it.
const wrapperInput = "pjsua-wrapper"

// layerInputs returns the files directly under inputsPrefix in the layer
// tar r, and the pjsua wrapper as wrapperInput.
func layerInputs(r io.Reader) (map[string][]byte, error) {
	out := map[string][]byte{}
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		name := strings.TrimPrefix(h.Name, "./")
		base, ok := strings.CutPrefix(name, inputsPrefix)
		if name == "usr/local/bin/pjsua-wrapper" {
			base, ok = wrapperInput, true
		}
		if !ok || h.Typeflag != tar.TypeReg || base == "" || strings.Contains(base, "/") {
			continue
		}
		if out[base], err = io.ReadAll(tr); err != nil {
			return nil, err
		}
	}
}
