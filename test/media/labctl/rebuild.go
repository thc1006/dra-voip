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

package labctl

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// RebuildOptions are the choices of labctl rebuild: how each lab is built,
// how many cycles run, and whether each ends with an M01 call of Duration
// by the g0run at G0run, which gets Lock, the lab lock, as fd 3.
type RebuildOptions struct {
	Up       UpOptions
	Times    int
	M01      bool
	G0run    string
	Duration time.Duration
	Lock     *os.File
}

// M01Result is the M01 run of a rebuild cycle. Dir is its evidence
// directory, relative to the evidence directory. ExitStatus is -1 if
// g0run did not start or was left running. SmokeOK holds only if
// g0run exited 0, the run's verdict and gate records are of this run
// and build, whole, and pass, and its run.json validates and is of this
// run and lab commit. ConvergenceSeconds is how long the run waited for
// chrony, from the gate record.
type M01Result struct {
	RunID              string  `json:"runID"`
	Dir                string  `json:"dir"`
	ExitStatus         int     `json:"exitStatus"`
	SmokeOK            bool    `json:"smokeOK"`
	VerdictSHA256      string  `json:"verdictSHA256"`
	GatesSHA256        string  `json:"gatesSHA256"`
	RunJSONSHA256      string  `json:"runJSONSHA256"`
	ConvergenceSeconds float64 `json:"convergenceSeconds"`
}

// rebuildSchema is the schema of RebuildRecord.
const rebuildSchema = 4

// RebuildRecord is G0/lab-build/rebuild-<buildID>.json in the evidence
// directory: one cycle from the running lab of PrevBuildID to the lab of
// BuildID. Seconds runs from the start of down to the end of the last
// phase, on the monotonic clock. A failure is told only by the Error of
// its Phase.
type RebuildRecord struct {
	Schema         int                `json:"schema"`
	Attempt        int                `json:"attempt"`
	PrevBuildID    string             `json:"prevBuildID"`
	BuildID        string             `json:"buildID"`
	Commit         string             `json:"commit"`
	HostRole       string             `json:"hostRole"`
	Start          time.Time          `json:"start"`
	End            time.Time          `json:"end"`
	Seconds        float64            `json:"seconds"`
	StartInventory InventoryCount     `json:"startInventory"`
	Phases         []lab.Phase        `json:"phases"`
	Residue        lab.ResidueSummary `json:"residue"`
	// KeysDiffer is whether the build's known_hosts differs from the
	// previous build's, by SHA-256; ControlPlaneSame whether the control
	// plane's kubeadm images have the config digests the previous build
	// record gives; PackagesDiffer names the VMs whose install-done is not
	// that of the VM of that name in the previous build, if up succeeded and
	// the previous build.json was read. CompareErrors say why a file the
	// record hashes was not read.
	KeysDiffer           bool              `json:"keysDiffer"`
	PrevKnownHostsSHA256 string            `json:"prevKnownHostsSHA256"`
	KnownHostsSHA256     string            `json:"knownHostsSHA256"`
	ControlPlaneSame     bool              `json:"controlPlaneSame"`
	PrevBuildSHA256      string            `json:"prevBuildSHA256"`
	PrevControlPlane     map[string]string `json:"prevControlPlane"`
	ControlPlane         map[string]string `json:"controlPlane"`
	PackagesDiffer       []string          `json:"packagesDiffer"`
	CompareErrors        []string          `json:"compareErrors,omitempty"`
	M01                  *M01Result        `json:"m01"`
	// HostInputs and Downloads are where a cycle that reached up took the
	// inputs from, also when up failed. The host's page cache is never
	// dropped.
	HostInputs       []Input `json:"hostInputs"`
	Downloads        []Input `json:"downloads"`
	PageCacheDropped bool    `json:"pageCacheDropped"`
	// OK is whether every phase passed; Counted whether the cycle also
	// counts as a lab rebuild: new keys, the same control plane and an M01
	// run that counts.
	OK      bool `json:"ok"`
	Counted bool `json:"counted"`
}

// Input is an input of a rebuild cycle: a file already on the lab host,
// named File there, with its SHA-256, or a download at the pinned Version
// or File, with the pinned SHA-256 if there is one.
type Input struct {
	Name    string `json:"name"`
	File    string `json:"file,omitempty"`
	Version string `json:"version,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
}

// InventoryCount is the lab a rebuild cycle starts from. ImageBytes is
// the disk space its files in lab.ImageDir take.
type InventoryCount struct {
	Domains       int   `json:"domains"`
	ActiveDomains int   `json:"activeDomains"`
	Networks      int   `json:"networks"`
	Snapshots     int   `json:"snapshots"`
	Table         bool  `json:"table"`
	ImageBytes    int64 `json:"imageBytes"`
}

// Failure returns the first phase that failed and its error.
func (r RebuildRecord) Failure() (phase, reason string) {
	for _, p := range r.Phases {
		if !p.OK {
			return p.Name, p.Error
		}
	}
	return "", ""
}

// Rebuild runs o.Times cycles in a row, each from a whole running lab of
// the current build: down, the residue check, up and, with o.M01, an M01
// run. It writes a record of each, and stops with the lab as it is after
// a cycle that failed, kept the host keys or changed the control plane
// images.
func Rebuild(ctx context.Context, e Env, o RebuildOptions) ([]RebuildRecord, error) {
	if !commitRE.MatchString(commit) {
		return nil, fmt.Errorf("lab rebuild: labctl was built without a full commit ID (%q)", commit)
	}
	var recs []RebuildRecord
	for n := 1; n <= o.Times; n++ {
		if err := ctx.Err(); err != nil {
			return recs, fmt.Errorf("lab rebuild %d: %w", n, err)
		}
		r, err := rebuildOnce(ctx, e, o, n)
		if err != nil {
			return recs, fmt.Errorf("lab rebuild %d: %w", n, err)
		}
		recs = append(recs, r)
		if err := writeRebuild(e, r); err != nil {
			return recs, err
		}
		if !r.OK {
			phase, reason := r.Failure()
			return recs, fmt.Errorf("lab rebuild %d: %s: %s", n, phase, reason)
		}
		if !r.KeysDiffer || !r.ControlPlaneSame {
			return recs, fmt.Errorf("lab rebuild %d: the cycle does not count: keys differ %v, control plane same %v %q",
				n, r.KeysDiffer, r.ControlPlaneSame, r.CompareErrors)
		}
	}
	return recs, nil
}

// rebuildOnce runs cycle n. It fails without a record if the lab is not
// one to start from, or the host could not build it again.
func rebuildOnce(ctx context.Context, e Env, o RebuildOptions, n int) (RebuildRecord, error) {
	s, inv, err := startingLab(ctx, e)
	if err != nil {
		return RebuildRecord{}, fmt.Errorf("%w; build one with labctl up and labctl snapshot", err)
	}
	if err := checkQEMUGenID(ctx, e); err != nil {
		return RebuildRecord{}, err
	}
	// Space is for up to check, once the old lab is gone.
	hs, raw, err := ReadHostState(ctx, e, "before:down")
	if err != nil {
		return RebuildRecord{}, err
	}
	if why := checkHost(ctx, e, hs, raw); len(why) > 0 {
		return RebuildRecord{}, errors.New(strings.Join(why, "\n"))
	}
	r := RebuildRecord{Schema: rebuildSchema, Attempt: n, PrevBuildID: s.Current.StateFile.BuildID, Commit: commit,
		HostRole: lab.HostRole, StartInventory: inv}
	// Down removes the keys; build.json stays.
	r.PrevKnownHostsSHA256 = r.fileSHA256("previous known_hosts", knownHosts(e, r.PrevBuildID))
	var prev lab.BuildRecord
	r.PrevBuildSHA256 = r.fileSHA256("previous build.json", filepath.Join(buildDir(e.StateDir, r.PrevBuildID), "build.json"), &prev)
	r.PrevControlPlane = controlPlaneImages(prev)
	hostFiles, downloads, cache := inputSources(o)

	start := e.Now()
	step := func(name string, f func() error) bool {
		t := e.Now()
		err := f()
		r.Phases = append(r.Phases, phaseOf(name, t, e.Now(), err))
		return err == nil
	}
	var t *teardown
	var b lab.BuildRecord
	r.OK = step("down", func() error {
		t, err = prepareDown(ctx, e, DownOptions{})
		if err == nil {
			err = t.remove(ctx)
		}
		return err
	}) && step("residue", func() error {
		r.Residue, err = t.finish(ctx)
		return err
	})
	reachedUp := r.OK
	if r.OK {
		b, err = Up(ctx, e, o.Up)
		r.BuildID, r.Phases = b.BuildID, append(r.Phases, b.Phases...)
		if err != nil && !slices.ContainsFunc(b.Phases, func(p lab.Phase) bool { return !p.OK }) {
			// Up failed between phases, as in publishing: the phase
			// before takes the error.
			name := "prereq"
			if len(b.Phases) > 0 {
				name = b.Phases[len(b.Phases)-1].Name
			}
			r.Phases = append(r.Phases, phaseOf(name, e.Now(), e.Now(), err))
		}
		r.KnownHostsSHA256 = r.fileSHA256("known_hosts", knownHosts(e, r.BuildID))
		r.KeysDiffer = r.PrevKnownHostsSHA256 != "" && r.KnownHostsSHA256 != "" && r.KnownHostsSHA256 != r.PrevKnownHostsSHA256
		r.ControlPlane = controlPlaneImages(b)
		r.ControlPlaneSame = len(r.ControlPlane) > 0 && maps.Equal(r.ControlPlane, r.PrevControlPlane)
		r.OK = err == nil
		if r.OK && r.PrevBuildSHA256 != "" {
			r.PackagesDiffer = packagesDiffer(prev, b)
		}
	}
	if r.OK && o.M01 {
		r.M01 = &M01Result{}
		r.OK = step("m01", func() error { return runM01(ctx, e, o, b, r.M01) })
	}
	r.Counted = r.OK && r.KeysDiffer && r.ControlPlaneSame && r.M01 != nil && r.M01.SmokeOK
	end := e.Now()
	r.Start, r.End, r.Seconds = start.UTC(), end.UTC(), end.Sub(start).Seconds()
	if reachedUp {
		// Hashed only now, so that the timed cycle does not read them.
		for _, in := range hostFiles {
			// Up downloads a cached file again when its hash is wrong.
			if c, ok := cache[in.Name]; ok {
				if fi, err := os.Stat(in.File); err == nil && !os.SameFile(c.before, fi) {
					downloads = append(downloads, c.download)
					continue
				}
			}
			in.SHA256, in.File = r.fileSHA256("input "+in.Name, in.File), filepath.Base(in.File)
			r.HostInputs = append(r.HostInputs, in)
		}
		for _, im := range b.Images {
			if im.Kind == "archive" {
				r.HostInputs = append(r.HostInputs, Input{Name: im.Name, File: im.Archive, SHA256: im.ArchiveSHA256})
			}
		}
		r.Downloads = downloads
	}
	return r, nil
}

// cachedInput is a file of ~/.cache/dra-voip-lab that a cycle takes from
// the lab host: before is the file before the cycle, and download how the
// cycle records it if up downloads it again.
type cachedInput struct {
	before   os.FileInfo
	download Input
}

// inputSources returns the inputs of a cycle of o: the files on the lab
// host, with File their path, and the downloads at the pinned versions. Up
// keeps the base image and the flannel manifest once downloaded, so
// whether they are files depends on the host before the cycle; cache maps
// the name of each such file to its cachedInput. The image archives come
// from the build record.
func inputSources(o RebuildOptions) (files, downloads []Input, cache map[string]cachedInput) {
	v := versions()
	cache = map[string]cachedInput{}
	cached := func(file string, d Input) {
		p, err := cacheFile(file)
		fi, serr := os.Stat(p)
		if err != nil || errors.Is(serr, fs.ErrNotExist) {
			downloads = append(downloads, d)
			return
		}
		files = append(files, Input{Name: d.Name, File: p})
		if serr == nil {
			cache[d.Name] = cachedInput{fi, d}
		}
	}
	if o.Up.BaseImage != "" {
		files = append(files, Input{Name: "base-image", File: o.Up.BaseImage})
	} else {
		cached(lab.BaseImageName, Input{Name: "base-image", File: lab.BaseImageName})
	}
	cached(flannelFile(v), Input{Name: "flannel-manifest", Version: v.Flannel, SHA256: v.FlannelManifestSHA256})
	for _, name := range []string{"labctl", "resp", "probe"} {
		p, _ := besideLabctl(name) // a failure shows as a missing file
		files = append(files, Input{Name: name, File: p})
	}
	if o.M01 {
		files = append(files, Input{Name: "g0run", File: o.G0run})
	}
	return files, append(downloads,
		Input{Name: "debian-packages", Version: v.DebianSnapshot},
		Input{Name: "containerd", Version: v.Containerd, SHA256: v.ContainerdSHA256},
		Input{Name: "runc", Version: v.Runc, SHA256: v.RuncSHA256},
		Input{Name: "kubeadm", Version: v.KubeDeb, SHA256: v.KubeadmDebSHA256},
		Input{Name: "kubelet", Version: v.KubeDeb, SHA256: v.KubeletDebSHA256},
		Input{Name: "kubectl", Version: v.KubeDeb, SHA256: v.KubectlDebSHA256},
		Input{Name: "cri-tools", Version: v.CRIToolsDeb, SHA256: v.CRIToolsSHA256},
		Input{Name: "kubernetes-cni", Version: v.KubernetesCNIDeb, SHA256: v.KubernetesCNISHA256},
		Input{Name: "kubernetes-key", Version: v.K8sKeyFingerprint},
		Input{Name: "control-plane-images", Version: v.Kubernetes},
		Input{Name: "kamailio", Version: kamailiocfg.Image},
		Input{Name: "flannel", Version: v.FlannelImage},
		Input{Name: "flannel-cni-plugin", Version: v.FlannelCNIImage}), cache
}

// m01RunID and m01G0run make the run ID of an M01 and run its g0run;
// tests replace them.
var m01RunID, m01G0run = lab.NewRunID, runG0run

// runM01 runs g0run lab m01 on build under a new run ID and fills m
// from its exit status and the records it wrote. It fails unless
// m.SmokeOK.
func runM01(ctx context.Context, e Env, o RebuildOptions, build lab.BuildRecord, m *M01Result) error {
	m.RunID = m01RunID()
	if !lab.RunIDForm.MatchString(m.RunID) {
		return fmt.Errorf("m01/run-id: run ID %q is not of the form 20060102T150405Z-abcd", m.RunID)
	}
	m.Dir = filepath.Join("G0", m.RunID)
	dir := filepath.Join(e.EvidenceDir, m.Dir)
	code, err := m01G0run(ctx, []string{o.G0run, "lab", "m01", "-state", e.StateDir, "-out", dir, "-run-id", m.RunID,
		"-duration", o.Duration.String(), "-lock-fd", "3"}, []*os.File{o.Lock})
	m.ExitStatus = code
	if err != nil {
		return fmt.Errorf("m01/g0run: %w", err)
	}
	var why []string
	if code != 0 {
		why = append(why, fmt.Sprintf("m01/exit-status: g0run exited %d", code))
	}
	var v lab.FinalVerdict
	b, err := os.ReadFile(filepath.Join(dir, "lab", "verdict.json"))
	if err == nil {
		m.VerdictSHA256 = hexSHA256(b)
		err = decodeStrict(b, &v)
	}
	if err == nil {
		err = v.Check(build.BuildID, m.RunID)
	}
	if err == nil && !v.OK {
		err = errors.New("the verdict does not hold")
	}
	if err != nil {
		why = append(why, "m01/verdict: "+err.Error())
	}
	var g lab.GatesRecord
	b, err = os.ReadFile(filepath.Join(dir, "lab", "gates.json"))
	if err == nil {
		m.GatesSHA256 = hexSHA256(b)
		err = decodeStrict(b, &g)
	}
	if err == nil {
		err = g.Validate(build.BuildID, m.RunID, lab.GateNames, clockVMs(e.Lab))
	}
	if err == nil && !g.Passed() {
		err = errors.New("not every gate ran and passed")
	}
	if err != nil {
		why = append(why, "m01/gates: "+err.Error())
	}
	m.ConvergenceSeconds = g.ConvergenceWallSeconds
	var rj runjson.Run
	b, err = os.ReadFile(filepath.Join(dir, "run.json"))
	if err == nil {
		m.RunJSONSHA256 = hexSHA256(b)
		rj, err = runjson.Decode(bytes.NewReader(b))
	}
	if err == nil && (string(rj.RunID) != m.RunID || string(rj.Commits.Lab) != build.Commit) {
		err = fmt.Errorf("of run %s on lab commit %s", rj.RunID, rj.Commits.Lab)
	}
	if err != nil {
		why = append(why, "m01/run-json: "+err.Error())
	}
	if m.SmokeOK = len(why) == 0; !m.SmokeOK {
		return errors.New(strings.Join(why, "\n"))
	}
	return nil
}

// g0runGrace covers g0run's two minutes of stops and two of teardown.
var g0runGrace = 5 * time.Minute

// runG0run runs argv in a process group of its own, with stdin from
// /dev/null and extra from fd 3 on, and returns its exit status. When ctx
// ends it sends the process one SIGINT, never SIGKILL, so that g0run can
// tear its run down. A process still running g0runGrace later is left
// running, kept in leftRunning, and is an error; so is one that did not
// start. Both give -1.
func runG0run(ctx context.Context, argv []string, extra []*os.File) (int, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr, cmd.ExtraFiles = os.Stdout, os.Stderr, extra
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return -1, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return exitStatus(err), nil
	case <-ctx.Done():
	}
	_ = cmd.Process.Signal(os.Interrupt)
	select {
	case err := <-done:
		return exitStatus(err), nil
	case <-time.After(g0runGrace):
	}
	ticks, _ := startTicks(cmd.Process.Pid)
	leftRunning.Lock()
	leftRunning.procs = append(leftRunning.procs, JobProc{PID: cmd.Process.Pid, StartTicks: ticks})
	leftRunning.Unlock()
	return -1, fmt.Errorf("g0run (pid %d, start %d) did not exit within %v of SIGINT; it still holds the lab lock",
		cmd.Process.Pid, ticks, g0runGrace)
}

// fileSHA256 returns the SHA-256 of the file at p and decodes it into v,
// if given; without v it reads the file as a stream. A failure is added to
// r.CompareErrors under what, without the path, and gives "".
func (r *RebuildRecord) fileSHA256(what, p string, v ...any) string {
	var sum string
	var err error
	if len(v) == 0 {
		sum, err = lab.FileSHA256(p)
	} else {
		var b []byte
		if b, err = os.ReadFile(p); err == nil {
			sum, err = hexSHA256(b), decodeStrict(b, v[0])
		}
	}
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		err = pe.Err
	}
	if err != nil {
		r.CompareErrors = append(r.CompareErrors, what+": "+err.Error())
		return ""
	}
	return sum
}

// clockVMs are the VMs whose clocks an M01 run converts: those of its two
// UAs, ua-1 and ua-2, which g0run gives in this order.
func clockVMs(l lab.Lab) []string {
	var vms []string
	for _, v := range l.VMs {
		if v.Role == lab.RoleUA {
			vms = append(vms, v.Name)
		}
	}
	return vms
}

// knownHosts is the ssh known_hosts file of build buildID.
func knownHosts(e Env, buildID string) string {
	return filepath.Join(buildDir(e.StateDir, buildID), "ssh", "known_hosts")
}

// controlPlaneImages maps the kubeadm images of the control plane VM to
// their config digests.
func controlPlaneImages(b lab.BuildRecord) map[string]string {
	m := map[string]string{}
	for _, v := range b.VMs {
		for _, im := range v.Packages.KubeadmImages {
			if im.Target == lab.RoleControlPlane {
				m[im.Ref] = im.ConfigDigest
			}
		}
	}
	return m
}

// packagesDiffer returns the VMs of b whose install-done, which lists what
// dpkg installed, is not that of the VM of the same name in prev.
func packagesDiffer(prev, b lab.BuildRecord) []string {
	var names []string
	for _, v := range b.VMs {
		if !slices.ContainsFunc(prev.VMs, func(p lab.VMRecord) bool { return p.Name == v.Name && p.DpkgSHA256 == v.DpkgSHA256 }) {
			names = append(names, v.Name)
		}
	}
	return names
}

// startingLab checks that the host holds the whole lab of the current
// build and nothing else of the lab: every VM running and with its base
// snapshot, both networks active and the table loaded. It counts what it
// found.
func startingLab(ctx context.Context, e Env) (State, InventoryCount, error) {
	var n InventoryCount
	s, err := LoadState(e.StateDir)
	if err != nil {
		return s, n, err
	}
	if s.Current == nil || s.Pending != nil {
		return s, n, errors.New("no current lab build, or one pending")
	}
	id := s.Current.StateFile.BuildID
	f, err := Discover(ctx, e)
	if err != nil {
		return s, n, err
	}
	v, err := Classify(ctx, e, f, s)
	if err != nil {
		return s, n, err
	}
	if why := slices.Concat(v.Foreign, v.Unknown, v.Consumers); len(why) > 0 {
		return s, n, fmt.Errorf("the lab is not build %s's alone: %q", id, why)
	}
	snap, err := ReadSnapshotStatus(e.StateDir, id)
	if err != nil {
		return s, n, err
	}
	if !snap.Baseline {
		return s, n, fmt.Errorf("lab build %s has no complete base snapshot", id)
	}
	var notRunning []string
	for _, d := range f.Domains {
		n.Domains++
		if d.Active {
			n.ActiveDomains++
		}
		if d.Active && d.State != "running" {
			notRunning = append(notRunning, d.Name+" is "+d.State)
		}
		base, err := e.baseSnapshot(ctx, d.Name)
		if err != nil {
			return s, n, err
		}
		if base != nil && base.Description == snap.Generation {
			n.Snapshots++
		}
	}
	if len(notRunning) > 0 {
		return s, n, fmt.Errorf("lab VMs not running: %s", strings.Join(notRunning, ", "))
	}
	active := 0
	for _, nw := range f.Networks {
		n.Networks++
		if nw.Active {
			active++
		}
	}
	n.Table = f.Table.Present
	for _, ff := range f.Files {
		fi, err := lstat(ff.Path)
		if err != nil {
			return s, n, err
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			n.ImageBytes += st.Blocks * 512
		}
	}
	vms := len(e.Lab.Names())
	if n.Domains != vms || n.ActiveDomains != vms || n.Snapshots != vms || snap.InProgress ||
		n.Networks != len(e.Lab.Networks()) || active != n.Networks || !n.Table {
		return s, n, fmt.Errorf("the lab of build %s is not whole and running: %+v, %d networks active, snapshot %+v", id, n, active, snap)
	}
	return s, n, nil
}

// writeRebuild writes r as rebuild-<buildID>.json, or as
// rebuild-after-<PrevBuildID>-<Start>.json when the cycle stopped before
// up named a build: whole in the state directory's rebuilds, and to
// G0/lab-build in the evidence directory with only the reason codes of
// phase errors. It never replaces a record.
func writeRebuild(e Env, r RebuildRecord) error {
	name := "rebuild-" + r.BuildID + ".json"
	if r.BuildID == "" {
		name = "rebuild-after-" + r.PrevBuildID + "-" + r.Start.Format("20060102T150405Z") + ".json"
	}
	state, ev := filepath.Join(e.StateDir, "rebuilds"), filepath.Join(e.EvidenceDir, "G0", "lab-build")
	for _, d := range []string{state, ev} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		// The lab lock keeps another labctl from writing one meanwhile.
		if _, err := os.Lstat(filepath.Join(d, name)); err == nil {
			return fmt.Errorf("rebuild record %s exists already", name)
		}
	}
	if err := lab.WriteRecord(filepath.Join(state, name), r); err != nil {
		return err
	}
	r.Phases = slices.Clone(r.Phases)
	for i := range r.Phases {
		r.Phases[i].Error = reasonCodes(r.Phases[i].Error)
	}
	return lab.WriteRecord(filepath.Join(ev, name), r)
}

// reasonCode is the category and gate that start a line of an error, as
// in precondition/not-clean.
var reasonCode = regexp.MustCompile(`(?m)^([a-z][a-z-]*/[a-z0-9][a-z0-9-]*):`)

// reasonCodes returns the reason codes of error text s, the rest of which
// may name other domains, tables and paths of the host; unclassified if
// it has none.
func reasonCodes(s string) string {
	if s == "" {
		return ""
	}
	var codes []string
	for _, m := range reasonCode.FindAllStringSubmatch(s, -1) {
		if !slices.Contains(codes, m[1]) {
			codes = append(codes, m[1])
		}
	}
	if len(codes) == 0 {
		return "unclassified"
	}
	return strings.Join(codes, "; ")
}
