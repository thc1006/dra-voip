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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// DownOptions chooses what Down removes. Build empty is the build current
// or pending names.
type DownOptions struct {
	Build string
}

// Down removes the lab build that current or pending names: its domains,
// injection point, networks, table and files, then the build's keys,
// seeds and tokens and its pointer, and checks the residue. It changes
// nothing unless every lab resource on the host is proven the build's and
// nothing else uses them. Run again after a failure, it takes up where it
// stopped.
func Down(ctx context.Context, e Env, o DownOptions) (lab.ResidueSummary, error) {
	t, err := prepareDown(ctx, e, o)
	if err == nil {
		err = t.remove(ctx)
	}
	if err != nil {
		return lab.ResidueSummary{}, fmt.Errorf("lab down: %w", err)
	}
	sum, err := t.finish(ctx)
	if err != nil {
		err = fmt.Errorf("lab down: %w", err)
	}
	return sum, err
}

// teardown is what lab teardown proved its own before changing anything.
type teardown struct {
	e Env
	s State
	// a is the build torn down, nil if there is none.
	a *Attempt
	f Found
	v Verdict
}

// prepareDown is the read-only part of teardown: every lab resource on
// the host must be proven the build's, and nothing else may use them,
// before anything changes.
func prepareDown(ctx context.Context, e Env, o DownOptions) (*teardown, error) {
	if o.Build != "" {
		return nil, errors.New("down/build: claiming a build with -build is not supported yet")
	}
	s, err := LoadState(e.StateDir)
	if err != nil {
		return nil, fmt.Errorf("down/state: %w", err)
	}
	t := &teardown{e: e, s: s, a: s.Pending}
	if t.a == nil {
		t.a = s.Current
	}
	if s.Current != nil && s.Pending != nil && s.Current.StateFile.BuildID != s.Pending.StateFile.BuildID {
		return nil, fmt.Errorf("down/state: %w", unknown("current names lab build %s and pending %s", s.Current.StateFile.BuildID, s.Pending.StateFile.BuildID))
	}
	if t.f, err = Discover(ctx, e); err == nil {
		t.v, err = Classify(ctx, e, t.f, s)
	}
	if err != nil {
		return nil, fmt.Errorf("down/discover: %w", err)
	}
	var why []string
	for _, l := range []struct {
		what  string
		items []string
	}{{"not this lab's", t.v.Foreign}, {"unknown", t.v.Unknown}, {"used by another domain", t.v.Consumers}} {
		for _, it := range l.items {
			why = append(why, l.what+": "+it)
		}
	}
	if len(why) > 0 {
		return nil, fmt.Errorf("down/not-proven: nothing changed, as lab resources are not proven this lab's alone:\n\t%s", strings.Join(why, "\n\t"))
	}
	return t, nil
}

// owned returns the owned resources of kind.
func (t *teardown) owned(kind string) []Resource {
	var out []Resource
	for _, r := range t.v.Owned {
		if r.Kind == kind {
			out = append(out, r)
		}
	}
	return out
}

// removed records r as removed in the build's inventory, if it has one.
func (t *teardown) removed(r Resource) error {
	if t.a == nil || t.a.find(r) < 0 {
		return nil
	}
	return t.a.Removed(Resource{Kind: r.Kind, Name: r.Name})
}

// stopDomains stops every active lab domain, whatever its state, and only
// once none is active undefines the persistent ones. A transient domain
// is gone once stopped. Domains are named by UUID, so that one defined
// anew under a lab name since the proof is left alone.
func (t *teardown) stopDomains(ctx context.Context) error {
	domains := t.owned(KindDomain)
	found := map[string]FoundDomain{}
	for _, d := range t.f.Domains {
		found[d.Name] = d
	}
	for _, r := range domains {
		if found[r.Name].Active {
			// A domain may stop on its own in between; the list below
			// decides.
			if _, err := t.e.virsh(ctx, "destroy", found[r.Name].UUID); err != nil {
				t.logf("%v", err)
			}
		}
	}
	if err := t.gone(ctx, domains, "list", "--name"); err != nil {
		return fmt.Errorf("lab domains still active, nothing undefined: %w", err)
	}
	for _, r := range domains {
		if found[r.Name].Persistent {
			if _, err := t.e.virsh(ctx, "undefine", "--snapshots-metadata", found[r.Name].UUID); err != nil {
				return err
			}
		}
	}
	if err := t.gone(ctx, domains, "list", "--all", "--name"); err != nil {
		return err
	}
	return t.allRemoved(domains)
}

// removeNetworks stops and undefines the lab networks, by the UUID each
// had when it was proven the lab's: a network defined anew under the same
// name since has another UUID and is left alone.
func (t *teardown) removeNetworks(ctx context.Context) error {
	nets := t.owned(KindNetwork)
	found := map[string]FoundNetwork{}
	for _, n := range t.f.Networks {
		found[n.Name] = n
	}
	for _, r := range nets {
		if found[r.Name].Active {
			if _, err := t.e.virsh(ctx, "net-destroy", found[r.Name].UUID); err != nil {
				return err
			}
		}
	}
	if err := t.gone(ctx, nets, "net-list", "--name"); err != nil {
		return err
	}
	for _, r := range nets {
		if _, err := t.e.virsh(ctx, "net-undefine", found[r.Name].UUID); err != nil {
			return err
		}
	}
	if err := t.gone(ctx, nets, "net-list", "--all", "--name"); err != nil {
		return err
	}
	return t.allRemoved(nets)
}

// gone fails if virsh args still lists any of rs.
func (t *teardown) gone(ctx context.Context, rs []Resource, args ...string) error {
	names, err := t.e.virshList(ctx, args...)
	if err != nil {
		return err
	}
	var left []string
	for _, r := range rs {
		if slices.Contains(names, r.Name) {
			left = append(left, r.Name)
		}
	}
	if len(left) > 0 {
		return fmt.Errorf("virsh %s still lists %s", strings.Join(args, " "), strings.Join(left, ", "))
	}
	return nil
}

func (t *teardown) allRemoved(rs []Resource) error {
	for _, r := range rs {
		if err := t.removed(r); err != nil {
			return err
		}
	}
	return nil
}

func (t *teardown) logf(format string, a ...any) {
	if t.e.Log != nil {
		_, _ = fmt.Fprintf(t.e.Log, "lab down: "+format+"\n", a...)
	}
}

// saveSerialLogs copies each lab VM's serial log, and the ones virtlogd
// rotated, into the build's evidence before teardown. A VM that never
// started has none.
func (t *teardown) saveSerialLogs(ctx context.Context) error {
	if t.a == nil {
		return nil
	}
	dir := filepath.Join(t.e.EvidenceDir, "lab-build", t.a.StateFile.BuildID, "serial")
	for _, ff := range t.f.Files {
		class, rec := imageFile(t.e.Lab, ff.Path)
		if class != "serial-log" {
			continue
		}
		vm := strings.TrimSuffix(filepath.Base(rec), "-serial.log")
		name := vm + ".log" + strings.TrimPrefix(ff.Path, rec)
		out, err := t.e.sudo(ctx, "cat", "--", ff.Path)
		if err == nil {
			err = os.MkdirAll(dir, 0o700)
		}
		if err == nil {
			err = WriteFile(filepath.Join(dir, name), out)
		}
		if err != nil {
			return fmt.Errorf("saving the serial log of %s: %w", vm, err)
		}
	}
	return nil
}

// removeInjector removes the injection point, what of it is there, and
// checks that neither its tap nor its namespace is left.
func (t *teardown) removeInjector(ctx context.Context) error {
	for _, r := range t.owned(KindInjector) {
		for i, p := range injectorPaths {
			if _, err := lstat(p); errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if _, err := t.e.sudo(ctx, lab.InjectorDown()[i]...); err != nil {
				return err
			}
		}
		here, err := injectorHere()
		if err != nil {
			return err
		}
		if here {
			return fmt.Errorf("injection point %s is still there", lab.InjectorNetns)
		}
		if err := t.removed(r); err != nil {
			return err
		}
	}
	return nil
}

// removeTable deletes the lab table, if it still lists as when it was
// proven the lab's, and checks that nft no longer lists it.
func (t *teardown) removeTable(ctx context.Context) error {
	for _, r := range t.owned(KindTable) {
		out, err := t.e.sudo(ctx, "nft", "-s", "list", "table", "bridge", "dravoip_lab")
		if err != nil {
			return err
		}
		if sum := sha256.Sum256(out); hex.EncodeToString(sum[:]) != t.f.Table.StatelessSHA256 {
			return fmt.Errorf("%s changed since it was proven the lab's", labTable)
		}
		if _, err := t.e.sudo(ctx, "nft", "delete", "table", "bridge", "dravoip_lab"); err != nil {
			return err
		}
		if out, err = t.e.sudo(ctx, "nft", "list", "tables"); err != nil {
			return err
		}
		tables, err := tableLines(out)
		if err != nil {
			return err
		}
		if slices.Contains(tables, labTable) {
			return fmt.Errorf("%s is still loaded", labTable)
		}
		if err := t.removed(r); err != nil {
			return err
		}
	}
	return nil
}

// removeFiles deletes the lab files, then the boot directory and the image
// directory, each checked gone with the operator's own Lstat.
func (t *teardown) removeFiles(ctx context.Context) error {
	// The boot directory, the longer name, goes before the image directory.
	dirs := t.owned(KindDir)
	slices.SortFunc(dirs, func(a, b Resource) int { return len(b.Name) - len(a.Name) })
	files := t.owned(KindFile)
	for _, r := range slices.Concat(files, dirs) {
		argv := []string{"rm", "-f", "--", r.Name}
		if r.Kind == KindDir {
			argv = []string{"rmdir", "--", r.Name}
		}
		if _, err := t.e.sudo(ctx, argv...); err != nil {
			return err
		}
		if _, err := lstat(r.Name); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s is still there after %s: %v", r.Name, argv[0], err)
		}
		if err := t.removed(r); err != nil {
			return err
		}
	}
	return nil
}

// noNewConsumers checks again, just before the files go, that no other
// domain has come to use them since the proof.
func (t *teardown) noNewConsumers(ctx context.Context) error {
	names, err := t.e.virshList(ctx, "list", "--all", "--name")
	if err != nil {
		return err
	}
	// This run's domains are gone by now: a lab name is a domain defined
	// since the proof.
	var v Verdict
	for _, n := range names {
		if strings.HasPrefix(n, lab.DomainPrefix) {
			v.Consumers = append(v.Consumers, "lab domain "+n+" is back on the host")
		}
	}
	classifyConsumers(ctx, t.e, slices.DeleteFunc(names, func(n string) bool { return strings.HasPrefix(n, lab.DomainPrefix) }), &v)
	if why := slices.Concat(v.Consumers, v.Unknown); len(why) > 0 {
		return fmt.Errorf("lab files kept: %s", strings.Join(why, "; "))
	}
	return nil
}

// removeAppArmorFiles removes the libvirt-<uuid>.files of each lab VM,
// which libvirt leaves when the lab host crashed under a running VM. One
// whose profile is loaded may still be in use and stays.
func (t *teardown) removeAppArmorFiles(ctx context.Context) error {
	out, _, err := t.e.Exec(ctx, []string{"ls", "-1A", "--", appArmorDir}, nil)
	if err != nil {
		return fmt.Errorf("ls %s: %w", appArmorDir, err)
	}
	loaded, err := t.e.sudo(ctx, "cat", "--", "/sys/kernel/security/apparmor/profiles")
	if err != nil {
		return err
	}
	names := strings.Split(string(out), "\n")
	// A lab UUID written in upper case counts too, as in the residue check.
	held := strings.ToLower(string(loaded))
	for _, vm := range append(t.e.Lab.Names(), lab.WorkerC().Name) {
		u, err := lab.VMUUID(vm)
		if err != nil {
			return err
		}
		f := "libvirt-" + u + ".files"
		if !slices.Contains(names, f) || strings.Contains(held, u) {
			continue
		}
		if _, err := t.e.sudo(ctx, "rm", "-f", "--", appArmorDir+"/"+f); err != nil {
			return err
		}
		t.logf("removed %s/%s, left by a VM that did not stop", appArmorDir, f)
	}
	return nil
}

// remove removes what prepareDown proved the build's from the host.
func (t *teardown) remove(ctx context.Context) error {
	err := t.saveSerialLogs(ctx)
	for _, step := range []func(context.Context) error{t.stopDomains, t.removeInjector, t.removeNetworks, t.removeTable, t.noNewConsumers, t.removeAppArmorFiles, t.removeFiles} {
		if err != nil {
			break
		}
		err = step(ctx)
	}
	if err != nil {
		return fmt.Errorf("down/remove: %w", err)
	}
	return nil
}

// finish checks that no lab resource is left by fixed name or record,
// records every one removed, checks the residue, and only then removes
// the build's keys, seeds and tokens and its pointer.
func (t *teardown) finish(ctx context.Context) (lab.ResidueSummary, error) {
	here, err := present(ctx, t.e, expected(t.e.Lab, t.s))
	if err != nil {
		return lab.ResidueSummary{}, fmt.Errorf("residue/unreadable: %w", err)
	}
	if len(here) > 0 {
		return lab.ResidueSummary{}, fmt.Errorf("residue/still-present: still on the host: %v", here)
	}
	if t.a != nil {
		for _, r := range t.a.Inventory.Resources {
			if r.Step != StepRemoved {
				if err := t.a.Removed(r); err != nil {
					return lab.ResidueSummary{}, fmt.Errorf("residue/state: %w", err)
				}
			}
		}
	}
	base, err := loadBaseline(t.e.StateDir, t.a)
	if err != nil {
		return lab.ResidueSummary{}, fmt.Errorf("residue/unreadable: %w", err)
	}
	r, err := GatherResidue(ctx, t.e, base)
	if err != nil {
		return lab.ResidueSummary{}, fmt.Errorf("residue/unreadable: %w", err)
	}
	if t.a == nil {
		_, sum, err := summarize("", r)
		if err != nil {
			err = fmt.Errorf("residue/state: %w", err)
		} else if len(r.Violations) > 0 {
			err = fmt.Errorf("residue/violations: residue without a build: %s", strings.Join(r.Violations, "; "))
		}
		return sum, err
	}
	id := t.a.StateFile.BuildID
	_, sum, err := summarize(id, r)
	if err != nil {
		return sum, fmt.Errorf("residue/state: %w", err)
	}
	if len(r.Violations) > 0 {
		return sum, fmt.Errorf("residue/violations: %d residue violations, see %s", len(r.Violations),
			filepath.Join(t.e.EvidenceDir, "lab-build", id, "residue.json"))
	}
	dir := t.a.dir()
	for _, p := range []string{"ssh", "seed", "kubeadm", "kubeconfig", "work", "push"} {
		if err := os.RemoveAll(filepath.Join(dir, p)); err != nil {
			return sum, fmt.Errorf("residue/state: %w", err)
		}
	}
	for _, name := range []string{pendingName, currentName} {
		p := filepath.Join(t.e.StateDir, name)
		if b, err := os.ReadFile(p); err == nil && string(b) == id+"\n" {
			if err := os.Remove(p); err != nil {
				return sum, fmt.Errorf("residue/state: %w", err)
			}
		}
	}
	if err := syncDir(t.e.StateDir); err != nil {
		return sum, fmt.Errorf("residue/state: %w", err)
	}
	return sum, nil
}
