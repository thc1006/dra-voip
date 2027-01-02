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
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/thc1006/dra-voip/internal/nftcount"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state/statetest"
)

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
	good := stateDir(t, statetest.DiskTemp(t), 0o700)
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
		"mode 0755": {stateDir(t, statetest.DiskTemp(t), 0o755), uid, "has mode 0755, not 0700"},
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
		d := stateDir(t, statetest.DiskTemp(t), 0o700)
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
	if err := checkStateDir(stateDir(t, statetest.DiskTemp(t), 0o700), os.Getuid()); err == nil || !strings.Contains(err.Error(), "O_DIRECT read: invalid argument") {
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
	oldDir, oldSockets := sysctlDir, sockets
	t.Cleanup(func() { sysctlDir, sockets = oldDir, oldSockets })
	sysctlDir = dir
	sockets = sockdiag.Reader{
		All: func(context.Context, sockdiag.Proto) (sockdiag.Dump, error) { return sockdiag.Dump{}, nil },
		Ports: func(_ context.Context, p sockdiag.Proto, _ netip.Addr, first, _ uint16) (sockdiag.Dump, error) {
			return sockdiag.Dump{Complete: p == sockdiag.UDP && first != 20000}, nil
		},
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
	if err := collectPorts(t.Context(), &f, nil); err != nil {
		t.Fatal(err)
	}
	comm, _ := os.ReadFile("/proc/self/comm")
	if f.PortRange != "32768\t60999" || f.ReservedPorts != "" || f.UnprivilegedPortStart != "1024" || !f.UDP.Complete || f.TCP.Complete ||
		f.Owners[st.Ino].Comm != strings.TrimSpace(string(comm)) || f.Owners[st.Ino].Parent == "" {
		t.Errorf("%+v; socket %d owner %q", f, st.Ino, f.Owners[st.Ino])
	}
	// One incomplete range makes the dump incomplete.
	ip := netip.MustParseAddr("10.77.0.11")
	f = HostFacts{}
	if err := collectPorts(t.Context(), &f, []Ports{{sockdiag.UDP, ip, 20000, 20000}, {sockdiag.UDP, ip, 25001, 25001}}); err != nil || f.UDP.Complete {
		t.Errorf("port 20000 incomplete: UDP dump complete %t, %v", f.UDP.Complete, err)
	}
	if err := os.Remove(filepath.Join(dir, "ip_unprivileged_port_start")); err != nil {
		t.Fatal(err)
	}
	if err := collectPorts(t.Context(), &HostFacts{}, nil); err == nil {
		t.Error("missing sysctl ignored")
	}
}

// A socket on a block's port whose process is not ours is reported as held.
func TestCollectPortsReportsHolder(t *testing.T) {
	if os.Getenv("CI") != "true" {
		for _, m := range []string{"inet_diag", "udp_diag", "tcp_diag"} {
			if _, err := os.Stat("/sys/module/" + m); err != nil {
				t.Skipf("kernel module %s is not loaded: %v", m, err)
			}
		}
	}
	oldProc := procDir
	t.Cleanup(func() { procDir = oldProc })
	procDir = t.TempDir() // no process is known, so none is ours
	ip := netip.MustParseAddr("127.77.0.4")
	c, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, 0)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	port := c.LocalAddr().(*net.UDPAddr).AddrPort().Port()
	var stop atomic.Bool
	var wg sync.WaitGroup
	defer wg.Wait()
	defer stop.Store(true)
	for i := range 2 {
		wg.Go(func() {
			for !stop.Load() {
				var cs []*net.UDPConn
				for j := range 250 {
					if c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 78, byte(i), byte(j)), Port: int(port)}); err == nil {
						cs = append(cs, c)
					}
				}
				for _, c := range cs {
					_ = c.Close()
				}
			}
		})
	}
	for i := range 100 {
		var f HostFacts
		if err := collectPorts(t.Context(), &f, []Ports{{sockdiag.UDP, ip, port, port}}); err != nil {
			t.Fatal(err)
		}
		err := held(f, f.UDP, ip, sockdiag.UDP, port, port, Process{Comm: "voip-relay"})
		if err == nil || !strings.Contains(err.Error(), "is held by") {
			t.Fatalf("read %d: %v, want the holder of port %d", i+1, err, port)
		}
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
	for _, item := range []string{"containerd-cdi", "systemd-cgroup", "cdi-other-dirs", "kubelet-verbosity", "nft"} {
		if f.Errs[item] == "" {
			t.Errorf("%s: no error in %v", item, f.Errs)
		}
	}
}

// The level comes from the configuration that the kube-apiserver's flag
// names, in the process's own root, or from the plugin's own file.
func TestPodSecurityDefault(t *testing.T) {
	old := procDir
	t.Cleanup(func() { procDir = old })
	const head = "kind: AdmissionConfiguration\nplugins:\n- name: EventRateLimit\n  path: other.yaml\n"
	inline := head + "- name: PodSecurity\n  configuration: {defaults: {enforce: baseline, audit: restricted}}\n"
	for _, c := range []struct {
		name, cmdline string
		files         map[string]string
		want          string
		fails         bool
	}{
		{"inline", "kube-apiserver\x00--admission-control-config-file=/etc/ac.yaml\x00", map[string]string{"etc/ac.yaml": inline}, "baseline", false},
		{"two arguments", "/usr/local/bin/kube-apiserver\x00--admission-control-config-file\x00/etc/ac.yaml\x00", map[string]string{"etc/ac.yaml": inline}, "baseline", false},
		{"configuration twice", "kube-apiserver\x00--admission-control-config-file=/etc/old.yaml\x00--admission-control-config-file=/etc/ac.yaml\x00",
			map[string]string{"etc/old.yaml": head, "etc/ac.yaml": inline}, "baseline", false},
		{"own file", "kube-apiserver\x00--admission-control-config-file=/etc/ac.yaml\x00",
			map[string]string{"etc/ac.yaml": head + "- name: PodSecurity\n  path: ps.yaml\n", "etc/ps.yaml": "defaults: {enforce: restricted}\n"}, "restricted", false},
		{"no default", "kube-apiserver\x00--admission-control-config-file=/etc/ac.yaml\x00",
			map[string]string{"etc/ac.yaml": head + "- name: PodSecurity\n  configuration: {defaults: {warn: baseline}}\n"}, "privileged", false},
		{"two entries", "kube-apiserver\x00--admission-control-config-file=/etc/ac.yaml\x00",
			map[string]string{"etc/ac.yaml": head + "- name: PodSecurity\n  configuration: {defaults: {warn: baseline}}\n" +
				"- name: PodSecurity\n  configuration: {defaults: {enforce: baseline}}\n"}, "privileged", false},
		{"no PodSecurity", "kube-apiserver\x00--admission-control-config-file=/etc/ac.yaml\x00", map[string]string{"etc/ac.yaml": head}, "privileged", false},
		{"plugin off", "kube-apiserver\x00--admission-control-config-file=/etc/ac.yaml\x00--disable-admission-plugins=DefaultStorageClass,PodSecurity\x00",
			map[string]string{"etc/ac.yaml": inline}, "privileged", false},
		{"plugin off, underscores", "kube-apiserver\x00--admission-control-config-file=/etc/ac.yaml\x00--disable_admission_plugins=PodSecurity\x00",
			map[string]string{"etc/ac.yaml": inline}, "privileged", false},
		{"configuration, underscores", "kube-apiserver\x00--admission_control_config_file=/etc/ac_1.yaml\x00", map[string]string{"etc/ac_1.yaml": inline}, "baseline", false},
		{"plugin off, quoted", "kube-apiserver\x00--admission-control-config-file=/etc/ac.yaml\x00--disable-admission-plugins=DefaultStorageClass,\"PodSecurity\"\x00",
			map[string]string{"etc/ac.yaml": inline}, "privileged", false},
		{"plugins off twice", "kube-apiserver\x00--admission-control-config-file=/etc/ac.yaml\x00--disable-admission-plugins=PodSecurity\x00--disable-admission-plugins=\x00",
			map[string]string{"etc/ac.yaml": inline}, "privileged", false},
		{"plugins off, no CSV", "kube-apiserver\x00--admission-control-config-file=/etc/ac.yaml\x00--disable-admission-plugins=\"PodSecurity\x00",
			map[string]string{"etc/ac.yaml": inline}, "", true},
		{"plugins on", "kube-apiserver\x00--admission-control-config-file=/etc/ac.yaml\x00--admission-control=NodeRestriction,PodSecurity\x00",
			map[string]string{"etc/ac.yaml": inline}, "baseline", false},
		{"plugins on without it", "kube-apiserver\x00--admission-control-config-file=/etc/ac.yaml\x00--admission-control=NodeRestriction\x00",
			map[string]string{"etc/ac.yaml": inline}, "privileged", false},
		{"no plugin on", "kube-apiserver\x00--admission-control-config-file=/etc/ac.yaml\x00--admission-control=\x00",
			map[string]string{"etc/ac.yaml": inline}, "privileged", false},
		{"plugins on, no CSV", "kube-apiserver\x00--admission-control-config-file=/etc/ac.yaml\x00--admission-control=\"PodSecurity\x00",
			map[string]string{"etc/ac.yaml": inline}, "", true},
		{"other plugin off", "kube-apiserver\x00--disable-admission-plugins\x00DefaultStorageClass\x00--admission-control-config-file=/etc/ac.yaml\x00",
			map[string]string{"etc/ac.yaml": inline}, "baseline", false},
		{"no flag", "kube-apiserver\x00--v=2\x00", nil, "privileged", false},
		{"no file", "kube-apiserver\x00--admission-control-config-file=/etc/ac.yaml\x00", nil, "", true},
		{"no kube-apiserver", "kubelet\x00--v=2\x00", nil, "", true},
	} {
		files := map[string]string{"1/cmdline": "systemd\x00", "42/cmdline": c.cmdline, "42/stat": startedLater}
		for name, body := range c.files {
			files["42/root/"+name] = body
		}
		fakeProc(t, files)
		if got, err := podSecurityDefault(); got != c.want || (err != nil) != c.fails {
			t.Errorf("%s: %q, %v, want %q", c.name, got, err, c.want)
		}
	}
}

// Process stat files with a start time at boot and years later: every file
// that a test writes is newer than the first and older than the second.
const (
	startedAtBoot = "42 (kube-apiserver) S 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0"
	startedLater  = "42 (kube-apiserver) S 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 99999999999 0"
)

// fakeProc makes procDir a directory with files, whose modification times
// are old, as those of files copied with their times.
func fakeProc(t *testing.T, files map[string]string) {
	t.Helper()
	procDir = t.TempDir()
	for name, body := range files {
		p := filepath.Join(procDir, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, []byte(body), 0o600), os.Chtimes(p, time.Time{}, time.Unix(1, 0))); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStartTime(t *testing.T) {
	before := time.Now()
	cmd := exec.CommandContext(t.Context(), "sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	got, err := startTime(filepath.Join("/proc", strconv.Itoa(cmd.Process.Pid)))
	// /proc rounds the start down to 10 ms.
	if err != nil || got.Before(before.Add(-20*time.Millisecond)) || got.After(after) {
		t.Errorf("%v, %v, want a time from %v to %v", got, err, before, after)
	}
}

// Every kube-apiserver process counts, and its configuration only as it was
// when the process started.
func TestPodSecurityDefaultRefused(t *testing.T) {
	old := procDir
	t.Cleanup(func() { procDir = old })
	const flag = "kube-apiserver\x00--admission-control-config-file=/etc/ac.yaml\x00"
	const inline = "plugins:\n- name: PodSecurity\n  configuration: {defaults: {enforce: baseline}}\n"
	for _, c := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"two levels", map[string]string{"1000/cmdline": flag, "1000/stat": startedLater, "1000/root/etc/ac.yaml": inline, "42/cmdline": "kube-apiserver\x00"},
			"the kube-apiserver processes on this node enforce baseline and privileged by default"},
		{"changed", map[string]string{"42/cmdline": flag, "42/stat": startedAtBoot, "42/root/etc/ac.yaml": inline}, "ac.yaml changed after kube-apiserver started"},
		{"relative", map[string]string{"42/cmdline": "kube-apiserver\x00--admission-control-config-file=etc/ac.yaml\x00", "42/stat": startedLater,
			"42/root/etc/ac.yaml": inline}, `"etc/ac.yaml" is not an absolute path`},
		{"no start time", map[string]string{"42/cmdline": flag, "42/root/etc/ac.yaml": inline}, "42/stat"},
	} {
		fakeProc(t, c.files)
		if got, err := podSecurityDefault(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %q, %v, want an error with %q", c.name, got, err, c.want)
		}
	}
}

// The plugin's own file counts too, here the only one that changed.
func TestEnforceDefaultOwnFileChanged(t *testing.T) {
	root := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("ac.yaml", "plugins:\n- name: PodSecurity\n  path: ps.yaml\n")
	start := time.Now()
	// The clock of change times can be some milliseconds behind.
	for changed := start; !changed.After(start); {
		if time.Since(start) > 10*time.Second {
			t.Fatal("no change time after 10 s")
		}
		write("ps.yaml", "defaults: {enforce: baseline}\n")
		var st unix.Stat_t
		if err := unix.Stat(filepath.Join(root, "ps.yaml"), &st); err != nil {
			t.Fatal(err)
		}
		changed = time.Unix(st.Ctim.Unix())
	}
	if got, err := enforceDefault(root, "ac.yaml", start); err == nil || !strings.Contains(err.Error(), "ps.yaml changed after kube-apiserver started") {
		t.Errorf("%q, %v, want an error that ps.yaml changed", got, err)
	}
}

// Each link that leads to the configuration counts as the file does, a
// directory does not.
func TestEnforceDefaultChanged(t *testing.T) {
	for _, c := range []struct{ config, renamed, want string }{
		{"/link.yaml", "link.yaml", "link.yaml changed after"},
		{"/link.yaml", "conf/ac.yaml", "link.yaml changed after"},
		{"/dir/ac.yaml", "dir", "dir/ac.yaml changed after"},
		{"/conf/ac.yaml", "conf", "<nil>"},
		{"/rel.yaml", "link.yaml", "rel.yaml changed after"},
		{"/dir/abs.yaml", "link.yaml", "dir/abs.yaml changed after"},
		{"/up.yaml", "link.yaml", "up.yaml changed after"},
		{"/far.yaml", "dir", "far.yaml changed after"},
		{"/dir/../link.yaml", "dir", "link.yaml changed after"},
		{"/far.yaml", "link.yaml", "<nil>"},
		{"/conf/data.yaml", "conf/..data", "data.yaml changed after"},
	} {
		root := t.TempDir()
		conf, dir := filepath.Join(root, "conf"), filepath.Join(root, "dir")
		if err := errors.Join(os.Mkdir(conf, 0o700), os.WriteFile(filepath.Join(conf, "ps.yaml"), []byte("defaults: {enforce: baseline}\n"), 0o600),
			os.WriteFile(filepath.Join(conf, "ac.yaml"), []byte("plugins:\n- name: PodSecurity\n  path: /conf/ps.yaml\n"), 0o600),
			// As in the volume of a ConfigMap.
			os.Mkdir(filepath.Join(conf, "..1"), 0o700), os.Link(filepath.Join(conf, "ac.yaml"), filepath.Join(conf, "..1/data.yaml")),
			os.Symlink("..1", filepath.Join(conf, "..data")), os.Symlink("..data/data.yaml", filepath.Join(conf, "data.yaml")),
			os.Symlink("link.yaml", filepath.Join(root, "rel.yaml")), os.Symlink("/link.yaml", filepath.Join(conf, "abs.yaml")),
			os.Symlink("../link.yaml", filepath.Join(root, "up.yaml")), os.Symlink("dir/ac.yaml", filepath.Join(root, "far.yaml")),
			os.Symlink("conf/ac.yaml", filepath.Join(root, "link.yaml")), os.Symlink("conf", dir)); err != nil {
			t.Fatal(err)
		}
		start := changeTime(t, dir)
		if got, err := enforceDefault(root, c.config, start); got != "baseline" || err != nil {
			t.Errorf("%s: %q, %v before the change, want baseline", c.config, got, err)
		}
		renameAfter(t, filepath.Join(root, c.renamed), start)
		if got, err := enforceDefault(root, c.config, start); !strings.Contains(fmt.Sprint(err), c.want) {
			t.Errorf("%s, %s renamed: %q, %v, want %s", c.config, c.renamed, got, err, c.want)
		}
	}
}

// A link in the path of the configuration leads to a file under root.
func TestEnforceDefaultInRoot(t *testing.T) {
	for _, c := range []struct{ link, target, config, want string }{
		{"link.yaml", "/ac.yaml", "/link.yaml", "root"},
		{"link.yaml", "../ac.yaml", "/link.yaml", "root"},
		{"link.yaml", "../../conf/ac.yaml", "/link.yaml", "conf"},
		{"dir", "/conf", "/dir/ac.yaml", "conf"},
		{"dir", "conf/sub", "/dir/../ac.yaml", "conf"},
	} {
		top := t.TempDir()
		root := filepath.Join(top, "root")
		if err := errors.Join(os.MkdirAll(filepath.Join(root, "conf/sub"), 0o700), os.Symlink(c.target, filepath.Join(root, c.link))); err != nil {
			t.Fatal(err)
		}
		for dir, level := range map[string]string{".": "outside", "root": "root", "root/conf": "conf"} {
			body := "plugins:\n- name: PodSecurity\n  configuration: {defaults: {enforce: " + level + "}}\n"
			if err := os.WriteFile(filepath.Join(top, dir, "ac.yaml"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := enforceDefault(root, c.config, time.Now().Add(time.Hour)); got != c.want || err != nil {
			t.Errorf("%s with %s -> %s: %q, %v, want %s", c.config, c.link, c.target, got, err, c.want)
		}
	}
}

// A name that does not lead to the open file is an error, as is a loop.
func TestLastChangeOtherFile(t *testing.T) {
	root := t.TempDir()
	if err := errors.Join(os.Symlink("loop", filepath.Join(root, "loop")), os.WriteFile(filepath.Join(root, "a"), nil, 0o600),
		os.WriteFile(filepath.Join(root, "b"), nil, 0o600), os.Symlink("b", filepath.Join(root, "link"))); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(root, "a"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	for name, want := range map[string]string{"/a": "<nil>", "/b": "another file", "/link": "another file", "/loop": unix.ELOOP.Error()} {
		if got, err := lastChange(f, root, name); !strings.Contains(fmt.Sprint(err), want) {
			t.Errorf("%s: %v, %v, want %s", name, got, err, want)
		}
	}
}

func changeTime(t *testing.T, path string) time.Time {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		t.Fatal(err)
	}
	return time.Unix(st.Ctim.Unix())
}

// renameAfter renames path away and back until its change time, which may
// lag the clock by a tick, is after start.
func renameAfter(t *testing.T, path string, start time.Time) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !changeTime(t, path).After(start); {
		if err := errors.Join(os.Rename(path, path+".old"), os.Rename(path+".old", path)); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: no change time after %v", path, start)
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
