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

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g3"
	"github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/labctl"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// labRun is what a Runner needs on the lab of this host: the repository,
// the lab's state directory, the stage that hack/lab/g3.sh installs from,
// the options of its install and those its variants add, the captures
// that each variant's driver keeps, whether its runs need preflight, whether
// a failed attempt keeps the lab, and with dry set, where each step is
// printed instead of run. marked is set while the lab has the install of
// this run, or part of it.
type labRun struct {
	root, state, stage string
	install            []string
	variantInstall     map[string][]string
	captures           map[string][]string
	needsPreflight     bool
	keepFailed         bool
	marked             bool
	dry                io.Writer
	lock               *os.File
}

// newLabRun is the lab of the state directory state for case c, installed
// from stage with the options c and the running variant need.
func newLabRun(root, state, stage string, c g3.Case) *labRun {
	l := &labRun{root: root, state: state, stage: stage}
	if c.G2 {
		l.install = append(l.install, "g2")
	}
	if c.Relays {
		l.install = append(l.install, "relays")
	}
	if c.HoldsRelay {
		l.install = append(l.install, "hold-relay")
	}
	if c.Faults {
		l.install = append(l.install, "faults")
	}
	if c.RelayFaults {
		l.install = append(l.install, "relay-faults")
	}
	if c.BlocksOn != "" {
		l.install = append(l.install, "blocks-on="+c.BlocksOn)
	}
	if c.MediaPorts > 0 {
		l.install = append(l.install, fmt.Sprintf("media-ports=%d", c.MediaPorts))
	}
	l.install = append(l.install, fmt.Sprintf("blocks=%d", max(c.Blocks, 1)))
	// labcap captures on the workers that have a block.
	captures := []string{"relay-worker-a", "relay-worker-b", "bridge"}
	if c.BlocksOn != "" {
		captures = []string{"relay-" + c.BlocksOn, "bridge"}
	}
	l.variantInstall, l.captures = make(map[string][]string), make(map[string][]string)
	for _, v := range c.Variants {
		l.variantInstall[v.Name] = v.Install
		// These drivers share workerdrv.sh, which runs labcap.
		if strings.HasPrefix(cmp.Or(v.Driver, c.LabDriver), "test/e2e/g2/") {
			l.captures[v.Name] = captures
		}
	}
	return l
}

// onG2 reports whether variant's install, or every one of the case, is of
// the G2 path.
func (l *labRun) onG2(variant string) bool {
	return slices.Contains(l.install, "g2") || slices.Contains(l.variantInstall[variant], "g2")
}

// workers are the lab's workers, which the drivers run relays on.
var workers = []string{"worker-a", "worker-b"}

// step runs a program from the repository on the lab of l.state, or
// prints it when dry.
func (l *labRun) step(ctx context.Context, name string, args ...string) error {
	if l.dry != nil {
		_, err := fmt.Fprintln(l.dry, strings.Join(append([]string{name}, args...), " "))
		return err
	}
	_, err := kind.RunContext(ctx, l.root, "env", append([]string{"LAB_STATE=" + l.state, name}, args...)...)
	return err
}

// labctl runs the lab's labctl, as hack/lab/d11.sh does, and keeps what
// it prints in the file out.
func (l *labRun) labctl(ctx context.Context, cmd, out string) error {
	name := filepath.Join(l.state, "bin", "current", "labctl")
	if l.dry != nil {
		return l.step(ctx, name, cmd, "-state", l.state)
	}
	// As a step, so that labctl's group gets TERM and time to undo what it
	// started; 2>&1 keeps its lines in the order it wrote them.
	b, err := kind.RunContext(ctx, l.root, "sh", "-c", `exec "$0" "$@" 2>&1`, name, cmd, "-state", l.state)
	if err != nil {
		err = fmt.Errorf("labctl %s: %w", cmd, err)
	}
	return errors.Join(err, os.WriteFile(out, b, 0o644))
}

// build is the ID of the lab's current build.
func (l *labRun) build() (string, error) {
	b, err := os.ReadFile(filepath.Join(l.state, "current"))
	return strings.TrimSpace(string(b)), err
}

// kubeconfig is the admin kubeconfig of the lab's current build.
func (l *labRun) kubeconfig() (string, error) {
	id, err := l.build()
	if err != nil {
		return "", err
	}
	return filepath.Join(l.state, "builds", id, "kubeconfig"), nil
}

// setup reverts the lab to its base snapshot, takes the lab lock, which
// labctl takes for itself, marks the lab to revert and installs dra-voip
// for run r in dir. The mark comes before the install, so a run that
// is killed leaves it, and only a revert removes it. On the G2 path r's
// seed also draws the install's blocks and sets.
func (l *labRun) setup(ctx context.Context, r *g1.VariantRun, dir string) error {
	// A variant that ended before look still holds the lock.
	l.unlock()
	l.marked = false
	if err := l.kept(); err != nil {
		return err
	}
	if err := l.labctl(ctx, "revert", filepath.Join(dir, "revert.txt")); err != nil {
		return err
	}
	if l.dry != nil {
		_, _ = fmt.Fprintln(l.dry, "lock", labctl.LockName)
		_, _ = fmt.Fprintln(l.dry, "mark needs-revert")
	} else {
		lock, err := labctl.Lock("g3run", l.state)
		if err != nil {
			return err
		}
		l.lock = lock
		id, err := l.build()
		if err != nil {
			return err
		}
		n := labctl.NeedsRevert{Schema: 1, RunID: "g3-" + filepath.Base(dir),
			Reason: "the G3 runner installs dra-voip for " + dir, At: time.Now().UTC()}
		if err := labctl.MarkNeedsRevert(l.state, id, n); err != nil {
			return err
		}
		l.marked = true
	}
	// The host may have changed since the attempt's preflight.
	if l.needsPreflight {
		if err := l.step(ctx, "hack/lab/g3.sh", "preflight", l.stage); err != nil {
			return err
		}
	}
	args := slices.Concat([]string{"install", l.stage, dir}, l.install, l.variantInstall[string(r.Variant)])
	if l.onG2(string(r.Variant)) {
		args = append(args, fmt.Sprintf("seed=%d", r.Seed.Value))
		r.Seed.Controls = append(r.Seed.Controls, "inventory")
	}
	return l.step(ctx, "hack/lab/g3.sh", args...)
}

// preflight refuses an attempt of c unless the checkout has no changes, the
// stage's records are of images built from its HEAD, the executor's too
// when c or a variant of it is on the G2 path, the baseline builds' too
// when a variant installs them, and hack/lab/g3.sh preflight passes.
func (l *labRun) preflight(ctx context.Context, c g3.Case) error {
	head, err := g1.CleanHead(l.root)
	if err != nil {
		return err
	}
	names := g1.StageImages
	if c.G2 || slices.ContainsFunc(c.Variants, func(v g3.Variant) bool { return slices.Contains(v.Install, "g2") }) {
		names = append(slices.Clone(names), "voip-kamailio-executor.json")
	}
	if slices.ContainsFunc(c.Variants, func(v g3.Variant) bool { return slices.Contains(v.Install, "baseline") }) {
		names = slices.Concat(names, []string{"images-baseline/dra-voip-node.buildinfo", "images-baseline/voip-controller.buildinfo", "images-baseline/voip-relay.buildinfo"})
	}
	records := map[string][]byte{}
	for _, n := range names {
		if b, err := os.ReadFile(filepath.Join(l.stage, n)); err == nil {
			records[n] = b
		}
	}
	if err := g1.FormalImages(records, head, names); err != nil {
		return err
	}
	return l.step(ctx, "hack/lab/g3.sh", "preflight", l.stage)
}

// look records what the run in dir ran on, from what hack/lab/g3.sh
// record leaves in dir/record, also when ctx is canceled or a step of
// g3.sh failed, and releases the lab lock. A run that never held the
// lock has no lab of its own to record: the lab may be another run's. A
// SIGINT or SIGTERM during the record stops it, but not the end after it.
func (l *labRun) look(ctx context.Context, r *g1.VariantRun, dir string) error {
	defer l.unlock()
	if l.lock == nil && l.dry == nil {
		return errors.New("the run did not hold the lab lock")
	}
	ctx, stop := signal.NotifyContext(context.WithoutCancel(ctx), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := l.step(ctx, "hack/lab/g3.sh", "record", l.stage, dir)
	if l.dry != nil {
		return err
	}
	return errors.Join(err, l.readRecord(r, dir))
}

// readRecord records in r the CPU model of this host, the lab's, or leaves
// it empty when /proc/cpuinfo gives none, and what hack/lab/g3.sh record
// left in dir/record.
func (l *labRun) readRecord(r *g1.VariantRun, dir string) error {
	r.CPUModel, _ = g0a.CPUModel()
	rec := filepath.Join(dir, "record")
	if err := r.ReadCluster(rec); err != nil {
		return err
	}
	pods, err := os.ReadFile(filepath.Join(rec, "pods.json"))
	if err != nil {
		return err
	}
	// docs/lab.md puts the image records at the stage's top, beside images/.
	recs, err := imageRecords(l.stage)
	if err != nil {
		return err
	}
	built, err := l.buildImages()
	if err != nil {
		return err
	}
	// The build's images.json names no upstream.
	for _, im := range built {
		recs = append(recs, kind.ImageRecord{Image: im.Ref, ImageID: strings.TrimPrefix(im.ConfigDigest, "sha256:")})
	}
	var errs []error
	var loaded []kind.ImageRecord
	for _, w := range workers {
		name := "images-" + w + ".json"
		b, err := os.ReadFile(filepath.Join(rec, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue // w is skipped; an image without an ID voids a G2 run
		}
		var ids []kind.ImageRecord
		if err == nil {
			ids, err = g1.CRIImages(b)
		}
		if err == nil {
			err = r.Save(dir, runjson.ID("images-"+w), "harness-log", "record/"+name, b)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
		// A Pod's image is looked up by its tag, on whichever worker.
		for _, id := range ids {
			if i := slices.IndexFunc(loaded, func(o kind.ImageRecord) bool { return o.Image == id.Image && o.ImageID != id.ImageID }); i >= 0 {
				errs = append(errs, fmt.Errorf("%s: %s is %s, but %s on another worker", name, id.Image, id.ImageID, loaded[i].ImageID))
			}
		}
		loaded = append(loaded, ids...)
	}
	if _, err := notePods(r, dir, pods, recs, loaded, slices.Contains(l.install, "hold-relay")); err != nil {
		return errors.Join(append(errs, err)...)
	}
	if err := faults(r, dir, "worker-a"); err != nil {
		return errors.Join(append(errs, err)...)
	}
	skipped, err := os.ReadFile(filepath.Join(rec, "skipped.txt"))
	switch {
	case err == nil:
		err = r.Save(dir, "record-skipped", "harness-log", "record/skipped.txt", skipped)
	case errors.Is(err, fs.ErrNotExist):
		err = nil
	}
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	host, err := g1.ReadLabHost(func(name string) ([]byte, error) { return os.ReadFile(filepath.Join(rec, name)) })
	if err == nil {
		r.NoteLabHost(host)
	}
	errs = append(errs, err)
	for _, w := range workers {
		// g3.sh skips a worker whose VM does not answer, as after a fence.
		if strings.Contains("\n"+string(skipped), "\n"+w+" ") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(rec, "containerd-"+w+".txt"))
		var info *debug.BuildInfo
		if err == nil {
			info, err = debug.ParseBuildInfo(string(b))
		}
		var log []byte
		if err == nil {
			log, err = os.ReadFile(filepath.Join(rec, "dra-voip-node-"+w+".log"))
		}
		if err == nil {
			err = noteNode(r, dir, w, info, log)
		}
		errs = append(errs, err)
	}
	if l.onG2(string(r.Variant)) {
		errs = append(errs, r.NoteG2(dir, pods, built))
	}
	errs = append(errs, noteCaptures(r, dir, l.captures[string(r.Variant)]), noteDrops(r, dir))
	return errors.Join(errs...)
}

// noteDrops adds to r the drops and releases that g0run faults recorded
// in dir, or in dir/cut for a driver with cut_ua, and lists their records
// and nftclock's readings.
func noteDrops(r *g1.VariantRun, dir string) error {
	sub := "injections/"
	if _, err := os.Stat(filepath.Join(dir, "cut", "injections")); err == nil {
		sub = "cut/injections/"
	}
	file := sub + "faults.json"
	b, err := os.ReadFile(filepath.Join(dir, file))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var ins []runjson.Injection
	if err == nil {
		err = json.Unmarshal(b, &ins)
	}
	if err == nil {
		err = r.Save(dir, "faults", "harness-log", file, b)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	r.Injections = append(r.Injections, ins...)
	var errs []error
	for _, in := range ins {
		name := sub + string(in.ID) + ".readings.txt"
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil {
			err = r.Save(dir, in.Readings, "observer-readings", name, b)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// noteNG counts in r the NG commands in udps, the bridge capture of dir,
// from Kamailio's address to the gates of the run's blocks, once for each
// cookie. It reads no further: a case may send a gate a message that the
// gate must refuse. A run with calls needs a command.
func noteNG(r *g1.VariantRun, dir string, udps []capture.UDP) error {
	t, err := g2.BlockTopology(filepath.Join(dir, "endpointownerships.json"))
	if err != nil {
		return err
	}
	cookies := map[string]bool{}
	for _, u := range udps {
		cookie, dict, _ := strings.Cut(string(u.Payload), " ")
		if u.Src.Addr() == t.Kamailio.IP && strings.HasPrefix(dict, "d") &&
			slices.ContainsFunc(t.Relays, func(r topology.Relay) bool { return u.Dst == netip.AddrPortFrom(r.IP, r.NGPort) }) {
			cookies[cookie] = true
		}
	}
	r.Events.NGCommands = len(cookies)
	if r.Events.Calls > 0 && len(cookies) == 0 {
		return errors.New("the bridge capture has calls and no NG command from Kamailio's address")
	}
	return nil
}

// noteTcpdump adds to r the versions of the host's tcpdump and libpcap,
// which labcap read.
func noteTcpdump(r *g1.VariantRun, dir string) error {
	const name = "capture/tcpdump-version.txt"
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return err
	}
	if r.Build.Tools.Tcpdump, r.Build.Tools.Libpcap, err = g0a.ParseTcpdumpVersion(b); err != nil {
		return err
	}
	return r.Save(dir, "tcpdump-version", "harness-log", name, b)
}

// noteCaptures lists labcap's captures names of dir in r. One that is
// missing or may lack a packet is an error. The bridge's INVITEs say
// which calls r had, and its NG requests how many commands.
func noteCaptures(r *g1.VariantRun, dir string, names []string) error {
	var errs []error
	for _, name := range names {
		file := "capture/" + name
		udps, st, err := capture.ReadUDP(filepath.Join(dir, file+".pcap"))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if _, why := g2.CaptureHoles(dir, name, st); len(why) > 0 {
			errs = append(errs, errors.New(strings.Join(why, "; ")))
		}
		if name == "bridge" {
			ids := map[string]bool{}
			for _, u := range udps {
				if m, err := sipmsg.Parse(u.Payload); err == nil && m.Method == "INVITE" {
					ids[m.CallID] = true
				}
			}
			r.Resolved.CallIDs, r.Events.Calls = slices.Sorted(maps.Keys(ids)), len(ids)
			errs = append(errs, noteNG(r, dir, udps), noteTcpdump(r, dir))
		}
		for ext, k := range map[string]runjson.FileKind{".pcap": "pcap", ".json": "analysis"} {
			b, err := os.ReadFile(filepath.Join(dir, file+ext))
			if err == nil {
				err = r.Save(dir, runjson.ID(name+"-"+ext[1:]), k, file+ext, b)
			}
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// buildImages are the records of the images of the lab's build, those it
// loaded itself, such as RTPengine's, and those it pulled, from the
// build's images.json.
func (l *labRun) buildImages() ([]lab.ImageRef, error) {
	id, err := l.build()
	if err != nil {
		return nil, err
	}
	return labctl.ReadBuildImages(l.state, id)
}

// files gives a driver the lab lock as fd 3, as g0run lab -lock-fd 3
// takes it.
func (l *labRun) files() []*os.File {
	if l.lock == nil {
		return nil
	}
	return []*os.File{l.lock}
}

func (l *labRun) unlock() {
	if l.lock != nil {
		_ = l.lock.Close()
		l.lock = nil
	}
}

// keptReason starts the reason of a needs-revert mark that keep wrote.
const keptReason = "kept by -keep-failed: "

// revertCmd is the command that reverts the lab.
func (l *labRun) revertCmd() string {
	return filepath.Join(l.state, "bin", "current", "labctl") + " revert -state " + l.state
}

// kept is an error when -keep-failed left the lab to be looked at, which
// a revert would undo. Each revert asks again, as another attempt may have
// kept the lab since this one began. A mark that cannot be read does not
// count, as a revert is the safe way out.
func (l *labRun) kept() error {
	if l.dry != nil {
		return nil
	}
	id, _ := l.build()
	if n, _ := labctl.ReadNeedsRevert(l.state, id); n != nil && strings.HasPrefix(n.Reason, keptReason) {
		return fmt.Errorf("the lab is %s; to revert it, run %s", n.Reason, l.revertCmd())
	}
	return nil
}

// keep leaves the lab as the attempt in dir left it, says so in its
// needs-revert mark, and prints on w how to use and revert it. The lab
// lock is free after it.
func (l *labRun) keep(w io.Writer, dir string) error {
	l.unlock()
	lock, err := labctl.Lock("g3run", l.state)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	id, err := l.build()
	if err != nil {
		return err
	}
	n, err := labctl.ReadNeedsRevert(l.state, id)
	if err != nil {
		return err
	}
	if n == nil {
		return errors.New("the lab was reverted before it could be kept")
	}
	n.Reason = keptReason + dir
	if err := labctl.MarkNeedsRevert(l.state, id, *n); err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "the lab is kept, not reverted: KUBECONFIG=%s\nto revert it, run %s\n",
		filepath.Join(l.state, "builds", id, "kubeconfig"), l.revertCmd())
	return err
}

// finish ends the attempt in dir. With keepFailed it keeps the lab of one
// that failed without an error of the runner, but not of a canceled one or
// one whose last variant stopped before its install. A lab it cannot mark
// as kept is reverted.
func (l *labRun) finish(ctx context.Context, w io.Writer, dir string, failed bool) error {
	var err error
	if l.keepFailed && failed && l.marked && ctx.Err() == nil {
		if err = l.keep(w, dir); err == nil {
			return nil
		}
		err = fmt.Errorf("keep the lab: %w", err)
	}
	return errors.Join(err, l.end(ctx, dir))
}

// endLimit bounds the end's revert and check, which took 95 to 101 s on
// the lab on 2026-12-17.
var endLimit = 10 * time.Minute

// end reverts the lab after the attempt and checks it for residue,
// keeping labctl's output in the attempt's directory dir. SHA256SUMS there
// gets end-check.txt only when both exited with 0. A canceled ctx stops
// neither, since the lab must not keep dra-voip; a SIGINT or SIGTERM during
// the end, or endLimit, does. A kept lab stays.
func (l *labRun) end(ctx context.Context, dir string) error {
	ctx, stop := signal.NotifyContext(context.WithoutCancel(ctx), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, endLimit)
	defer cancel()
	l.unlock()
	if err := l.kept(); err != nil {
		return err
	}
	check := filepath.Join(dir, "end-check.txt")
	err := errors.Join(l.labctl(ctx, "revert", filepath.Join(dir, "end-revert.txt")), l.labctl(ctx, "check", check))
	if err != nil || l.dry != nil {
		return err
	}
	b, err := os.ReadFile(check)
	if err != nil {
		return err
	}
	return g1.AppendSum(dir, "end-check.txt", b)
}
