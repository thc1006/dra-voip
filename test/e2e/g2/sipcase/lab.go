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
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0b"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// labPush lays out the UAs of calls in dir as a G0a run, puts the sipua
// binary bin and each UA's script, if scripts has one, in its in
// directory, and pushes them to the UAs' VMs of l for run runID. Then it
// makes the run's triggers directory on each of those VMs.
func labPush(ctx context.Context, e lab.Exec, s lab.SSH, l lab.Lab, t topology.Topology, dir, runID string, calls []g0a.Call, bin []byte, scripts map[string][]byte) error {
	var uas []string
	for _, c := range calls {
		// The play file is pjsua's; the push checks that the UAs' user reads it.
		if err := g0a.LayOutUAs(dir, t, c, 0, g0a.DefaultTone, "podman"); err != nil {
			return err
		}
		uas = append(uas, c.Caller, c.Callee)
	}
	for _, ua := range uas {
		in := filepath.Join(dir, ua, "in")
		if err := os.WriteFile(filepath.Join(in, "sipua"), bin, 0o755); err != nil {
			return err
		}
		if b, ok := scripts[ua]; ok {
			if err := os.WriteFile(filepath.Join(in, "script.json"), b, 0o644); err != nil {
				return err
			}
		}
	}
	if _, err := pushUAs(ctx, e, s, l, dir, runID, calls...); err != nil {
		return err
	}
	vms, err := labVMs(l, uas)
	if err != nil {
		return err
	}
	for _, vm := range vms {
		argv, err := s.Argv(vm.Mgmt, []string{"mkdir", "--", labTriggers(runID)})
		if err == nil {
			_, _, err = e(ctx, argv, nil)
		}
		if err != nil {
			return fmt.Errorf("making the triggers directory of run %s on %s: %w", runID, vm.Name, err)
		}
	}
	return nil
}

// labVMs returns the VMs of l that run uas, each once, in the order of
// their first UA.
func labVMs(l lab.Lab, uas []string) ([]lab.VM, error) {
	var vms []lab.VM
	for _, ua := range uas {
		vm, err := l.HostOf(ua)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(vms, func(v lab.VM) bool { return v.Name == vm.Name }) {
			vms = append(vms, vm)
		}
	}
	return vms, nil
}

// labTriggers is the directory on a UA VM where the driver's trigger files
// of run runID go.
func labTriggers(runID string) string { return path.Join(g0b.RunsDir, runID, "triggers") }

// labSpec is ua's container on its VM for run runID: G0b's UA container,
// running sipua as on kind under G0b's SCHED_FIFO priority, with the run's
// triggers directory as /triggers, read only.
func labSpec(t topology.Topology, ua topology.UA, runID string, script bool) containers.Spec {
	s := g0b.UASpec(t, ua, runID, nil)
	s.Args = append([]string{"chrt", "-f", strconv.Itoa(g0b.MediaPriority)}, sipuaArgs(t, ua, script)...)
	s.Mounts = append(s.Mounts, containers.Mount{Host: labTriggers(runID), Container: "/triggers", ReadOnly: true})
	return s
}

// pushUAs is labPush's push; tests replace it.
var pushUAs = g0b.PushUAInputs
