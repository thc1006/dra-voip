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
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Judges judge a G3 case, by its ID, from the files its run left in a
// directory.
var Judges = map[string]func(dir string) ([]g1.Observation, error){
	"D03":     D03,
	"D08":     D08,
	"D12":     D12,
	"D13":     D13,
	"D14":     D14,
	"F01":     F01,
	"F02":     F02,
	"F03":     F03,
	"F04":     F04,
	"T01":     T01,
	"UPGRADE": JudgeUpgrade,
	"X03":     X03,
}

// Judge adds to r the observations of caseID's judge on the files in dir,
// sets r's verdict from all of r's observations, and writes them and the
// verdict to out/verdict.json. A missing or unreadable file leaves
// nothing to judge, which voids the run.
func Judge(r *g1.VariantRun, caseID, dir, out string) error {
	obs, err := Judges[caseID](dir)
	if err != nil {
		kind := strings.ToLower(caseID) + "-evidence"
		obs = []g1.Observation{{Kind: kind, Result: "void", Reasons: []runjson.Reason{runjson.Reason("observation-requirement/" + kind + ": " + err.Error())}}}
	}
	r.Observations = append(r.Observations, obs...)
	r.Judge()
	b, err := json.MarshalIndent(struct {
		Case         string           `json:"case"`
		Observations []g1.Observation `json:"observations"`
		Verdict      *runjson.Verdict `json:"verdict"`
	}{caseID, r.Observations, r.Verdict}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(out, "verdict.json"), append(b, '\n'), 0o644)
}
