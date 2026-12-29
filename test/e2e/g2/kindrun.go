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
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// kindRun is the run.json of a run on kind, with the blocks that Seed drew.
type kindRun struct {
	Case        string                `json:"case"`
	Purpose     runjson.Purpose       `json:"purpose"`
	Environment runjson.Environment   `json:"environment"`
	Seed        uint64                `json:"seed"`
	Commit      runjson.Commit        `json:"commit"`
	Blocks      []v1alpha1.BlockEntry `json:"blocks"`
}

// WriteKindRun writes dir/record/run.json of the script name's run at commit,
// with the blocks of dir/manifests.yaml, which seed drew. A run.json in dir
// itself would make the judges take the run for one of the lab.
func WriteKindRun(dir, name string, seed uint64, commit string) error {
	b, err := os.ReadFile(filepath.Join(dir, "manifests.yaml"))
	if err != nil {
		return err
	}
	eos, err := manifestRecords(b)
	if err != nil {
		return err
	}
	r := kindRun{Case: name, Purpose: "check", Environment: "kind", Seed: seed, Commit: runjson.Commit(commit)}
	for _, eo := range eos {
		r.Blocks = append(r.Blocks, eo.Spec.Blocks...)
	}
	if len(r.Blocks) == 0 {
		return errors.New("manifests.yaml has no block")
	}
	b, err = json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	record := filepath.Join(dir, "record")
	if err := os.MkdirAll(record, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(record, "run.json"), append(b, '\n'), 0o644)
}
