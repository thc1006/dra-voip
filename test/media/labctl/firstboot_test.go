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
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// sshKeys gives the build an ssh key and known_hosts without the seeds
// phase.
var sshKeys = upPhase{"seeds", func(_ context.Context, u *upRun) error {
	dir := filepath.Join(u.a.dir(), "ssh")
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	for _, f := range []string{"id_ed25519", "known_hosts"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("test "+f+"\n"), 0o600); err != nil {
			return err
		}
	}
	u.e.SSH = lab.SSH{User: "dravoip", Key: filepath.Join(dir, "id_ed25519"), KnownHosts: filepath.Join(dir, "known_hosts")}
	return nil
}}

// resp makes a resp binary for up to copy until the test ends.
func resp(t *testing.T) string {
	p := filepath.Join(t.TempDir(), "resp")
	if err := os.WriteFile(p, []byte("resp binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	old := besideLabctl
	besideLabctl = func(name string) (string, error) { return filepath.Join(filepath.Dir(p), name), nil }
	t.Cleanup(func() { besideLabctl = old })
	return p
}

// bootHost is a build host whose phases are the ssh keys and first boot.
func bootHost(t *testing.T, vm func(t *testing.T, e Env) func(vm, cmd string) ([]byte, error)) (*buildHost, error) {
	l := newBuildHost(t)
	l.tl.vm = vm(t, l.e)
	resp(t)
	// The domains phase leaves the serial logs, one rotated.
	logs := upPhase{"domains", func(context.Context, *upRun) error {
		l.h.mu.Lock()
		defer l.h.mu.Unlock()
		l.h.files[lab.ImageDir] = fakeFile{mode: fs.ModeDir | 0o711}
		for _, vm := range lab.G0b().Names() {
			l.h.files[lab.SerialPath(vm)] = fakeFile{mode: 0o600}
		}
		l.h.files[lab.SerialPath("cp")+".0"] = fakeFile{mode: 0o600}
		return nil
	}}
	forUp(t, sshKeys, logs, upPhase{"first-boot", firstBoot})
	return l, l.up()
}

func TestUpFirstBoot(t *testing.T) {
	var tries int
	l, err := bootHost(t, func(t *testing.T, e Env) func(vm, cmd string) ([]byte, error) {
		return func(vm, cmd string) ([]byte, error) {
			if vm == "worker-a" && cmd == "true" {
				if tries++; tries <= 3 {
					return nil, &lab.ExitError{Code: 255, Stderr: "Connection refused"}
				}
			}
			return nil, nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if tries != 4 || !l.e.Now().Equal(testNow.Add(3*sshRetry)) {
		t.Errorf("%d tries, clock at %v", tries, l.e.Now())
	}
	var cmds []string
	for _, c := range l.h.calls {
		if c[0] == "ssh" && vmOf(c[len(c)-3]) == "cp" {
			cmds = append(cmds, strings.Join(unquote(t, c[len(c)-1]), " "))
		}
	}
	// resp's install follows, as TestUpResp checks.
	if len(cmds) < 3 || strings.Join(cmds[:3], ";") != "true;cloud-init status --wait --long;test -f /var/lib/dravoip/install-done" {
		t.Errorf("on cp: %q", cmds)
	}
	for _, c := range l.h.calls {
		if c[0] == "ssh" && (c[1] != "-F" || c[2] != "none") {
			t.Errorf("ssh without -F none: %q", c)
		}
	}
}

func TestUpFirstBootFails(t *testing.T) {
	for name, tc := range map[string]struct {
		vm    func(e Env) func(vm, cmd string) ([]byte, error)
		stage string
	}{
		"no ssh": {func(Env) func(vm, cmd string) ([]byte, error) {
			return func(vm, cmd string) ([]byte, error) {
				if vm == "worker-b" && cmd == "true" {
					return nil, &lab.ExitError{Code: 255}
				}
				return nil, nil
			}
		}, "first boot of worker-b stopped at ssh"},
		"cloud-init degraded": {func(Env) func(vm, cmd string) ([]byte, error) {
			return func(vm, cmd string) ([]byte, error) {
				if vm == "worker-b" && cmd == "cloud-init status --wait --long" {
					return []byte("status: done\nextended_status: degraded done\n"), &lab.ExitError{Code: 2}
				}
				return nil, nil
			}
		}, "first boot of worker-b stopped at cloud-init"},
		"cloud-init error": {func(Env) func(vm, cmd string) ([]byte, error) {
			return func(vm, cmd string) ([]byte, error) {
				if vm == "worker-b" && cmd == "cloud-init status --wait --long" {
					return nil, &lab.ExitError{Code: 1}
				}
				return nil, nil
			}
		}, "first boot of worker-b stopped at cloud-init"},
		"no install-done": {func(Env) func(vm, cmd string) ([]byte, error) {
			return func(vm, cmd string) ([]byte, error) {
				if vm == "worker-b" && cmd == "test -f "+installDoneFile {
					return nil, &lab.ExitError{Code: 1}
				}
				return nil, nil
			}
		}, "first boot of worker-b stopped at install"},
	} {
		t.Run(name, func(t *testing.T) {
			l, err := bootHost(t, func(_ *testing.T, e Env) func(vm, cmd string) ([]byte, error) { return tc.vm(e) })
			if err == nil || !strings.Contains(err.Error(), tc.stage) {
				t.Fatalf("up: %v, want %s", err, tc.stage)
			}
			if name == "no ssh" && !l.e.Now().Equal(testNow.Add(sshWait-sshRetry)) {
				t.Errorf("gave up at %v", l.e.Now())
			}
			dir := filepath.Join(l.e.EvidenceDir, "lab-build", testBuild, "failure", "worker-b")
			for _, f := range []string{"install-failed.txt", "cloud-init-status.txt", "cloud-init-output.log", "apt-term.log", "install-running.txt"} {
				if b, err := os.ReadFile(filepath.Join(dir, f)); err != nil || len(b) == 0 {
					t.Errorf("%s: %q %v", f, b, err)
				}
			}
			if b, _ := os.ReadFile(filepath.Join(dir, "cloud-init-output.log")); !strings.Contains(string(b), "sudo tail -n 200 -- /var/log/cloud-init-output.log") {
				t.Errorf("cloud-init output %q", b)
			}
		})
	}
}

func TestUpFirstBootBudget(t *testing.T) {
	_, err := bootHost(t, func(_ *testing.T, e Env) func(vm, cmd string) ([]byte, error) {
		return func(vm, cmd string) ([]byte, error) {
			if vm != "cp" {
				return nil, nil
			}
			switch cmd {
			case "true":
				_ = e.Sleep(context.Background(), 9*time.Minute)
			case "cloud-init status --wait --long":
				_ = e.Sleep(context.Background(), 21*time.Minute)
			}
			return nil, nil
		}
	})
	if err == nil || !strings.Contains(err.Error(), "first boot of cp stopped at cloud-init: the first boot took more than 30m0s") {
		t.Errorf("up: %v", err)
	}
}

func TestUpSavesNetworkFiles(t *testing.T) {
	l, err := bootHost(t, func(*testing.T, Env) func(vm, cmd string) ([]byte, error) { return nil })
	if err != nil {
		t.Fatal(err)
	}
	var rec lab.BuildRecord
	if err := readJSON(filepath.Join(l.e.StateDir, "builds", testBuild, "build.json"), &rec); err != nil {
		t.Fatal(err)
	}
	for _, vm := range lab.G0b().Names() {
		for _, f := range []string{"etc/netplan/50-cloud-init.yaml", "run/systemd/network/10-netplan-mgmt.network"} {
			b, err := os.ReadFile(filepath.Join(l.e.EvidenceDir, "lab-build", testBuild, "network", vm, f))
			if err != nil || string(b) != f || rec.NetworkFiles[vm]["/"+f] != sha256Hex(f) {
				t.Errorf("%s: %s: %q %v, recorded %v", vm, f, b, err, rec.NetworkFiles[vm])
			}
		}
	}
}

func TestUpNetworkFilesFail(t *testing.T) {
	const link = "etc/netplan/x"
	for name, tc := range map[string]struct {
		out  func(t *testing.T) []byte
		err  error
		want string
	}{
		"unread":           {func(*testing.T) []byte { return nil }, errExit, "failed"},
		"no files":         {func(t *testing.T) []byte { return networkTar(t, tar.TypeSymlink, link) }, nil, "the VM has none"},
		"outside the root": {func(t *testing.T) []byte { return networkTar(t, tar.TypeReg, "../x") }, nil, `the VM's tar holds "../x"`},
		"cut short":        {func(t *testing.T) []byte { return networkTar(t, tar.TypeReg, link)[:1030] }, nil, "unexpected EOF"},
		"cut in a header":  {func(t *testing.T) []byte { return networkTar(t, tar.TypeReg, link)[:600] }, nil, "unexpected EOF"},
	} {
		t.Run(name, func(t *testing.T) {
			l, err := bootHost(t, func(t *testing.T, _ Env) func(vm, cmd string) ([]byte, error) {
				return func(vm, cmd string) ([]byte, error) {
					if vm == "worker-b" && strings.HasPrefix(cmd, "sudo tar ") {
						return tc.out(t), tc.err
					}
					return nil, nil
				}
			})
			if err == nil || !strings.Contains(err.Error(), "network files of worker-b: ") || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("up: %v, want %q", err, tc.want)
			}
			if _, err := os.Stat(filepath.Join(l.e.EvidenceDir, "lab-build", testBuild, "x")); err == nil {
				t.Error("a file was written outside the VM's directory")
			}
		})
	}
}

func TestUpSavesFirstBootSerial(t *testing.T) {
	l, err := bootHost(t, func(*testing.T, Env) func(vm, cmd string) ([]byte, error) { return nil })
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(l.e.EvidenceDir, "lab-build", testBuild, "serial", "first-boot")
	for name, want := range map[string]string{"cp.log": "cp-serial.log", "cp.log.0": "cp-serial.log.0", "ua-2.log": "ua-2-serial.log"} {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != "serial of "+want+"\n" {
			t.Errorf("%s: %q %v", name, b, err)
		}
	}
}

func TestUpResp(t *testing.T) {
	l, err := bootHost(t, func(*testing.T, Env) func(vm, cmd string) ([]byte, error) { return nil })
	if err != nil {
		t.Fatal(err)
	}
	// cp too: Kamailio's clock is probed like the others'.
	for _, vm := range lab.G0b().VMs {
		fsys := l.tl.vmFS[vm.Name]
		if fsys["/usr/local/bin/dravoip-resp"] != "resp binary" || fsys["/etc/systemd/system/dravoip-resp.service"] != respUnit {
			t.Errorf("%s files %v", vm.Name, fsys)
		}
		if _, ok := fsys["/var/lib/dravoip/runs/resp-install"]; ok {
			t.Errorf("%s keeps the push directory", vm.Name)
		}
	}
	var cmds []string
	for _, c := range l.h.calls {
		if c[0] == "ssh" && vmOf(c[len(c)-3]) == "ua-1" {
			if k := strings.Join(unquote(t, c[len(c)-1]), " "); strings.HasPrefix(k, "sudo systemctl") {
				cmds = append(cmds, k)
			}
		}
	}
	if strings.Join(cmds, ";") != "sudo systemctl daemon-reload;sudo systemctl enable --now dravoip-resp.service" {
		t.Errorf("on ua-1: %q", cmds)
	}
	if d, err := os.ReadDir(filepath.Join(l.e.StateDir, "builds", testBuild, "push")); err != nil || len(d) != 1 || d[0].Name() != "resp" {
		t.Errorf("push holds %v: %v", d, err)
	}
	if !strings.Contains(respUnit, "ExecStart=/usr/local/bin/dravoip-resp 9500\nRestart=no\n") {
		t.Error(respUnit)
	}
}

func TestUpRespChecked(t *testing.T) {
	_, err := bootHost(t, func(*testing.T, Env) func(vm, cmd string) ([]byte, error) {
		return func(vm, cmd string) ([]byte, error) {
			if vm == "ua-1" && cmd == "sha256sum -- /usr/local/bin/dravoip-resp" {
				return []byte(strings.Repeat("0", 64) + "  /usr/local/bin/dravoip-resp\n"), nil
			}
			return nil, nil
		}
	})
	if err == nil || !strings.Contains(err.Error(), "probe responder on ua-1: dravoip-resp on the VM has SHA-256") {
		t.Errorf("up: %v", err)
	}
}
