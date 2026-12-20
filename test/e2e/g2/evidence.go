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
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// rulesFiles are the files of a path run, as g2path.sh names them, that
// the Rules ask every formal run to keep besides those its checks read:
// the executor's log and events, each relay's log at the run's end, and
// each worker's events and state.db.
func rulesFiles() []pathFile {
	ps := []pathFile{{"g2-executor-log", "component-log", "summary/kamailio-executor.log"},
		{"g2-executor-events", "component-log", "summary/kamailio-executor-events.jsonl"}}
	for _, r := range topology.G0b().Relays {
		ps = append(ps, pathFile{"g2-" + r.Name + "-end-log", "component-log", "summary/relay-" + r.Name + "-end.log"})
	}
	for _, w := range []string{"worker-a", "worker-b"} {
		ps = append(ps, pathFile{"g2-node-" + w + "-events", "component-log", "summary/node-" + w + "-events.jsonl"},
			pathFile{"g2-" + w + "-state", "state-db", "state-" + w + ".db"})
	}
	return ps
}

// judgeEvidence judges j on the path run in dir: it holds when the run
// has each of rulesFiles and voids naming those it lacks. It returns the
// files it copied to call/g2; one that filed has copied already is
// taken from there.
func judgeEvidence(j *runjson.Judgment, dir, call string, filed []runjson.File) ([]runjson.File, error) {
	var files []runjson.File
	var missing []string
	for _, p := range rulesFiles() {
		rel := runjson.RelPath(filepath.Join("g2", filepath.Base(p.path)))
		if i := slices.IndexFunc(filed, func(f runjson.File) bool { return f.Path == rel }); i >= 0 {
			j.Evidence = append(j.Evidence, filed[i].ID)
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, p.path))
		if errors.Is(err, fs.ErrNotExist) {
			missing = append(missing, p.path)
			continue
		}
		var f runjson.File
		if err == nil {
			f, err = keep(call, p, b)
		}
		if err != nil {
			return nil, err
		}
		files, j.Evidence = append(files, f), append(j.Evidence, f.ID)
	}
	if len(missing) > 0 {
		j.Result, j.Reasons = "void", []runjson.Reason{reason("observation-requirement/path-evidence", fmt.Errorf("the path run has no %s", strings.Join(missing, ", ")))}
	}
	return files, nil
}
