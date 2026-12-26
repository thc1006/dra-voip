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
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Rejudge judges the run in dir with case id's judge and writes its
// verdict.json. What the runner observed itself is in the run's run.json,
// with the counts that g3-kamailio-guards is judged from. A run of the
// runner without a readable run.json is void, and so is one on the G2 path
// without the counts. A script's run has neither run.json nor driver.log,
// which the runner makes first.
func Rejudge(id, dir string) (g1.VariantRun, error) {
	var run struct {
		G2           *runjson.G2
		Observations []g1.Observation
	}
	err := readJSON(filepath.Join(dir, "run.json"), &run)
	var r g1.VariantRun
	for _, o := range run.Observations {
		if strings.HasPrefix(o.Kind, "g3-") && o.Kind != guardsKind {
			r.Observations = append(r.Observations, o)
		}
	}
	_, noG2 := os.Stat(filepath.Join(dir, "record", "g2"))
	_, noLog := os.Stat(filepath.Join(dir, "driver.log"))
	switch {
	case err != nil && (noLog == nil || !errors.Is(err, fs.ErrNotExist)):
		r.Observations = append(r.Observations, held("g3-record", "", err))
	case run.G2 != nil:
		r.Observations = append(r.Observations, guards(run.G2))
	case noG2 == nil:
		r.Observations = append(r.Observations, guards(&runjson.G2{}))
	}
	err = r.JudgeFiles(id, dir, dir, judgeOf(id, r))
	return r, err
}
