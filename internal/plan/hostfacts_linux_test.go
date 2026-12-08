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

package plan

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/nftcount"
	"github.com/thc1006/dra-voip/internal/sockdiag"
)

// diskTemp returns a temporary directory that is not on tmpfs. It is under
// DRAVOIP_DISK_TMPDIR if set: a disk for the O_DIRECT checks on a host whose
// TMPDIR is tmpfs.
func diskTemp(t *testing.T) string {
	t.Helper()
	var d string
	if root := os.Getenv("DRAVOIP_DISK_TMPDIR"); root != "" {
		var err error
		if d, err = os.MkdirTemp(root, "plan-"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(d) })
	} else {
		d = t.TempDir()
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(d, &fs); err != nil {
		t.Fatal(err)
	}
	if fs.Type == unix.TMPFS_MAGIC && os.Getenv("CI") != "true" {
		t.Skipf("the temporary directory %s is on tmpfs; set TMPDIR to a disk", d)
	}
	return d
}

func stateDir(t *testing.T, root string, mode os.FileMode) string {
	t.Helper()
	d := filepath.Join(root, "dra-voip")
	if err := os.Mkdir(d, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(d, mode); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestStateDirChecks(t *testing.T) {
	uid := os.Getuid()
	good := stateDir(t, diskTemp(t), 0o700)
	if err := checkStateDir(good, uid); err != nil {
		t.Fatalf("good directory: %v", err)
	}
	if entries, _ := os.ReadDir(good); len(entries) != 0 {
		t.Errorf("left %v behind", entries)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct {
		dir  string
		uid  int
		want string
	}{
		"missing":   {filepath.Join(good, "none"), uid, "no such file"},
		"link":      {link, uid, "is not a directory"},
		"owner":     {good, uid + 1, "is owned by uid"},
		"mode 0755": {stateDir(t, diskTemp(t), 0o755), uid, "has mode 0755, not 0700"},
	}
	if st, err := os.Stat("/dev/shm"); err == nil && st.IsDir() {
		var fs unix.Statfs_t
		if unix.Statfs("/dev/shm", &fs) == nil && fs.Type == unix.TMPFS_MAGIC {
			shm, err := os.MkdirTemp("/dev/shm", "plan-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(shm) })
			cases["tmpfs"] = struct {
				dir  string
				uid  int
				want string
			}{stateDir(t, shm, 0o700), uid, "is on tmpfs"}
		}
	}
	for name, c := range cases {
		if err := checkStateDir(c.dir, c.uid); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

func TestStateDirTrials(t *testing.T) {
	for name, seam := range map[string]*func(string, string) error{"RENAME_EXCHANGE": &renameExchange} {
		old := *seam
		*seam = func(string, string) error { return unix.EINVAL }
		d := stateDir(t, diskTemp(t), 0o700)
		err := checkStateDir(d, os.Getuid())
		*seam = old
		if err == nil || !strings.Contains(err.Error(), name+": invalid argument") {
			t.Errorf("%s: %v", name, err)
		}
		if entries, _ := os.ReadDir(d); len(entries) != 0 {
			t.Errorf("%s: left %v behind", name, entries)
		}
	}
	old := openDirect
	t.Cleanup(func() { openDirect = old })
	openDirect = func(string) (int, error) { return -1, unix.EINVAL }
	if err := checkStateDir(stateDir(t, diskTemp(t), 0o700), os.Getuid()); err == nil || !strings.Contains(err.Error(), "O_DIRECT read: invalid argument") {
		t.Errorf("O_DIRECT: %v", err)
	}
}

func TestCollectPorts(t *testing.T) {
	dir := t.TempDir()
	for name, v := range map[string]string{"ip_local_port_range": "32768\t60999\n", "ip_local_reserved_ports": "\n", "ip_unprivileged_port_start": "1024\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oldDir, oldRead := sysctlDir, readSocket
	t.Cleanup(func() { sysctlDir, readSocket = oldDir, oldRead })
	sysctlDir = dir
	readSocket = func(_ context.Context, p sockdiag.Proto) (sockdiag.Dump, error) {
		return sockdiag.Dump{Complete: p == sockdiag.UDP}, nil
	}
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	var st syscall.Stat_t
	rc, err := c.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	if err := rc.Control(func(fd uintptr) { err = syscall.Fstat(int(fd), &st) }); err != nil {
		t.Fatal(err)
	}
	var f HostFacts
	if err := collectPorts(t.Context(), &f); err != nil {
		t.Fatal(err)
	}
	comm, _ := os.ReadFile("/proc/self/comm")
	if f.PortRange != "32768\t60999" || f.ReservedPorts != "" || f.UnprivilegedPortStart != "1024" || !f.UDP.Complete || f.TCP.Complete ||
		f.Owners[st.Ino].Comm != strings.TrimSpace(string(comm)) || f.Owners[st.Ino].Parent == "" {
		t.Errorf("%+v; socket %d owner %q", f, st.Ino, f.Owners[st.Ino])
	}
	if err := os.Remove(filepath.Join(dir, "ip_unprivileged_port_start")); err != nil {
		t.Fatal(err)
	}
	if err := collectPorts(t.Context(), &HostFacts{}); err == nil {
		t.Error("missing sysctl ignored")
	}
}

func TestCollectRuntime(t *testing.T) {
	etc, run := t.TempDir(), t.TempDir()
	for name, body := range map[string]string{"ours.yaml": "cdiVersion: 1.0.0\nkind: dra.voip/endpoint\n",
		"other.json": `{"kind":"vendor.com/gpu"}`, "broken.json": "{", "notes.txt": "kind: dra.voip/endpoint"} {
		if err := os.WriteFile(filepath.Join(etc, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oldRun, oldTable, oldCounter := runCmd, nftTable, nftCounter
	t.Cleanup(func() { runCmd, nftTable, nftCounter = oldRun, oldTable, oldCounter })
	var ran [][]string
	runCmd = func(_ context.Context, name string, args ...string) ([]byte, error) {
		ran = append(ran, append([]string{name}, args...))
		if name == "containerd" {
			return []byte("enable_cdi = true\ncdi_spec_dirs = ['" + etc + "', '" + run + "', '" + filepath.Join(run, "none") + "']\n"), nil
		}
		return []byte(`"Effective KubeletConfiguration" config=<` + "\n  verbosity: 4\n >\n"), nil
	}
	var asked []string
	nftTable = func(context.Context, string) (uint64, error) { return 1, nil }
	nftCounter = func(_ context.Context, table, name string) (nftcount.Counter, error) {
		asked = append(asked, table+"/"+name)
		if name == "media-ep-2" {
			return nftcount.Counter{}, nftcount.ErrUnreferenced
		}
		return nftcount.Counter{}, nil
	}
	f := HostFacts{Errs: map[string]string{}}
	collectRuntime(t.Context(), &f, []string{"media-ep-1", "media-ep-2"})
	if !f.Containerd.EnableCDI || len(f.OurSpecs) != 1 || f.OurSpecs[0] != filepath.Join(etc, "ours.yaml") || f.KubeletVerbosity != "4" ||
		f.Errs["nft"] != "counter media-ep-2: nftcount: counter not used by any rule" || len(f.Errs) != 1 {
		t.Errorf("%+v", f)
	}
	if strings.Join(asked, " ") != "dravoip/media-ep-1 dravoip/media-ep-2" || len(ran) != 2 || ran[1][0] != "journalctl" {
		t.Errorf("asked %q, ran %q", asked, ran)
	}
	runCmd = func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("exit status 1") }
	nftTable = func(context.Context, string) (uint64, error) { return 0, nftcount.ErrNotFound }
	f = HostFacts{Errs: map[string]string{}}
	collectRuntime(t.Context(), &f, nil)
	for _, item := range []string{"containerd-cdi", "cdi-other-dirs", "kubelet-verbosity", "nft"} {
		if f.Errs[item] == "" {
			t.Errorf("%s: no error in %v", item, f.Errs)
		}
	}
}

func TestOurSpecsSkipsOurDirectory(t *testing.T) {
	ours, other := t.TempDir(), t.TempDir()
	for _, d := range []string{ours, other} {
		if err := os.WriteFile(filepath.Join(d, "claim.json"), []byte(`{"kind":"dra.voip/endpoint"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ourSpecs([]string{ours + "/", other}, ours)
	if err != nil || len(got) != 1 || got[0] != filepath.Join(other, "claim.json") {
		t.Errorf("%q, %v", got, err)
	}
}
