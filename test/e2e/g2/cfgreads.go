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
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// cfgReads is where a lab run keeps the settings of g2.cfg read back.
const cfgReads = "record/g2/cfg-reads.json"

// WriteCfgReads writes cfgReads of the lab run in dir from what lib.sh's
// g2_config kept there. Its error says which settings were not read.
func WriteCfgReads(dir string) error {
	reads, unread := g0a.G2CfgReads(dir)
	b, err := json.MarshalIndent(reads, "", "  ")
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, cfgReads), append(b, '\n'), 0o644)
	}
	return errors.Join(unread, err)
}

// CheckCfgReads returns why cfgReads of the lab run in dir does not have
// each setting of g2.cfg at the start and at the end.
func CheckCfgReads(dir string) error {
	var got []runjson.CfgRead
	err := ReadJSON(dir, cfgReads, &got)
	want, unread := g0a.G2CfgReads(dir)
	if err := errors.Join(err, unread); err != nil {
		return errors.New(g0a.MaskText(dir, err.Error()))
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("%s is not what Kamailio answered", cfgReads)
	}
	// An empty g2.cfg has no setting to miss.
	for _, at := range []runjson.CfgReadAt{"start", "end"} {
		for _, key := range g0a.ReadableCfg {
			if !slices.ContainsFunc(got, func(r runjson.CfgRead) bool { return r.At == at && r.Group+"."+r.Name == key }) {
				return fmt.Errorf("%s lacks %s at the %s", cfgReads, key, at)
			}
		}
	}
	return nil
}

// judgeCfgReads judges j by CheckCfgReads on the path run in dir, which
// voids it, and returns cfgReads copied to call/g2 if there is one.
func judgeCfgReads(j *runjson.Judgment, dir, call string) ([]runjson.File, error) {
	if err := CheckCfgReads(dir); err != nil {
		j.Result, j.Reasons = "void", []runjson.Reason{reason("observation-requirement/"+string(j.ID), err)}
	}
	b, err := os.ReadFile(filepath.Join(dir, cfgReads))
	if err != nil {
		return nil, nil
	}
	f, err := keep(call, pathFile{"g2-cfg-reads", "harness-log", cfgReads}, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	j.Evidence = []runjson.ID{f.ID}
	return []runjson.File{f}, nil
}
