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
	"fmt"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// First boot of a lab VM: one deadline for ssh, cloud-init and the
// install, longer than the install script's own 25 minutes so that a
// slow install fails inside the VM, naming its stage.
const (
	firstBootBudget = 30 * time.Minute
	sshWait         = 10 * time.Minute
	sshRetry        = 5 * time.Second
	installDoneFile = "/var/lib/dravoip/install-done"
)

// onVM runs remote on vm over ssh as the lab user.
func (u *upRun) onVM(ctx context.Context, vm lab.VM, remote ...string) ([]byte, error) {
	return u.e.onVM(ctx, vm, remote...)
}

// firstBoot waits, VM by VM, for ssh, for cloud-init to finish without
// errors, and for the install to have written install-done.
func firstBoot(ctx context.Context, u *upRun) error {
	for _, vm := range u.e.Lab.VMs {
		if stage, err := u.waitVM(ctx, vm); err != nil {
			return fmt.Errorf("first boot of %s stopped at %s: %w", vm.Name, stage, err)
		}
	}
	return nil
}

func (u *upRun) waitVM(ctx context.Context, vm lab.VM) (string, error) {
	start := u.e.Now()
	deadline := start.Add(firstBootBudget)
	left := func() error {
		if !u.e.Now().Before(deadline) {
			return fmt.Errorf("the first boot took more than %v", firstBootBudget)
		}
		return nil
	}
	sshBy := start.Add(sshWait)
	for {
		_, err := u.onVM(ctx, vm, "true")
		if err == nil {
			break
		}
		if !u.e.Now().Add(sshRetry).Before(sshBy) {
			return "ssh", fmt.Errorf("no ssh in %v: %w", sshBy.Sub(start), err)
		}
		if err := u.e.Sleep(ctx, sshRetry); err != nil {
			return "ssh", err
		}
	}
	if err := left(); err != nil {
		return "ssh", err
	}
	// The local ssh is stopped at the deadline; cloud-init status only
	// reads, so leaving it in the VM is harmless.
	wctx, cancel := context.WithTimeout(ctx, deadline.Sub(u.e.Now()))
	defer cancel()
	// Exit 1 is an error, 2 a recoverable one: a build takes neither.
	if _, err := u.onVM(wctx, vm, "cloud-init", "status", "--wait", "--long"); err != nil {
		return "cloud-init", err
	}
	if err := left(); err != nil {
		return "cloud-init", err
	}
	if _, err := u.onVM(ctx, vm, "test", "-f", installDoneFile); err != nil {
		return "install", fmt.Errorf("no %s: %w", installDoneFile, err)
	}
	return "install", left()
}
