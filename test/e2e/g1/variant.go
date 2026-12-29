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
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/internal/events"
	planner "github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/labctl"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// VariantRun is the run.json of one variant of a G1 case. runjson's
// schema has no observations yet, so it is written with runSchema.
type VariantRun struct {
	runjson.Run
	Observations []Observation `json:"observations"`
	DRAVoIP      DRAVoIP       `json:"dravoip"`
	// Cluster is the cluster.json that hack/kind/cluster.sh, or d11.sh on
	// the lab, wrote from the running cluster: its versions, nodes and port
	// ranges, and a kind cluster's node image.
	Cluster json.RawMessage `json:"cluster,omitempty"`
	CDI     CDI             `json:"cdi"`
	// CPUModel is the CPU model of the host of a kind cluster or of a G3
	// run's lab. A D11-G1 run has its lab host's in build.platform.
	CPUModel string `json:"cpuModel,omitempty"`
	// BootIDs holds, by node, the boot IDs of a lab VM before and after
	// its reset.
	BootIDs map[string][2]string `json:"bootIDs,omitempty"`
	// DriverPlan is the plan.json that a G3 driver left in the run's
	// directory.
	DriverPlan json.RawMessage `json:"driverPlan,omitempty"`
}

// CDI holds, by node, the version of the CDI module that its running
// containerd was built with, and the cdiVersion of our specs on the nodes.
type CDI struct {
	Containerd   map[string]string `json:"containerd,omitempty"`
	SpecVersions []string          `json:"specVersions,omitempty"`
}

// ContainerdExe is a shell command that prints the binary of a node's
// running containerd.
const ContainerdExe = `for p in /proc/[0-9]*; do [ "$(cat "$p/comm")" = containerd ] && exec cat "$p/exe"; done; exit 1`

// NoteContainerd sets the CDI module version of node's containerd from
// the build information of its binary.
func (r *VariantRun) NoteContainerd(node string, info *debug.BuildInfo) error {
	i := slices.IndexFunc(info.Deps, func(m *debug.Module) bool { return m.Path == "tags.cncf.io/container-device-interface" })
	if i < 0 {
		return fmt.Errorf("%s's containerd has no CDI module", node)
	}
	if r.CDI.Containerd == nil {
		r.CDI.Containerd = map[string]string{}
	}
	r.CDI.Containerd[node] = info.Deps[i].Version
	return nil
}

// NoteSpecs adds the cdiVersion of each CDI spec in specs, JSON objects
// one after another, that r does not list yet.
func (r *VariantRun) NoteSpecs(specs []byte) error {
	for d := json.NewDecoder(bytes.NewReader(specs)); ; {
		var spec struct {
			Version string `json:"cdiVersion"`
		}
		if err := d.Decode(&spec); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		if !slices.Contains(r.CDI.SpecVersions, spec.Version) {
			r.CDI.SpecVersions = append(r.CDI.SpecVersions, spec.Version)
		}
	}
}

// DRAVoIP is what dra-voip ran with. WitnessSource holds the
// --witness-source values of each component's running Pods, by the
// component's app.kubernetes.io/name; TestBuilds are the references of
// the images in build.images that a case built for its test;
// CoolingReadToCAS is each node's histogram of the time from the last
// read of a cooled block's counter to its offer.
type DRAVoIP struct {
	WitnessSource    map[string][]string `json:"witnessSource,omitempty"`
	TestBuilds       []string            `json:"testBuilds,omitempty"`
	SelfChecks       []SelfCheck         `json:"selfChecks,omitempty"`
	CoolingReadToCAS []Histogram         `json:"coolingReadToCAS,omitempty"`
}

// Histogram is a histogram of one node's dra-voip-node at the end of a
// run: its count, sum and cumulative bucket counts by upper bound.
type Histogram struct {
	Node    string            `json:"node"`
	Count   uint64            `json:"count"`
	Sum     float64           `json:"sum"`
	Buckets map[string]uint64 `json:"buckets"`
}

// JudgeCooling notes the Cooling histogram of each dra-voip-node in scrapes,
// by app name and node, and adds cooling-read-to-cas to r: it fails when a
// scrape has none. Without a scrape of a dra-voip-node it adds nothing.
func (r *VariantRun) JudgeCooling(scrapes map[string][]byte) {
	var fails []string
	seen := false
	for _, name := range slices.Sorted(maps.Keys(scrapes)) {
		node, ok := strings.CutPrefix(name, "dra-voip-node-")
		if !ok {
			continue
		}
		seen = true
		if err := r.NoteCooling(node, scrapes[name]); err != nil {
			fails = append(fails, err.Error())
		}
	}
	if seen {
		r.Observations = append(r.Observations, NewObservation(coolingRead, fails, nil))
	}
}

// NoteCooling adds to r the histogram
// dra_voip_node_cooling_read_to_cas_seconds of node from scrape, the text
// its metrics endpoint served.
func (r *VariantRun) NoteCooling(node string, scrape []byte) error {
	const name = "dra_voip_node_cooling_read_to_cas_seconds"
	h := Histogram{Node: node, Buckets: map[string]uint64{}}
	seen := 0
	for line := range strings.Lines(string(scrape)) {
		series, v, _ := strings.Cut(strings.TrimSpace(line), " ")
		var err error
		switch {
		case series == name+"_count":
			h.Count, err = strconv.ParseUint(v, 10, 64)
		case series == name+"_sum":
			h.Sum, err = strconv.ParseFloat(v, 64)
		case strings.HasPrefix(series, name+`_bucket{le="`):
			le := strings.TrimSuffix(strings.TrimPrefix(series, name+`_bucket{le="`), `"}`)
			h.Buckets[le], err = strconv.ParseUint(v, 10, 64)
		default:
			continue
		}
		if err != nil {
			return fmt.Errorf("%s's %s: %w", node, series, err)
		}
		seen++
	}
	if seen < 3 {
		return fmt.Errorf("%s's metrics have no %s", node, name)
	}
	r.DRAVoIP.CoolingReadToCAS = append(r.DRAVoIP.CoolingReadToCAS, h)
	return nil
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

// NoteFaults adds to r an injection for each fault point and action that
// node's fault-hits.log, hits, shows to have fired.
func (r *VariantRun) NoteFaults(node string, hits []byte) {
	for l := range strings.Lines(string(hits)) {
		rule := strings.TrimSpace(l)
		if rule == "" || slices.ContainsFunc(r.Injections, func(in runjson.Injection) bool { return in.Host == runjson.Name(node) && in.Rule == rule }) {
			continue
		}
		r.Injections = append(r.Injections, runjson.Injection{ID: runjson.ID(fmt.Sprintf("fault-point-%d", len(r.Injections)+1)),
			Kind: "fault-point", Observer: node, Host: runjson.Name(node), Clock: "CLOCK_REALTIME", Rule: rule, Observed: true})
	}
}

// CRIImages returns the ID of each image tag in b, crictl images -o json.
func CRIImages(b []byte) ([]kind.ImageRecord, error) {
	var cri struct {
		Images []struct {
			ID       string
			RepoTags []string
		}
	}
	if err := json.Unmarshal(b, &cri); err != nil {
		return nil, err
	}
	var recs []kind.ImageRecord
	for _, im := range cri.Images {
		for _, tag := range im.RepoTags {
			recs = append(recs, kind.ImageRecord{Image: tag, ImageID: strings.TrimPrefix(im.ID, "sha256:")})
		}
	}
	return recs, nil
}

// NotePods adds to r what the Pods of an API snapshot ran: each image of
// ours, the digest references the cluster loaded, that a container's
// status names, and the --witness-source of each running dra-voip Pod.
// Those of tests, which a case loaded, are also listed as test builds. An
// image's ID and upstream are those of its record in recs; without one,
// its ID is the status's image name when that is an ID.
func (r *VariantRun) NotePods(snapshot []byte, ours, tests []string, recs []kind.ImageRecord) error {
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
			im := runjson.Image{Name: name, Ref: s.ImageID}
			// containerd names an image by its ID, or by the tag it was loaded under.
			switch i := slices.IndexFunc(recs, func(rec kind.ImageRecord) bool { return s.Image == rec.Image || s.Image == "sha256:"+rec.ImageID }); {
			case i >= 0:
				im.ID = runjson.ImageID("sha256:" + recs[i].ImageID)
				im.Upstream = runjson.Upstream{Version: recs[i].Upstream.Version, Commit: runjson.UpstreamCommit(recs[i].Upstream.Commit)}
			case strings.HasPrefix(s.Image, "sha256:"):
				im.ID = runjson.ImageID(s.Image)
			}
			r.Build.Images = append(r.Build.Images, im)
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
	if err := labctl.WriteFile(name, b); err != nil {
		return err
	}
	r.list(id, kind, path, b)
	return nil
}

func (r *VariantRun) list(id runjson.ID, kind runjson.FileKind, path string, b []byte) {
	r.Files = slices.DeleteFunc(r.Files, func(f runjson.File) bool { return f.Path == runjson.RelPath(path) })
	r.Files = append(r.Files, runjson.File{ID: id, Kind: kind, Path: runjson.RelPath(path),
		SHA256: runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256(b))), Bytes: int64(len(b))})
}

// ListRest lists in the run's files each file that unlisted finds in the
// run directory dir.
func (r *VariantRun) ListRest(dir string) error {
	rest, err := unlisted(dir, r.Files)
	if err != nil {
		return err
	}
	for _, path := range rest {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(path)))
		if err != nil {
			return err
		}
		kind := runjson.FileKind("harness-log")
		if strings.HasPrefix(path, "watches/") {
			kind = "api-snapshot"
		}
		r.list(runjson.ID(strings.ReplaceAll(path, "/", "-")), kind, path, b)
	}
	return nil
}

// unlisted returns the files in the run directory dir that files lacks,
// other than run.json and the directories cluster and image-*, which hold
// what the cluster and the test images were made from.
func unlisted(dir string, files []runjson.File) ([]string, error) {
	var rest []string
	err := fs.WalkDir(os.DirFS(dir), ".", func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && (path == "cluster" || strings.HasPrefix(path, "image-")):
			return fs.SkipDir
		case d.IsDir() || path == "run.json":
			return nil
		}
		if !slices.ContainsFunc(files, func(f runjson.File) bool { return string(f.Path) == path }) {
			rest = append(rest, path)
		}
		return nil
	})
	return rest, err
}

// unreached reports whether o is D10's second layer, void only because the
// run did not reach it. The design allows that, so it does not change a verdict.
func unreached(o Observation) bool {
	return o.Kind == "d10-second-layer" && len(o.Reasons) == 1 && strings.HasSuffix(string(o.Reasons[0]), notReached)
}

// SaveWaitError keeps err, why a wait ended without seeing its target, as
// the harness log id in the run directory dir; a nil err keeps nothing.
func (r *VariantRun) SaveWaitError(dir string, id runjson.ID, err error) error {
	if err == nil {
		return nil
	}
	return r.Save(dir, id, "harness-log", string(id)+".txt", []byte(err.Error()+"\n"))
}

// The kinds of the observations that every kind run of a G1 case can have,
// whatever its case observes.
const (
	nodeLogs      = "dra-voip-node-logs"
	coolingRead   = "cooling-read-to-cas"
	metricsServed = "metrics-served"
)

var everyRun = []string{nodeLogs, coolingRead, metricsServed}

// Judge sets the verdict from the observations. A case's precondition,
// the observation whose kind ends in -precondition, decides it when it is
// a fail or void; otherwise a fail makes it FAIL and a void INVALID, but
// for an unreached one. A result that is not a known one counts as a void,
// and a fail or void without a reason counts too. A run in which nothing
// holds, or only what everyRun names, does not pass. The cause of a FAIL
// or an INVALID is unknown until looked into.
func (r *VariantRun) Judge() {
	obs := r.Observations
	if i := slices.IndexFunc(obs, func(o Observation) bool {
		return strings.HasSuffix(o.Kind, "-precondition") && (o.Result == "fail" || o.Result == "void")
	}); i >= 0 {
		obs = obs[i : i+1]
	}
	var fails, voids []runjson.Reason
	held := false
	for _, o := range obs {
		why := o.Reasons
		if len(why) == 0 {
			why = []runjson.Reason{runjson.Reason(fmt.Sprintf("observation-requirement/%s: %s without a reason", o.Kind, o.Result))}
		}
		switch o.Result {
		case "holds":
			held = held || !slices.Contains(everyRun, o.Kind)
		case "fail":
			fails = append(fails, why...)
		case "void":
			if !unreached(o) {
				voids = append(voids, why...)
			}
		default:
			voids = append(voids, runjson.Reason(fmt.Sprintf("observation-requirement/%s: unknown result %+q", o.Kind, o.Result)))
		}
	}
	if !held && len(voids) == 0 {
		voids = append(voids, "observation-requirement/verdict: no observation holds")
	}
	r.Verdict = &runjson.Verdict{Value: "PASS"}
	switch {
	case len(fails) > 0:
		r.Verdict = &runjson.Verdict{Value: "FAIL", Cause: "unknown", Reasons: fails}
	case len(voids) > 0:
		r.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "unknown", Reasons: voids}
	}
}

// JudgeFiles adds to r the observations of judge on the files a run of
// caseID left in dir, sets r's verdict, and writes them to
// out/verdict.json, which names the files of dir from there. A file judge
// cannot read voids the run, unless what judge observed beside the error
// fails it. A judge that made no observation voids it too.
func (r *VariantRun) JudgeFiles(caseID, dir, out string, judge func(dir string) ([]Observation, error)) error {
	obs, err := judge(dir)
	if err == nil && len(obs) == 0 {
		err = errors.New("the judge made no observation")
	}
	if err != nil {
		kind := strings.ToLower(caseID) + "-evidence"
		obs = append(obs, Observation{Kind: kind, Result: "void", Reasons: []runjson.Reason{runjson.Reason("observation-requirement/" + kind + ": " + err.Error())}})
	}
	r.Observations = append(r.Observations, obs...)
	// verdict.json may be published, and dir is a path on the host.
	for _, o := range r.Observations {
		for i, why := range o.Reasons {
			o.Reasons[i] = runjson.Reason(strings.ReplaceAll(string(why), dir+"/", ""))
		}
	}
	r.Judge()
	b, err := json.MarshalIndent(struct {
		Case         string           `json:"case"`
		Observations []Observation    `json:"observations"`
		Verdict      *runjson.Verdict `json:"verdict"`
	}{caseID, r.Observations, r.Verdict}, "", "  ")
	if err != nil {
		return err
	}
	return labctl.WriteFile(filepath.Join(out, "verdict.json"), append(b, '\n'))
}

// ReadCluster sets r's cluster from the cluster.json in dir, the kernel
// and container runtime of each of its nodes, and the Go of this test. A
// node without either is an error. A lab node is a VM; kind's nodes share
// the host's kernel, which run-v3 records under the role ci-runner. For
// kind it also sets the host's CPU model, or leaves it empty when
// /proc/cpuinfo gives none.
func (r *VariantRun) ReadCluster(dir string) error {
	b, err := os.ReadFile(filepath.Join(dir, "cluster.json"))
	if err != nil {
		return err
	}
	var c struct {
		Nodes []struct {
			Name     string
			NodeInfo struct{ KernelVersion, ContainerRuntimeVersion string }
		}
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return fmt.Errorf("%s/cluster.json: %w", dir, err)
	}
	r.Cluster = b
	var runtimes []string
	for i, n := range c.Nodes {
		switch {
		case n.NodeInfo.KernelVersion == "":
			return fmt.Errorf("%s/cluster.json: node %s has no kernelVersion", dir, n.Name)
		case n.NodeInfo.ContainerRuntimeVersion == "":
			return fmt.Errorf("%s/cluster.json: node %s has no containerRuntimeVersion", dir, n.Name)
		}
		switch {
		case r.Environment == "lab":
			r.Build.Kernels = append(r.Build.Kernels, runjson.Kernel{Host: runjson.Name(n.Name), Role: "vm", Release: n.NodeInfo.KernelVersion})
		case i == 0:
			r.CPUModel, _ = g0a.CPUModel()
			r.Build.Kernels = append(r.Build.Kernels, runjson.Kernel{Host: "ci-runner", Role: "ci-runner", Release: n.NodeInfo.KernelVersion})
		}
		if v := strings.Replace(n.NodeInfo.ContainerRuntimeVersion, "://", " ", 1); !slices.Contains(runtimes, v) {
			runtimes = append(runtimes, v)
		}
	}
	r.Build.Tools.Go, r.Build.Tools.ContainerRuntime = runtime.Version(), strings.Join(runtimes, ", ")
	return nil
}

// Write writes the run.json of r to dir; it is never rewritten. Each
// injection counts as a fault, a drop's release too.
func (r *VariantRun) Write(dir string) error {
	r.Events.FaultInjections = len(r.Injections)
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return labctl.CreateFile(filepath.Join(dir, "run.json"), append(b, '\n'))
}
