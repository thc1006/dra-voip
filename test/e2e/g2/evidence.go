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
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// restartsID is the ID of the list that previous-logs.sh writes.
const restartsID = "g2-restarts"

// restarted matches its line of a container of Kamailio's Pod.
var restarted = regexp.MustCompile(`(?m)^kamailio/\S+ \S+ restarted \d+ times`)

// rulesFiles are the files of a path run, as g2path.sh names them, that
// the rules for every lab case in docs/cases/g2.md ask a formal run to
// keep: the gate's journal, the executor's log and events, the list of
// restarted containers, each relay's log at the run's end, and each worker's
// events and state.db.
func rulesFiles() []pathFile {
	ps := []pathFile{{"g2-ng-journal", "state-db", "ng.journal"},
		{"g2-executor-log", "component-log", "summary/kamailio-executor.log"},
		{"g2-executor-events", "component-log", "summary/kamailio-executor-events.jsonl"},
		{restartsID, "component-log", "previous/restarts.txt"}}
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
// has each of rulesFiles, none of them unfit, and voids naming those it
// lacks, why the others are unfit and which node's log is cut. It returns
// the files it copied to call/g2; one that filed has copied already is
// taken from there.
func judgeEvidence(j *runjson.Judgment, dir, call string, filed []runjson.File) ([]runjson.File, error) {
	var files []runjson.File
	var problems []string
	for _, p := range rulesFiles() {
		if log, ok := strings.CutSuffix(p.path, "-events.jsonl"); ok {
			if _, err := os.Stat(filepath.Join(dir, log+".log.cut")); !errors.Is(err, fs.ErrNotExist) {
				problems = append(problems, log+".log was not read to its end")
			}
		}
		rel := runjson.RelPath(filepath.Join("g2", filepath.Base(p.path)))
		if i := slices.IndexFunc(filed, func(f runjson.File) bool { return f.Path == rel }); i >= 0 {
			if p.kind == "state-db" && filed[i].Bytes == 0 {
				problems = append(problems, p.path+" is empty")
			}
			j.Evidence = append(j.Evidence, filed[i].ID)
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, p.path))
		if errors.Is(err, fs.ErrNotExist) {
			problems = append(problems, "no "+p.path)
			continue
		}
		if why := unfit(dir, p, b); why != "" {
			problems = append(problems, why)
		}
		var f runjson.File
		if err == nil {
			f, err = keep(call, p, bytes.NewReader(b))
		}
		if err != nil {
			return nil, err
		}
		files, j.Evidence = append(files, f), append(j.Evidence, f.ID)
	}
	if len(problems) > 0 {
		j.Result, j.Reasons = "void", []runjson.Reason{reason("observation-requirement/path-evidence", errors.New(strings.Join(problems, "; ")))}
	}
	return files, nil
}

// unfit says why b, file p of the path run in dir, does not serve: a
// state.db or a relay's end log is empty after a failed copy, a state.db
// differs from the SHA-256 its VM read after the copy, or a container of
// Kamailio's Pod restarted, whose log then lacks what came before.
func unfit(dir string, p pathFile, b []byte) string {
	if len(b) == 0 && (p.kind == "state-db" || strings.HasSuffix(p.path, "-end.log")) {
		return p.path + " is empty"
	}
	if p.id == restartsID {
		return strings.Join(restarted.FindAllString(string(b), -1), "; ")
	}
	if p.kind != "state-db" {
		return ""
	}
	sum, err := os.ReadFile(filepath.Join(dir, p.path+".sha256"))
	if err != nil {
		return "no " + p.path + ".sha256"
	}
	if strings.TrimSpace(string(sum)) != fmt.Sprintf("%x", sha256.Sum256(b)) {
		return p.path + " differs from its .sha256"
	}
	return ""
}
