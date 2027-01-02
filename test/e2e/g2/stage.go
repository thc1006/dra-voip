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

package g2

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// StageJudgment is path-stage-commit of r, the formal run that g2path.sh
// wrote to dir: void unless the stage is of the commit that r's g0run was
// built from without uncommitted changes.
func StageJudgment(dir string, r runjson.Run) runjson.Judgment {
	j := runjson.Judgment{ID: "path-stage-commit", Kind: "path", Result: "holds", EvidenceFrom: &r.Start, EvidenceTo: &r.End}
	b, err := os.ReadFile(filepath.Join(dir, "commit"))
	if c := strings.TrimSpace(string(b)); err == nil && (r.Commits.TestDirty || c != string(r.Commits.Test)) {
		err = fmt.Errorf("the stage is of commit %q, g0run of %q, uncommitted changes: %t", c, r.Commits.Test, r.Commits.TestDirty)
	}
	if err != nil {
		j.Result, j.Reasons = "void", []runjson.Reason{reason("observation-requirement/path-stage-commit", err)}
	}
	return j
}
