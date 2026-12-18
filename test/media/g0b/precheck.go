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

package g0b

import (
	"context"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/labctl"
)

// PreCheckGates are the gates PreCheck takes, in order, before any
// monitor starts.
var PreCheckGates = lab.GateNames[:4]

// PreCheck takes the gates that need no monitor, in order, and stops at
// the first that holds the run back: a current build, which Deps.Build
// must be the record of; no needs-revert mark; no snapshot or revert half
// done; and nothing left of an earlier run on the lab, which it names
// with how to remove it but does not remove. The first three read only
// local files, so a lab with every VM shut off for a snapshot is held
// back for that, not for VMs that do not answer.
func PreCheck(ctx context.Context, d Deps, rc RunContext) ([]string, error) {
	id := d.Build.BuildID
	checks := []func() []string{
		func() []string {
			s, err := labctl.LoadState(d.StateDir)
			switch {
			case err != nil:
				return []string{reason("lab-build", "%v", err)}
			case s.Current == nil && s.Pending != nil:
				return []string{reason("lab-build", "no current lab build; build %s is %s", s.Pending.StateFile.BuildID, s.Pending.StateFile.State)}
			case s.Current == nil:
				return []string{reason("lab-build", "no current lab build")}
			case s.Current.StateFile.BuildID != id:
				return []string{reason("lab-build", "current is build %s, the record read is of %q", s.Current.StateFile.BuildID, id)}
			}
			return nil
		},
		func() []string {
			n, err := labctl.ReadNeedsRevert(d.StateDir, id)
			switch {
			case err != nil:
				return []string{reason("needs-revert", "%v; revert the lab", err)}
			case n != nil && (d.G2Mark == "" || n.RunID != d.G2Mark):
				return []string{reason("needs-revert", "run %s left the lab to revert (%s, %s); run labctl revert", n.RunID, n.Reason, n.At.Format(time.RFC3339))}
			case n == nil && d.G2Mark != "":
				// The run that installed the chart marks the lab first.
				return []string{reason("needs-revert", "no mark of run %s, which installs the chart; run it again", d.G2Mark)}
			}
			return nil
		},
		func() []string {
			s, err := labctl.ReadSnapshotStatus(d.StateDir, id)
			switch {
			case err != nil:
				return []string{reason("lab-snapshot-state", "%v", err)}
			case s.InProgress:
				return []string{reason("lab-snapshot-state", "a snapshot or revert of build %s is half done; finish it with labctl", id)}
			}
			return nil
		},
		func() []string { return leftovers(ctx, d) },
	}
	for _, c := range checks {
		if why := c(); len(why) > 0 {
			return why, nil
		}
	}
	return nil, nil
}

// PreCheckRan returns the gates a PreCheck with reasons why took: up to
// the one that held the run back.
func PreCheckRan(why []string) []string {
	for i, g := range PreCheckGates {
		if slices.ContainsFunc(why, func(r string) bool { return gateOf(r) == g }) {
			return slices.Clone(PreCheckGates[:i+1])
		}
	}
	return slices.Clone(PreCheckGates)
}

// leftovers names what an earlier run left on the lab: Pods in the G0b
// namespace, the Kamailio manifest, G0b UA containers, monitor units and
// the partial directories of pushes in RunsDir.
// A query that fails is a reason too: the lab is not known to be clean.
func leftovers(ctx context.Context, d Deps) []string {
	var why []string
	bad := func(format string, a ...any) { why = append(why, reason("clean-start", format, a...)) }
	// lines returns the first word of each line argv prints on vm.
	lines := func(vm string, argv ...string) []string {
		out, err := d.vm(ctx, vm, argv...)
		if err != nil {
			bad("%s: %v", vm, err)
			return nil
		}
		var first []string
		for l := range strings.Lines(string(out)) {
			if f := strings.Fields(l); len(f) > 0 {
				first = append(first, f[0])
			}
		}
		return first
	}
	for _, p := range lines("cp", slices.Concat(kubectl, []string{"get", "pods", "-n", lab.Namespace, "-o", "name"})...) {
		bad("cp: %s is left; delete it with kubectl delete -n %s %s", p, lab.Namespace, p)
	}
	if slices.Contains(lines("cp", "sudo", "-n", "ls", "-1A", "--", "/etc/kubernetes/manifests"), "kamailio.json") {
		bad("cp: %s is left; remove it with sudo rm %s", KamailioManifest, KamailioManifest)
	}
	for _, vm := range d.Lab.Names() {
		if v, _ := d.Lab.VM(vm); v.Role == lab.RoleUA {
			for _, c := range lines(vm, "sudo", "-n", "podman", "ps", "-a", "--format", "{{.Names}}") {
				if strings.HasPrefix(c, d.Topology.Network+"-") {
					bad("%s: container %s is left; remove it with sudo podman rm -f %s", vm, c, c)
				}
			}
		}
		for _, u := range lines(vm, "systemctl", "list-units", "--all", "--plain", "--no-legend", "dravoip-mon-*") {
			if strings.HasPrefix(u, "dravoip-mon-") {
				bad("%s: unit %s is left; remove it with sudo systemctl stop %s; sudo systemctl reset-failed %s", vm, u, u, u)
			}
		}
		for _, name := range lines(vm, "ls", "-1A", "--", RunsDir) {
			if strings.Contains(name, ".partial-") {
				p := path.Join(RunsDir, name)
				bad("%s: %s is left; remove it with rm -rf %s", vm, p, p)
			}
		}
	}
	return why
}
