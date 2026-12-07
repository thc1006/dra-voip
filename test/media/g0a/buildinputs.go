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
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
)

// ImageRecords is where hack/build-images.sh leaves the build record of
// each image, relative to the working directory.
var ImageRecords = "_output/images"

// runImages are the images of a run in the order it resolves them; we
// build the ours.
var runImages = []struct {
	name, ref string
	ours      bool
}{{"rtpengine", RTPengineImage, true}, {"kamailio", kamailiocfg.Image, false}, {"pjsua", PjsuaImage, true}}

// recordBuildInputs records the images of the run, with the labels of
// ours. A build record that is not of the image the run uses is a problem
// of the run, which goes on.
func (r *runner) recordBuildInputs(ctx context.Context) error {
	for _, im := range runImages {
		id, err := containers.NormalizeImageID(r.images[im.ref])
		if err != nil {
			return err
		}
		rec := Image{Name: im.name, Ref: im.ref, ID: id}
		if im.ours {
			if rec.Labels, err = r.rt.ImageLabels(ctx, r.images[im.ref]); err != nil {
				return err
			}
			if p := recordProblem(r.d.records, im.name, im.ref, id); p != "" {
				r.problem(p)
			}
		}
		r.rec.Setup.Images = append(r.rec.Setup.Images, rec)
	}
	return nil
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
