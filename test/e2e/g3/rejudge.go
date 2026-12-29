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

package g3

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Rejudge judges the run in dir with case id's judge and writes its
// verdict.json. What the runner observed itself is in the run's run.json,
// with the counts that g3-kamailio-guards is judged from. A run.json
// that cannot be read or has no observations voids the run. So does one
// that is missing or does not say how the driver ended, unless the run was
// made on kind without the runner. A run on the G2 path is void without the
// counts. A dir without the name of the run's variant is an error.
func Rejudge(id, dir string) (g1.VariantRun, error) {
	var r g1.VariantRun
	dir, err := filepath.Abs(dir)
	if err != nil {
		return r, err
	}
	var run struct {
		Variant      string
		Environment  string
		Purpose      runjson.Purpose
		G2           *runjson.G2
		Observations []g1.Observation
	}
	err = readJSON(filepath.Join(dir, "run.json"), &run)
	// hack/demo/demo.sh leaves modules-before.txt, on kind only.
	kind := run.Environment == "kind" || exists(dir, "modules-before.txt")
	runner := !kind || exists(dir, "driver.log") || exists(dir, "record")
	// Some judges choose the variant by the directory's name.
	if name := filepath.Base(dir); run.Variant != "" && run.Variant != name {
		return r, fmt.Errorf("%s has a run of variant %q, not %q", dir, run.Variant, name)
	}
	r.Purpose, r.Variant = run.Purpose, runjson.Variant(filepath.Base(dir))
	g2 := run.G2 != nil || exists(dir, "record", "g2")
	for _, o := range run.Observations {
		if strings.HasPrefix(o.Kind, "g3-") && (o.Kind != guardsKind || !g2) {
			r.Observations = append(r.Observations, o)
		}
	}
	ended := slices.ContainsFunc(r.Observations, func(o g1.Observation) bool {
		return o.Kind == "g3-driver" || o.Kind == "g3-setup" && o.Result != "holds"
	})
	switch {
	case errors.Is(err, fs.ErrNotExist) && !runner:
		err = nil
	case err == nil && len(run.Observations) == 0:
		err = errors.New("run.json has no observations")
	case err == nil && runner && !ended:
		err = errors.New("run.json does not say how the driver ended")
	}
	if err != nil {
		r.Observations = append(r.Observations, held("g3-record", "", err))
	}
	if g2 {
		r.Observations = append(r.Observations, g1.KamailioGuards(guardsKind, run.G2))
	}
	err = r.JudgeFiles(id, dir, dir, judgeOf(id, r))
	return r, err
}

func exists(path ...string) bool {
	_, err := os.Stat(filepath.Join(path...))
	return err == nil
}
