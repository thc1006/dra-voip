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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// guardLines counts, in log, Kamailio's log of a path run, the lines of
// each of g2.cfg's guards and its G2-FORBIDDEN lines, one per 403 reply.
// A log without G2-READY, as g2path.sh keeps when kubectl logs fails,
// cannot be counted.
func guardLines(log string) (map[string]int64, int64, error) {
	if !strings.Contains(log, "<script>: G2-READY") {
		return nil, 0, errors.New("kamailio-kamailio.log has no G2-READY line, so its guard lines cannot be counted")
	}
	lines := map[string]int64{}
	for _, k := range runjson.G2Guards {
		lines[k] = int64(strings.Count(log, "<script>: "+k))
	}
	return lines, int64(strings.Count(log, "<script>: G2-FORBIDDEN")), nil
}

// Guards returns an error unless lines, the lines of each of g2.cfg's
// guards, and forbidden, its 403 replies, are none: a guard refuses only
// what a correct path does not send.
func Guards(lines map[string]int64, forbidden int64) error {
	var errs []error
	for _, k := range runjson.G2Guards {
		if lines[k] > 0 {
			errs = append(errs, fmt.Errorf("the log has %d %s lines", lines[k], k))
		}
	}
	if forbidden > 0 {
		errs = append(errs, fmt.Errorf("the log has %d G2-FORBIDDEN lines", forbidden))
	}
	return errors.Join(errs...)
}

// judgeGuards judges j by Guards on Kamailio's log in the path run in dir
// and returns the log it copied to call/g2. A log it cannot read or count
// voids j.
func judgeGuards(j *runjson.Judgment, dir, call string) ([]runjson.File, error) {
	p := pathFile{"g2-kamailio-log", "component-log", "summary/kamailio-kamailio.log"}
	b, err := os.ReadFile(filepath.Join(dir, p.path))
	if err != nil {
		j.Result, j.Reasons = "void", []runjson.Reason{reason("observation-requirement/path-kamailio-guards", errors.New(g0a.MaskText(dir, err.Error())))}
		return nil, nil
	}
	f, err := keep(call, p, b)
	if err != nil {
		return nil, err
	}
	j.Evidence = []runjson.ID{f.ID}
	if lines, forbidden, err := guardLines(string(b)); err != nil {
		j.Result, j.Reasons = "void", []runjson.Reason{reason("observation-requirement/path-kamailio-guards", err)}
	} else if err := Guards(lines, forbidden); err != nil {
		j.Result, j.Reasons = "fail", []runjson.Reason{reason("content/path-kamailio-guards", err)}
	}
	return []runjson.File{f}, nil
}
