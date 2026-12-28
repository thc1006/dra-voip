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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/bridgenf"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// LabState is the lab host as hack/lab/d11.sh saved it at one step of a
// D11-G1 variant: when, its bridge netfilter reading, the hash of the
// host's state, the commit the lab was built from, the host's kernel
// release and its platform.
type LabState struct {
	At         time.Time
	Bridge     bridgenf.State
	HostSHA256 runjson.SHA256
	Commit     runjson.Commit
	LabHost
}

// LabHost is what host_platform in hack/lab/lib.sh reads of the lab host.
type LabHost struct {
	KernelRelease string
	Platform      runjson.Platform
}

// labValue reads file name without its outer white space, and adds an
// error to errs when it cannot be read or is empty.
func labValue(read func(name string) ([]byte, error), name string, errs *[]error) string {
	b, err := read(name)
	v := strings.TrimSpace(string(b))
	if err == nil && v == "" {
		err = fmt.Errorf("%s is empty", name)
	}
	*errs = append(*errs, err)
	return v
}

// ReadLabHost reads the files of host_platform; read returns a file's
// bytes by name. An empty value is an error.
func ReadLabHost(read func(name string) ([]byte, error)) (LabHost, error) {
	var errs []error
	value := func(name string) string { return labValue(read, name, &errs) }
	h := LabHost{KernelRelease: value("kernel-release.txt"),
		Platform: runjson.Platform{Libvirt: value("libvirt-version.txt"), QEMU: value("qemu-version.txt"), CPUModel: value("cpu-model.txt")}}
	return h, errors.Join(errs...)
}

// NoteLabHost adds the lab host's kernel and sets the platform.
func (r *VariantRun) NoteLabHost(h LabHost) {
	r.Build.Kernels = append(r.Build.Kernels, runjson.Kernel{Host: lab.HostRole, Role: lab.HostRole, Release: h.KernelRelease})
	r.Build.Platform = &h.Platform
}

// labBridges are the bridges of the lab.
var labBridges = []string{lab.MediaBridge, lab.MgmtBridge}

// ReadLabState reads a step's state from the files d11.sh saved for it;
// read returns a file's bytes by name.
func ReadLabState(read func(name string) ([]byte, error)) (LabState, error) {
	var errs []error
	file := func(name string) []byte {
		b, err := read(name)
		errs = append(errs, err)
		return b
	}
	text := func(name string) string { return strings.TrimSpace(string(file(name))) }
	value := func(name string) string { return labValue(read, name, &errs) }
	var s LabState
	var err error
	s.At, err = time.Parse(time.RFC3339Nano, text("at.txt"))
	errs = append(errs, err)
	s.HostSHA256, s.Commit = runjson.SHA256(value("host-state-sha256.txt")), runjson.Commit(value("lab-commit.txt"))
	s.LabHost, err = ReadLabHost(read)
	errs = append(errs, err)
	b := &s.Bridge
	b.BrNetfilterLoaded, b.NFConntrackBridgeLoaded = bridgenf.ParseLsmod(value("lsmod.txt"))
	calls := map[string]string{}
	for l := range strings.Lines(text("bridge-nf-call.txt")) {
		if name, v, ok := strings.Cut(strings.TrimSpace(l), " "); ok {
			calls[name] = v
		}
	}
	b.Global, err = bridgenf.ReadGlobal(func(name string) ([]byte, error) {
		if v, ok := calls[name]; ok {
			return []byte(v), nil
		}
		return nil, fs.ErrNotExist
	})
	errs = append(errs, err)
	b.Bridges = map[string]bridgenf.Flags{}
	for _, br := range labBridges {
		name, f, err := bridgenf.ParseLink(file("link-" + br + ".json"))
		b.Bridges[name] = f
		errs = append(errs, err)
	}
	b.BridgeCtRules, err = bridgenf.BridgeCtRules(file("bridge-ruleset.json"))
	return s, errors.Join(append(errs, err)...)
}

// D11Lab is the lab block of a D11-G1 run from the lab host before and
// after it. The run's files hold the lab's nft table as nft-ruleset and
// the two bridge netfilter readings as bridge-netfilter-before and
// bridge-netfilter-after. D11-G1 applies no netem.
func D11Lab(before, after LabState) *runjson.Lab {
	a := after.Bridge.Record(after.At, "bridge-netfilter-after", labBridges)
	return &runjson.Lab{NFTRuleset: "nft-ruleset", HostStateSHA256: before.HostSHA256,
		BridgeNetfilter: runjson.BridgeNetfilterState{Before: before.Bridge.Record(before.At, "bridge-netfilter-before", labBridges),
			After: &a, Changed: len(bridgenf.Changed(before.Bridge, after.Bridge)) > 0}}
}

// StageImages are the records of the images in D11-G1's stage: one by
// hack/build-images.sh for each Go image, and the go version -m output
// of the dravoip_faults binary that register-early's node image adds.
var StageImages = []string{"dra-voip-node.json", "voip-controller.json", "voip-relay.json", "dra-voip-node-faults.buildinfo"}

// RecordLab sets r's lab block, lab commit, lab host kernel and platform
// from the lab host's state that d11.sh saved in dir/raw/lab, and lists
// the files the block names.
func RecordLab(r *VariantRun, dir string) error {
	var steps [2]LabState
	for i, step := range []string{"before", "after"} {
		s, err := ReadLabState(func(name string) ([]byte, error) {
			return os.ReadFile(filepath.Join(dir, "raw", "lab", step, name))
		})
		if err != nil {
			return fmt.Errorf("lab state %s: %w", step, err)
		}
		b, err := json.MarshalIndent(s.Bridge, "", "  ")
		if err == nil {
			err = r.Save(dir, runjson.ID("bridge-netfilter-"+step), "bridge-netfilter", "lab/"+step+"/bridge-netfilter.json", append(b, '\n'))
		}
		// The qdiscs show that no netem was applied.
		if q, qerr := os.ReadFile(filepath.Join(dir, "raw", "lab", step, "qdiscs.txt")); err == nil {
			err = errors.Join(qerr, r.Save(dir, runjson.ID("qdiscs-"+step), "harness-log", "raw/lab/"+step+"/qdiscs.txt", q))
		}
		if err != nil {
			return err
		}
		steps[i] = s
	}
	b, err := os.ReadFile(filepath.Join(dir, "raw", "lab", "before", "nft-ruleset.txt"))
	if err == nil {
		err = r.Save(dir, "nft-ruleset", "nft-ruleset", "raw/lab/before/nft-ruleset.txt", b)
	}
	if err != nil {
		return err
	}
	r.Lab, r.Commits.Lab = D11Lab(steps[0], steps[1]), steps[0].Commit
	r.NoteLabHost(steps[0].LabHost)
	return nil
}

// NotRecorded adds a void observation of kind for err, which left the
// run's evidence incomplete. A PASS becomes INVALID; any other verdict
// stays, with the reason beside it.
func (r *VariantRun) NotRecorded(kind string, err error) {
	c := check{kind: kind}
	c.voidf("execution", "%s", strings.ReplaceAll(err.Error(), "\n", "; "))
	o := c.done()
	r.Observations = append(r.Observations, o)
	if r.Verdict.Value == "PASS" {
		r.Verdict = &runjson.Verdict{Value: "INVALID", Cause: "unknown"}
	}
	r.Verdict.Reasons = append(r.Verdict.Reasons, o.Reasons...)
}

// RecordRanOn sets what a D11-G1 run ran on from the files d11.sh saved
// in dir/raw, and lists the files: the cluster as installed, the CDI
// module of each worker's containerd, the images and witness sources of
// the Pods in the API snapshots before and after the reset with the
// cdiVersion of worker-a's specs then, and the self-check of each
// dra-voip-node process in the logs; followedLog stands in for a previous
// log that the reset cut. Our images are the localhost/dra-voip
// ones d11.sh listed on worker-a, by the digest references the chart was
// given; images.env's NODE_FAULTS is a test build. Their IDs, and their
// upstreams from the labels hack/build-images.sh checks, come from
// worker-a's crictl. A built image without the labels is an error. So is,
// in a formal run, one built from this repository's code whose commit
// label is not r's test commit.
// worker-a's boot IDs come from its boot-id.txt files, which the case's
// judge lists; one that is not there leaves its boot ID empty.
func RecordRanOn(r *VariantRun, dir string) error {
	if err := r.ReadCluster(filepath.Join(dir, "raw")); err != nil {
		return err
	}
	read := func(id runjson.ID, kind runjson.FileKind, name string) ([]byte, error) {
		b, err := os.ReadFile(filepath.Join(dir, "raw", name))
		if err != nil {
			return nil, err
		}
		return b, r.Save(dir, id, kind, "raw/"+name, b)
	}
	// Each holds the module's line of containerd's build information.
	for _, w := range []string{"worker-a", "worker-b"} {
		b, err := read(runjson.ID("containerd-"+w), "harness-log", "containerd-"+w+".txt")
		if err != nil {
			return err
		}
		info, err := debug.ParseBuildInfo(string(b))
		if err == nil {
			err = r.NoteContainerd(w, info)
		}
		if err != nil {
			return fmt.Errorf("%s's containerd: %w", w, err)
		}
	}
	env, err := read("images-env", "harness-log", "images.env")
	if err != nil {
		return err
	}
	list, err := read("images-worker-a", "harness-log", "images-worker-a.txt")
	if err != nil {
		return err
	}
	names := map[string]string{}
	for l := range strings.Lines(string(env)) {
		k, v, _ := strings.Cut(strings.TrimSpace(l), "=")
		names[k] = v
	}
	b, err := read("images-worker-a-ids", "harness-log", "images-worker-a.json")
	if err != nil {
		return err
	}
	var recs []kind.ImageRecord
	for d := json.NewDecoder(bytes.NewReader(b)); ; {
		var im struct {
			Status struct {
				ID       string
				RepoTags []string
			}
			Info struct {
				ImageSpec struct {
					Config struct{ Labels map[string]string }
				}
			}
		}
		if err := d.Decode(&im); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return fmt.Errorf("images-worker-a.json: %w", err)
		}
		for _, tag := range im.Status.RepoTags {
			rec := kind.ImageRecord{Image: tag, ImageID: strings.TrimPrefix(im.Status.ID, "sha256:")}
			labels := im.Info.ImageSpec.Config.Labels
			rec.Upstream.Version, rec.Upstream.Commit = labels["dra-voip.upstream.version"], labels["dra-voip.upstream.commit"]
			recs = append(recs, rec)
		}
	}
	var ours, tests []string
	var pulled string
	for l := range strings.Lines(string(list)) {
		// "name:tag digest", which d11.sh's digest makes name@digest.
		name, digest, _ := strings.Cut(strings.TrimSpace(l), " ")
		repo, _, _ := strings.Cut(name, ":")
		ours = append(ours, repo+"@"+digest)
		switch name {
		case names["NODE_FAULTS"]:
			tests = append(tests, repo+"@"+digest)
		case names["POSTGRES"]:
			pulled = repo + "@" + digest
		}
	}
	var boots [2]string
	for i, step := range []string{"before", "after"} {
		b, err := read(runjson.ID("snapshot-"+step), "api-snapshot", step+"/snapshot.json")
		if err != nil {
			return err
		}
		if err := r.NotePods(b, ours, tests, recs); err != nil {
			return fmt.Errorf("%s/snapshot.json: %w", step, err)
		}
		specs, err := read(runjson.ID("cdi-specs-"+step), "cdi-spec", step+"/cdi-specs.json")
		if err != nil {
			return err
		}
		if err := r.NoteSpecs(specs); err != nil {
			return fmt.Errorf("%s/cdi-specs.json: %w", step, err)
		}
		if b, err = os.ReadFile(filepath.Join(dir, "raw", step, "boot-id.txt")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		boots[i] = strings.TrimSpace(string(b))
	}
	r.BootIDs = map[string][2]string{"worker-a": boots}
	for _, im := range r.Build.Images {
		// images.env's POSTGRES is pulled, not built, and has no labels.
		if im.Ref != pulled && (im.Upstream.Version == "" || im.Upstream.Commit == "") {
			return fmt.Errorf("%s has no upstream version or commit label", im.Ref)
		}
		// RTPengine's commit is its own project's.
		if own := im.Ref != pulled && im.Name != "rtpengine"; own && r.Purpose == "formal" && string(im.Upstream.Commit) != string(r.Commits.Test) {
			return fmt.Errorf("%s is of commit %q, not %s, in a formal run", im.Ref, im.Upstream.Commit, r.Commits.Test)
		}
	}
	var errs []error
	// worker-a's logs after the reset keep the IDs judgeD11 lists them by.
	for _, l := range []struct{ node, id, name string }{
		{"worker-a", "dra-voip-node-before", "before/dra-voip-node.log"},
		{"worker-a", "dra-voip-node-previous", previousLog},
		{"worker-a", "dra-voip-node-after", "after/dra-voip-node.log"},
		{"worker-b", "dra-voip-node-worker-b", "after/dra-voip-node-worker-b.log"},
	} {
		b, err := read(runjson.ID(l.id), "component-log", l.name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		record, err := ReadEvents(bytes.NewReader(b))
		r.NoteSelfChecks(l.node, record)
		if l.name == previousLog {
			if followed, ok := uncutRecord(dir); ok {
				r.NoteSelfChecks(l.node, followed)
				continue
			}
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", l.name, err))
		}
	}
	return errors.Join(errs...)
}

// previousLog is the log of the boot before as the reset left it, and
// followedLog the copy of it that d11.sh followed until the reset.
const (
	previousLog = "after/dra-voip-node-previous.log"
	followedLog = "before/dra-voip-node-followed.log"
)

// uncutRecord returns the event record in the followedLog under dir, and
// whether it completes the previousLog there: only the last event line of
// previousLog cannot be read, and followedLog is whole, begins with the
// events before that line and goes on with the next one.
func uncutRecord(dir string) ([]events.Event, bool) {
	read := func(name string) (record []events.Event, broken int, last error) {
		b, _ := os.ReadFile(filepath.Join(dir, "raw", name))
		for e, err := range eventLines(bytes.NewReader(b)) {
			if last = err; err != nil {
				broken++
				continue
			}
			record = append(record, e)
		}
		return record, broken, last
	}
	previous, cut, last := read(previousLog)
	followed, broken, _ := read(followedLog)
	n := len(previous)
	same := func(a, b events.Event) bool { return a.Process == b.Process && a.Seq == b.Seq }
	if cut != 1 || last == nil || broken > 0 || gap(followed) > 0 || n == 0 || len(followed) <= n ||
		!slices.EqualFunc(followed[:n], previous, same) || followed[n].Process != previous[n-1].Process {
		return nil, false
	}
	return followed, true
}

// CleanHead returns HEAD's commit of the checkout in dir, or an error
// when the checkout has changes, which a formal run's images lack.
func CleanHead(dir string) (string, error) {
	if _, err := kind.Command(dir, "git", "diff", "--quiet", "HEAD"); err != nil {
		return "", errors.New("a formal run's images are built from HEAD; commit or stash the changes first")
	}
	head, err := kind.Command(dir, "git", "rev-parse", "HEAD")
	return strings.TrimSpace(string(head)), err
}

// FormalImages checks that the stage's records of names are of images
// built from commit head, as a formal run needs. The build information in
// images-baseline is of the baseline builds, any other of the fault build.
func FormalImages(records map[string][]byte, head string, names []string) error {
	var errs []error
	for _, name := range names {
		b, ok := records[name]
		if !ok {
			errs = append(errs, fmt.Errorf("no %s", name))
			continue
		}
		if strings.HasSuffix(name, ".buildinfo") {
			tag := "-tags=dravoip_faults"
			if strings.HasPrefix(name, "images-baseline/") {
				tag = "-tags=dravoip_baseline"
			}
			for _, l := range []string{tag, "vcs.revision=" + head, "vcs.modified=false"} {
				if !strings.Contains(string(b), "\tbuild\t"+l+"\n") {
					errs = append(errs, fmt.Errorf("%s lacks %s", name, l))
				}
			}
			continue
		}
		var rec struct{ Upstream struct{ Commit string } }
		if err := json.Unmarshal(b, &rec); err != nil || rec.Upstream.Commit != head {
			errs = append(errs, fmt.Errorf("%s is of commit %q, not %s: %v", name, rec.Upstream.Commit, head, err))
		}
	}
	return errors.Join(errs...)
}
