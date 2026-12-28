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
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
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
// errors, and for the install to have written install-done. On failure
// it keeps what tells why in the evidence directory.
func firstBoot(ctx context.Context, u *upRun) error {
	for _, vm := range u.e.Lab.VMs {
		if stage, err := u.waitVM(ctx, vm); err != nil {
			err = fmt.Errorf("first boot of %s stopped at %s: %w", vm.Name, stage, err)
			return errors.Join(err, u.collect(ctx, vm))
		}
		if err := u.saveNetwork(ctx, vm); err != nil {
			return fmt.Errorf("network files of %s: %w", vm.Name, err)
		}
	}
	// The next start of a domain overwrites its serial log.
	if err := u.saveSerial(ctx, "first-boot"); err != nil {
		return err
	}
	for _, vm := range u.e.Lab.VMs {
		if vm.Probed {
			if err := u.installResp(ctx, vm); err != nil {
				return fmt.Errorf("probe responder on %s: %w", vm.Name, err)
			}
		}
	}
	return nil
}

// saveNetwork copies the netplan files cloud-init wrote on vm, and the
// networkd files netplan made of them, to network/<vm>/ in the build's
// evidence, and their SHA-256 to the build record.
func (u *upRun) saveNetwork(ctx context.Context, vm lab.VM) error {
	out, err := u.onVM(ctx, vm, "sudo", "tar", "-cf", "-", "-C", "/", "etc/netplan", "run/systemd/network")
	if err != nil {
		return err
	}
	dir := filepath.Join(u.e.EvidenceDir, "lab-build", u.rec.BuildID, "network", vm.Name)
	sums := map[string]string{}
	for r := tar.NewReader(bytes.NewReader(out)); ; {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if !filepath.IsLocal(h.Name) {
			return fmt.Errorf("the VM's tar holds %q", h.Name)
		}
		b, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		p := filepath.Join(dir, h.Name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, b, 0o600)); err != nil {
			return err
		}
		sums["/"+h.Name] = hexSHA256(b)
	}
	if len(sums) == 0 {
		return errors.New("the VM has none")
	}
	if u.rec.NetworkFiles == nil {
		u.rec.NetworkFiles = map[string]map[string]string{}
	}
	u.rec.NetworkFiles[vm.Name] = sums
	return nil
}

// saveSerial copies each VM's serial log, and those virtlogd rotated, to
// serial/<when>/<vm>.log[.<n>] in the build's evidence.
func (u *upRun) saveSerial(ctx context.Context, when string) error {
	dir := filepath.Join(u.e.EvidenceDir, "lab-build", u.rec.BuildID, "serial", when)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	out, err := u.e.sudo(ctx, "ls", "-1A", "--", lab.ImageDir)
	if err != nil {
		return err
	}
	for name := range strings.Lines(string(out)) {
		p := lab.ImageDir + "/" + strings.TrimSuffix(name, "\n")
		class, rec := imageFile(u.e.Lab, p)
		if class != "serial-log" {
			continue
		}
		log, err := u.e.sudo(ctx, "cat", "--", p)
		if err != nil {
			return err
		}
		vm := strings.TrimSuffix(path.Base(rec), "-serial.log")
		if err := os.WriteFile(filepath.Join(dir, vm+".log"+strings.TrimPrefix(p, rec)), log, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// besideLabctl is the file name in labctl's directory, where lab.sh
// push puts the lab tools; tests replace it.
var besideLabctl = func(name string) (string, error) {
	exe, err := os.Executable()
	return filepath.Join(filepath.Dir(exe), name), err
}

const respUnit = `[Unit]
Description=DRA VoIP clock probe responder
After=network-online.target

[Service]
ExecStart=/usr/local/bin/dravoip-resp 9500
Restart=no

[Install]
WantedBy=multi-user.target
`

// installResp copies resp and its unit to the VM file by file, installs
// them as root and starts the responder on port 9500.
func (u *upRun) installResp(ctx context.Context, vm lab.VM) error {
	src, err := besideLabctl("resp")
	if err != nil {
		return err
	}
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	local := filepath.Join(u.a.dir(), "push", "resp")
	if err := os.MkdirAll(local, 0o700); err != nil {
		return err
	}
	for name, data := range map[string][]byte{"resp": b, "dravoip-resp.service": []byte(respUnit)} {
		if err := os.WriteFile(filepath.Join(local, name), data, 0o600); err != nil {
			return err
		}
	}
	const remote = "/var/lib/dravoip/runs/resp-install"
	if _, err := lab.PushFiles(ctx, u.e.Exec, u.e.SSH, vm.Mgmt, local, remote); err != nil {
		return err
	}
	for _, cmd := range [][]string{
		{"sudo", "install", "-m", "0755", "-o", "root", "-g", "root", remote + "/resp", "/usr/local/bin/dravoip-resp"},
		{"sudo", "install", "-m", "0644", "-o", "root", "-g", "root", remote + "/dravoip-resp.service", "/etc/systemd/system/dravoip-resp.service"},
		{"sudo", "systemctl", "daemon-reload"},
		{"sudo", "systemctl", "enable", "--now", "dravoip-resp.service"},
		{"rm", "-r", "--", remote},
	} {
		if _, err := u.onVM(ctx, vm, cmd...); err != nil {
			return fmt.Errorf("%s: %w", strings.Join(cmd, " "), err)
		}
	}
	out, err := u.onVM(ctx, vm, "sha256sum", "--", "/usr/local/bin/dravoip-resp")
	if err != nil {
		return err
	}
	if got, err := sha256Of(out); err != nil || got != hexSHA256(b) {
		return fmt.Errorf("dravoip-resp on the VM has SHA-256 %q, not %s: %v", got, hexSHA256(b), err)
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

// collect saves, for a VM whose first boot failed, the install's own
// failure note, cloud-init's status, the ends of its output and of apt's
// log, and whether the install script still runs. Each read that fails
// is noted in its file instead.
func (u *upRun) collect(ctx context.Context, vm lab.VM) error {
	dir := filepath.Join(u.e.EvidenceDir, "lab-build", u.rec.BuildID, "failure", vm.Name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for name, remote := range map[string][]string{
		"install-failed.txt":    {"sudo", "cat", "--", "/var/lib/dravoip/install-failed"},
		"cloud-init-status.txt": {"cloud-init", "status", "--long"},
		"cloud-init-output.log": {"sudo", "tail", "-n", "200", "--", "/var/log/cloud-init-output.log"},
		"apt-term.log":          {"sudo", "tail", "-n", "200", "--", "/var/log/apt/term.log"},
		"install-running.txt":   {"pgrep", "-a", "-f", "[/]usr/local/sbin/dravoip-install"},
	} {
		out, err := u.onVM(ctx, vm, remote...)
		if err != nil {
			out = fmt.Appendf(out, "\n# %v\n", err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), out, 0o600); err != nil {
			return err
		}
	}
	return nil
}
