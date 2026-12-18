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
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// pathFile is a file of a path run that its judgments rest on: its ID in
// run.json, its kind and its path in the run's directory.
type pathFile struct{ id, kind, path string }

// evidence are the IDs of the files each check reads; ua-a-log and
// ua-b-log are the formal run's own.
var evidence = map[string][]runjson.ID{
	"drawn":         {"g2-endpointownerships"},
	"in-block-ua-a": {"g2-endpointownerships", "g2-relayepoch", "ua-a-log"},
	"in-block-ua-b": {"g2-endpointownerships", "g2-relayepoch", "ua-b-log"},
	"offered":       {"g2-relayepoch", "g2-ng-journal", "ua-a-log", "ua-b-log"},
	"drained":       {"g2-relayepoch", "g2-node-events", "g2-blockquarantines"},
}

// Judgments are the checks of the path run in dir but heard, which G0's
// oracle judges, and path-offered-keys, as judgments of kind path over
// from to to, and the files they rest on, which it copies to call/g2, call
// being the directory of the formal run of the call.
func Judgments(dir, call string, from, to time.Time) ([]runjson.Judgment, []runjson.File, error) {
	checks, err := Checks(dir)
	if err != nil {
		return nil, nil, err
	}
	var re v1alpha1.RelayEpoch
	if err := readJSON(dir, "relayepoch.json", &re); err != nil {
		return nil, nil, err
	}
	var files []runjson.File
	for _, p := range []pathFile{
		{"g2-endpointownerships", "api-snapshot", "endpointownerships.json"},
		{"g2-relayepoch", "api-snapshot", "relayepoch.json"},
		{"g2-blockquarantines", "api-snapshot", "blockquarantines.json"},
		{"g2-ng-journal", "state-db", "ng.journal"},
		{"g2-node-events", "component-log", "summary/node-" + re.Spec.Node + "-events.jsonl"},
	} {
		rel := filepath.Join("g2", filepath.Base(p.path))
		b, err := os.ReadFile(filepath.Join(dir, p.path))
		if err == nil {
			err = os.MkdirAll(filepath.Join(call, "g2"), 0o755)
		}
		if err == nil {
			err = os.WriteFile(filepath.Join(call, rel), b, 0o644)
		}
		if err != nil {
			return nil, nil, err
		}
		files = append(files, runjson.File{ID: runjson.ID(p.id), Kind: runjson.FileKind(p.kind), Path: runjson.RelPath(rel),
			SHA256: runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256(b))), Bytes: int64(len(b))})
	}
	var js []runjson.Judgment
	for _, c := range checks {
		if c.Name == "heard" {
			continue
		}
		j := runjson.Judgment{ID: runjson.ID("path-" + c.Name), Kind: "path", Result: "holds", Evidence: evidence[c.Name],
			EvidenceFrom: &from, EvidenceTo: &to}
		if c.Err != nil {
			j.Result, j.Reasons = "fail", []runjson.Reason{reason("content/path-"+c.Name, c.Err)}
		}
		js = append(js, j)
	}
	keys := runjson.Judgment{ID: "path-offered-keys", Kind: "path", Result: "holds", Evidence: []runjson.ID{"bridge-pcap", "g2-relayepoch"},
		EvidenceFrom: &from, EvidenceTo: &to}
	if relay, offer, err := chosenOffer(call); err != nil {
		keys.Result, keys.Reasons = "void", []runjson.Reason{reason("observation-requirement/path-offered-keys", err)}
	} else if err := OfferedKeys(relay, offer, re); err != nil {
		keys.Result, keys.Reasons = "fail", []runjson.Reason{reason("content/path-offered-keys", err)}
	}
	return append(js, keys), files, nil
}

// reason is the reason key and err, in one line of printable ASCII.
func reason(key string, err error) runjson.Reason {
	why := strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return '?'
		}
		return r
	}, err.Error())
	return runjson.Reason(key + ": " + why)
}
