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

package g1

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/internal/events"
	planner "github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// VariantRun is the run.json of one variant of a G1 case. runjson's
// schema has no observations yet, so it is written with schemaVersion 0.
type VariantRun struct {
	runjson.Run
	Observations []Observation `json:"observations"`
	DRAVoIP      DRAVoIP       `json:"dravoip"`
	// Cluster is the cluster.json that hack/kind/cluster.sh wrote from the
	// running cluster: its versions, node image and port ranges.
	Cluster json.RawMessage `json:"cluster,omitempty"`
}

// DRAVoIP is what dra-voip ran with. WitnessSource holds the
// --witness-source values of each component's running Pods, by the
// component's app.kubernetes.io/name; TestBuilds are the references of
// the images in build.images that a case built for its test.
type DRAVoIP struct {
	WitnessSource map[string][]string `json:"witnessSource,omitempty"`
	TestBuilds    []string            `json:"testBuilds,omitempty"`
	SelfChecks    []SelfCheck         `json:"selfChecks,omitempty"`
}

// SelfCheck is the self-check record of one dra-voip-node process: its
// network namespace mode, warnings such as a VM without vmgenid, and
// failed checks such as SO_PEERPIDFD.
type SelfCheck struct {
	Node    string          `json:"node"`
	Process string          `json:"process"`
	Result  json.RawMessage `json:"result"`
}

// NoteSelfChecks adds to r the self-check records in the event record of
// node's dra-voip-node that r does not hold yet.
func (r *VariantRun) NoteSelfChecks(node string, record []events.Event) {
	for _, e := range record {
		if e.Kind != "self-check" || slices.ContainsFunc(r.DRAVoIP.SelfChecks, func(s SelfCheck) bool { return s.Process == e.Process }) {
			continue
		}
		r.DRAVoIP.SelfChecks = append(r.DRAVoIP.SelfChecks, SelfCheck{Node: node, Process: e.Process, Result: e.Data})
	}
}

// NotePods adds to r what the Pods of an API snapshot ran: each image of
// ours, the digest references the cluster loaded, that a container's
// status names, and the --witness-source of each running dra-voip Pod.
// Those of tests, which a case loaded, are also listed as test builds.
func (r *VariantRun) NotePods(snapshot []byte, ours, tests []string) error {
	var list struct{ Items []json.RawMessage }
	if err := json.Unmarshal(snapshot, &list); err != nil {
		return err
	}
	for _, item := range list.Items {
		var p corev1.Pod
		if err := json.Unmarshal(item, &p.TypeMeta); err != nil {
			return err
		}
		if p.Kind != "Pod" {
			continue
		}
		if err := json.Unmarshal(item, &p); err != nil {
			return err
		}
		for _, s := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
			test := slices.Contains(tests, s.ImageID)
			if !test && !slices.Contains(ours, s.ImageID) || slices.ContainsFunc(r.Build.Images, func(im runjson.Image) bool { return im.Ref == s.ImageID }) {
				continue
			}
			name, _, _ := strings.Cut(path.Base(s.ImageID), "@")
			r.Build.Images = append(r.Build.Images, runjson.Image{Name: name, Ref: s.ImageID, ID: runjson.ImageID(s.Image)})
			if test {
				r.DRAVoIP.TestBuilds = append(r.DRAVoIP.TestBuilds, s.ImageID)
			}
		}
		v, ok := planner.WitnessSource(p)
		name := p.Labels["app.kubernetes.io/name"]
		if !ok || p.Status.Phase != corev1.PodRunning || slices.Contains(r.DRAVoIP.WitnessSource[name], v) {
			continue
		}
		if r.DRAVoIP.WitnessSource == nil {
			r.DRAVoIP.WitnessSource = map[string][]string{}
		}
		r.DRAVoIP.WitnessSource[name] = append(r.DRAVoIP.WitnessSource[name], v)
	}
	return nil
}

// Save writes b to path in the run directory dir and lists it in the
// run's files, in place of an earlier listing of path.
func (r *VariantRun) Save(dir string, id runjson.ID, kind runjson.FileKind, path string, b []byte) error {
	name := filepath.Join(dir, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(name, b, 0o644); err != nil {
		return err
	}
	r.Files = slices.DeleteFunc(r.Files, func(f runjson.File) bool { return f.Path == runjson.RelPath(path) })
	r.Files = append(r.Files, runjson.File{ID: id, Kind: kind, Path: runjson.RelPath(path),
		SHA256: runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256(b))), Bytes: int64(len(b))})
	return nil
}

// unreached are the observations whose void does not change a verdict:
// the design lets D10's second layer go unreached.
var unreached = []string{"d10-second-layer"}

// SaveWaitError keeps err, why a wait ended without seeing its target, as
// the harness log id in the run directory dir; a nil err keeps nothing.
func (r *VariantRun) SaveWaitError(dir string, id runjson.ID, err error) error {
	if err == nil {
		return nil
	}
	return r.Save(dir, id, "harness-log", string(id)+".txt", []byte(err.Error()+"\n"))
}

// Judge sets the verdict from the observations. A case's precondition,
// the observation whose kind ends in -precondition, decides it when it
// does not hold; otherwise a fail makes it FAIL and a void INVALID, but
// for one of unreached. The cause of either is unknown until looked into.
func (r *VariantRun) Judge() {
	obs := r.Observations
	if i := slices.IndexFunc(obs, func(o Observation) bool {
		return strings.HasSuffix(o.Kind, "-precondition") && o.Result != "holds"
	}); i >= 0 {
		obs = obs[i : i+1]
	}
	var fails, voids []runjson.Reason
	for _, o := range obs {
		switch o.Result {
		case "fail":
			fails = append(fails, o.Reasons...)
		case "void":
			if !slices.Contains(unreached, o.Kind) {
				voids = append(voids, o.Reasons...)
			}
		}
	}
	r.Verdict = &runjson.Verdict{Value: "PASS"}
	switch {
	case len(fails) > 0:
		r.Verdict = &runjson.Verdict{Value: "FAIL", Cause: "unknown", Reasons: fails}
	case len(voids) > 0:
		r.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "unknown", Reasons: voids}
	}
}

// ReadCluster sets r's cluster from the cluster.json in dir.
func (r *VariantRun) ReadCluster(dir string) error {
	b, err := os.ReadFile(filepath.Join(dir, "cluster.json"))
	if err != nil {
		return err
	}
	if !json.Valid(b) {
		return fmt.Errorf("%s/cluster.json is not JSON", dir)
	}
	r.Cluster = b
	return nil
}

// Write writes the run.json of r to dir; it is never rewritten.
func (r *VariantRun) Write(dir string) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return write(filepath.Join(dir, "run.json"), os.O_CREATE|os.O_EXCL, append(b, '\n'))
}
