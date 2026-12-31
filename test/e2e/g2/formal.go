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
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// pathFile is a file of a path run that its judgments rest on: its ID in
// run.json, its kind and its path in the run's directory.
type pathFile struct{ id, kind, path string }

// evidence are the IDs of the files each check of a run of c reads; the
// UAs' logs are the formal run's own.
func evidence(c g0a.Call) map[string][]runjson.ID {
	caller, callee := runjson.ID(c.Caller+"-log"), runjson.ID(c.Callee+"-log")
	return map[string][]runjson.ID{
		"drawn":                {"g2-endpointownerships"},
		"in-block-" + c.Caller: {"g2-endpointownerships", "g2-relayepoch", caller},
		"in-block-" + c.Callee: {"g2-endpointownerships", "g2-relayepoch", callee},
		"offered":              {"g2-relayepoch", "g2-ng-journal", caller, callee},
		"drained":              {"g2-relayepoch", "g2-node-events", "g2-node-log", "g2-blockquarantines"},
		"quarantined":          {"g2-relayepoch", "g2-blockquarantines"},
	}
}

// Judgments are the checks of the path run in dir but heard, which G0's
// oracle judges, path-offered-keys, path-relay-log, path-kamailio-guards,
// path-cfg-reads, path-control-objects and path-evidence, as judgments of
// kind path over from to to, and the files they rest on, which it copies to
// call/g2, call being the directory of the formal run of the call.
func Judgments(dir, call string, from, to time.Time) ([]runjson.Judgment, []runjson.File, error) {
	return judgments(dir, call, PathCall, from, to, false, true)
}

// RTPJudgments are Judgments of a run that needs no RTCP, as M20's do not.
func RTPJudgments(dir, call string, from, to time.Time) ([]runjson.Judgment, []runjson.File, error) {
	return judgments(dir, call, PathCall, from, to, false, false)
}

// AnsweredJudgments are Judgments of a run whose call callee answered in
// ua-b's place, as ua-d does when Kamailio forks X01's call.
func AnsweredJudgments(dir, call, callee string, from, to time.Time) ([]runjson.Judgment, []runjson.File, error) {
	c := PathCall
	c.Callee = callee
	return judgments(dir, call, c, from, to, false, true)
}

// StoppedJudgments are RTPJudgments of a path run whose relay the run stopped
// during the call, as M20's stop-relay does, from its StoppedChecks.
func StoppedJudgments(dir, call string, from, to time.Time) ([]runjson.Judgment, []runjson.File, error) {
	return judgments(dir, call, PathCall, from, to, true, false)
}

func judgments(dir, call string, pc g0a.Call, from, to time.Time, stopped, rtcp bool) ([]runjson.Judgment, []runjson.File, error) {
	re, noEpoch := readEpoch(dir)
	paths := []pathFile{
		{"g2-endpointownerships", "api-snapshot", "endpointownerships.json"},
		{"g2-relayepoch", "api-snapshot", "relayepoch.json"},
		{"g2-blockquarantines", "api-snapshot", "blockquarantines.json"},
		{"g2-ng-journal", "state-db", "ng.journal"},
		{"g2-kamailio-pod", "api-snapshot", "kamailio-pod-at-call.json"},
		{"g2-node-events", "component-log", "summary/node-" + re.Spec.Node + "-events.jsonl"},
		{"g2-node-log", "component-log", "summary/node-" + re.Spec.Node + ".log"},
	}
	// The drained relay's journal is ng.journal and has no ng-RELAY.journal.
	for _, r := range topology.G0b().Relays {
		paths = append(paths, pathFile{"g2-" + r.Name + "-ng-journal", "state-db", "ng-" + r.Name + ".journal"})
	}
	var lacks []runjson.ID // the files that no judgment can rest on
	var files []runjson.File
	for _, p := range paths {
		in, err := os.Open(filepath.Join(dir, p.path))
		if errors.Is(err, fs.ErrNotExist) {
			lacks = append(lacks, runjson.ID(p.id))
			continue
		}
		var f runjson.File
		if err == nil {
			f, err = keep(call, p, in)
			_ = in.Close()
		}
		if err != nil {
			return nil, nil, err
		}
		files = append(files, f)
	}
	for _, ua := range []string{pc.Caller, pc.Callee} {
		if _, err := os.Stat(filepath.Join(call, ua, "out/pjsua.log")); errors.Is(err, fs.ErrNotExist) {
			lacks = append(lacks, runjson.ID(ua+"-log"))
		}
	}
	judgment := func(id string, evidence ...runjson.ID) runjson.Judgment {
		evidence = slices.DeleteFunc(evidence, func(id runjson.ID) bool { return slices.Contains(lacks, id) })
		return runjson.Judgment{ID: runjson.ID(id), Kind: "path", Result: "holds", Evidence: evidence, EvidenceFrom: &from, EvidenceTo: &to}
	}
	reads := evidence(pc)
	var js []runjson.Judgment
	for _, c := range checks(dir, pc, stopped) {
		if c.Name == "heard" {
			continue
		}
		j := judgment("path-"+c.Name, reads[c.Name]...)
		if c.Void != nil {
			j.Result, j.Reasons = "void", []runjson.Reason{reason("observation-requirement/path-"+c.Name, c.Void)}
		}
		if c.Err != nil {
			j.Result, j.Reasons = "fail", append([]runjson.Reason{reason("content/path-"+c.Name, c.Err)}, j.Reasons...)
		}
		js = append(js, j)
	}
	keys, logs := judgment("path-offered-keys", "bridge-pcap", "g2-relayepoch"), judgment("path-relay-log", "bridge-pcap")
	t, relay, offer, unseen := chosenOffer(call)
	callID := offer["call-id"]
	if unseen != nil {
		callID = pathCallID(dir, pc)
	}
	if err := cmp.Or(unseen, noEpoch); err != nil {
		keys.Result, keys.Reasons = "void", []runjson.Reason{reason("observation-requirement/path-offered-keys", err)}
	} else if err := OfferedKeys(relay, offer, re); err != nil {
		keys.Result, keys.Reasons = "fail", []runjson.Reason{reason("content/path-offered-keys", err)}
	}
	kept, err := judgeRelayLog(&logs, dir, call, pc, t, relay.Name, callID, rtcp, unseen)
	if err != nil {
		return nil, nil, err
	}
	guards := judgment("path-kamailio-guards")
	log, err := judgeGuards(&guards, dir, call)
	if err != nil {
		return nil, nil, err
	}
	cfg := judgment("path-cfg-reads")
	cfgFiles, err := judgeCfgReads(&cfg, dir, call)
	if err != nil {
		return nil, nil, err
	}
	files = slices.Concat(files, kept, log, cfgFiles)
	objects := judgment("path-control-objects", "g2-setauthorities", "g2-controlterms")
	if err := controlObjects(dir); err != nil {
		objects.Result, objects.Reasons = "void", []runjson.Reason{reason("observation-requirement/path-control-objects", err)}
	}
	ev := judgment("path-evidence")
	more, err := judgeEvidence(&ev, dir, call, files)
	if err != nil {
		return nil, nil, err
	}
	return append(js, keys, logs, guards, cfg, objects, ev), append(files, more...), nil
}

// keep copies in, file p of a path run, to call/g2 and returns its entry
// in the formal run's run.json.
func keep(call string, p pathFile, in io.Reader) (runjson.File, error) {
	rel := filepath.Join("g2", filepath.Base(p.path))
	sum, n := sha256.New(), int64(0)
	err := os.MkdirAll(filepath.Join(call, "g2"), 0o755)
	if err == nil {
		n, err = writeSparse(filepath.Join(call, rel), io.TeeReader(in, sum))
	}
	if err != nil {
		return runjson.File{}, err
	}
	return runjson.File{ID: runjson.ID(p.id), Kind: runjson.FileKind(p.kind), Path: runjson.RelPath(rel),
		SHA256: runjson.SHA256(fmt.Sprintf("%x", sum.Sum(nil))), Bytes: n}, nil
}

// pathCallID is the Call-ID that the pjsua logs of the path run of c in dir
// show, or "".
func pathCallID(dir string, c g0a.Call) string {
	caller, _ := os.ReadFile(filepath.Join(dir, "call", c.Caller, "out/pjsua.log"))
	callee, _ := os.ReadFile(filepath.Join(dir, "call", c.Callee, "out/pjsua.log"))
	// ReadSides keeps the Call-ID that one of the logs shows.
	s, _ := ReadSides(bytes.NewReader(caller), bytes.NewReader(callee))
	return s.CallID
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

// writeSparse writes in to file name, leaving its all-zero 64 KiB blocks as
// holes, and returns its length: a gate journal is 64 MiB, mostly zeros.
func writeSparse(name string, in io.Reader) (int64, error) {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, err
	}
	var size int64
	b, zero := make([]byte, 64<<10), make([]byte, 64<<10)
	for err == nil {
		var n int
		n, err = io.ReadFull(in, b)
		if !bytes.Equal(b[:n], zero[:n]) {
			if _, werr := f.WriteAt(b[:n], size); werr != nil {
				err = werr
			}
		}
		size += int64(n)
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		err = f.Truncate(size)
	}
	return size, errors.Join(err, f.Close())
}
