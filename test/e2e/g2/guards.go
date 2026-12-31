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
	"errors"
	"os"
	"path/filepath"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// judgeGuards judges j by g1.Guards on Kamailio's log in the path run in dir
// and returns the log it copied to call/g2. A log it cannot read or count
// voids j.
func judgeGuards(j *runjson.Judgment, dir, call string) ([]runjson.File, error) {
	p := pathFile{"g2-kamailio-log", "component-log", "summary/kamailio-kamailio.log"}
	b, err := os.ReadFile(filepath.Join(dir, p.path))
	if err != nil {
		j.Result, j.Reasons = "void", []runjson.Reason{reason("observation-requirement/path-kamailio-guards", errors.New(g0a.MaskText(dir, err.Error())))}
		return nil, nil
	}
	f, err := keep(call, p, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	j.Evidence = []runjson.ID{f.ID}
	if lines, forbidden, err := g1.CountGuards(b); err != nil {
		j.Result, j.Reasons = "void", []runjson.Reason{reason("observation-requirement/path-kamailio-guards", err)}
	} else if err := g1.Guards(lines, forbidden); err != nil {
		j.Result, j.Reasons = "fail", []runjson.Reason{reason("content/path-kamailio-guards", err)}
	}
	return []runjson.File{f}, nil
}
