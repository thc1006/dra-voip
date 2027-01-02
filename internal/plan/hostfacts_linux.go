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
	"bytes"
	"cmp"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
	"sigs.k8s.io/yaml"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/hostcheck"
	"github.com/thc1006/dra-voip/internal/nftcount"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// CollectHost runs the probes of node-facts on this host. The node's blocks
// need the nft counters in counters and the port ranges in ports. Once
// dra-voip is installed, the state directory is the node's and is not tried.
func CollectHost(ctx context.Context, counters []string, ports []Ports, installed bool) (HostFacts, error) {
	f := HostFacts{NetNSMode: proc.ProbeNetNSMode().String(), Errs: map[string]string{}}
	if err := collectPorts(ctx, &f, ports); err != nil {
		return f, err
	}
	collectRuntime(ctx, &f, counters)
	level, err := podSecurityDefault()
	if f.PodSecurity = level; err != nil {
		f.Errs["pod-security"] = err.Error()
	}
	if !installed {
		if err := checkStateDir(StateDir, 0); err != nil {
			f.Errs["state-dir"] = err.Error()
		}
	}
	if err := proc.ProbePeerPidfd(); err != nil {
		f.Errs["peer-pidfd"] = err.Error()
	}
	switch vm, bound, err := hostcheck.VMGenID(); {
	case err != nil:
		f.Errs["vmgenid"] = err.Error()
	case vm && !bound:
		f.Errs["vmgenid"] = "a VM with no device bound to the vmgenid driver"
	}
	return f, nil
}

// Seams for tests: probes no test file system fails.
var (
	openDirect = func(path string) (int, error) {
		return unix.Open(path, unix.O_RDONLY|unix.O_DIRECT|unix.O_CLOEXEC, 0)
	}
	renameExchange = func(a, b string) error {
		return unix.Renameat2(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_EXCHANGE)
	}
)

// checkStateDir checks dir as the node will: a directory, not a link, owned
// by uid with mode 0700, not on tmpfs, where O_DIRECT reads and
// RENAME_EXCHANGE work. It tries the last two in a directory of its own.
func checkStateDir(dir string, uid int) (err error) {
	var st unix.Stat_t
	if err := unix.Lstat(dir, &st); err != nil {
		return &os.PathError{Op: "lstat", Path: dir, Err: err}
	}
	switch {
	case st.Mode&unix.S_IFMT != unix.S_IFDIR:
		return fmt.Errorf("%s is not a directory", dir)
	case int(st.Uid) != uid:
		return fmt.Errorf("%s is owned by uid %d, not %d", dir, st.Uid, uid)
	case st.Mode&0o7777 != 0o700:
		return fmt.Errorf("%s has mode %04o, not 0700", dir, st.Mode&0o7777)
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(dir, &fs); err != nil {
		return &os.PathError{Op: "statfs", Path: dir, Err: err}
	}
	if fs.Type == unix.TMPFS_MAGIC {
		return fmt.Errorf("%s is on tmpfs", dir)
	}
	tmp, err := os.MkdirTemp(dir, ".preflight-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(tmp)) }()
	a, b := filepath.Join(tmp, "a"), filepath.Join(tmp, "b")
	if err := os.WriteFile(a, make([]byte, 4096), 0o600); err != nil {
		return err
	}
	if err := directRead(a); err != nil {
		return fmt.Errorf("%s: O_DIRECT read: %w", dir, err)
	}
	if err := os.WriteFile(b, nil, 0o600); err != nil {
		return err
	}
	if err := renameExchange(a, b); err != nil {
		return fmt.Errorf("%s: RENAME_EXCHANGE: %w", dir, err)
	}
	return nil
}

// directRead reads 4096 bytes of path with O_DIRECT into an aligned buffer.
func directRead(path string) error {
	fd, err := openDirect(path)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	buf, err := unix.Mmap(-1, 0, 4096, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_ANON|unix.MAP_PRIVATE)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Munmap(buf) }()
	n, err := unix.Pread(fd, buf, 0)
	if err == nil && n != len(buf) {
		err = fmt.Errorf("read %d of %d bytes", n, len(buf))
	}
	return err
}

// Seams for tests.
var (
	sysctlDir = hostcheck.SysctlDir
	procDir   = "/proc"
	sockets   = sockdiag.Reader{All: sockdiag.Read, Ports: sockdiag.ReadPorts, Every: true}
)

// collectPorts reads the port sysctls, the IPv4 addresses, the sockets on
// dra-voip-node's readyz port and on ports, and the commands of the
// processes that hold them.
func collectPorts(ctx context.Context, f *HostFacts, ports []Ports) error {
	var err error
	if f.PortRange, f.ReservedPorts, f.UnprivilegedPortStart, err = hostcheck.PortSysctls(sysctlDir); err != nil {
		return err
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return err
	}
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() {
			f.Addresses = append(f.Addresses, p.Addr())
		}
	}
	f.UDP.Complete, f.TCP.Complete = true, true
	for _, p := range append(ports, Ports{sockdiag.TCP, readyzIP, endpoint.NodeReadyzPort, endpoint.NodeReadyzPort}) {
		s, err := sockets.Occupied(ctx, p.Bind, p.Proto, p.First, p.Last)
		if err != nil {
			return err
		}
		d := &f.UDP
		if p.Proto == sockdiag.TCP {
			d = &f.TCP
		}
		d.Sockets = slices.Concat(d.Sockets, s.Live, s.Orphan)
		d.Complete = d.Complete && s.Complete
	}
	f.Owners = socketOwners()
	return nil
}

// socketOwners maps the inode of each socket a process holds to the
// process. Processes that end meanwhile are left out.
func socketOwners() map[uint64]Process {
	owners := map[uint64]Process{}
	pids, _ := os.ReadDir(procDir)
	for _, p := range pids {
		if _, err := strconv.Atoi(p.Name()); err != nil {
			continue
		}
		comm, err := os.ReadFile(filepath.Join(procDir, p.Name(), "comm"))
		if err != nil {
			continue
		}
		owner := Process{Comm: strings.TrimSpace(string(comm)), Parent: parentComm(p.Name())}
		fds := filepath.Join(procDir, p.Name(), "fd")
		entries, _ := os.ReadDir(fds)
		for _, e := range entries {
			l, _ := os.Readlink(filepath.Join(fds, e.Name()))
			if n, ok := strings.CutPrefix(l, "socket:["); ok {
				if ino, err := strconv.ParseUint(strings.TrimSuffix(n, "]"), 10, 64); err == nil {
					owners[ino] = owner
				}
			}
		}
	}
	return owners
}

// parentComm returns the command of pid's parent, the field after the state
// in /proc/<pid>/stat, or "" when it cannot be read.
func parentComm(pid string) string {
	stat, _ := os.ReadFile(filepath.Join(procDir, pid, "stat"))
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	if len(fields) < 2 {
		return ""
	}
	comm, _ := os.ReadFile(filepath.Join(procDir, fields[1], "comm"))
	return strings.TrimSpace(string(comm))
}

// Seams for tests.
var (
	runCmd = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, name, args...).Output()
	}
	nftTable   = nftcount.TableHandle
	nftCounter = nftcount.Read
)

// collectRuntime reads containerd's config, the CDI specs of our kind
// outside /var/run/cdi, the kubelet's log verbosity and the nft table inet
// dravoip with the counters.
func collectRuntime(ctx context.Context, f *HostFacts, counters []string) {
	fail := func(err error, items ...string) {
		for _, i := range items {
			f.Errs[i] = err.Error()
		}
	}
	if out, err := runCmd(ctx, "containerd", "config", "dump"); err != nil {
		fail(fmt.Errorf("containerd config dump: %w", err), "containerd-cdi", "systemd-cgroup", "cdi-other-dirs")
	} else {
		f.Containerd = parseContainerd(string(out))
		if f.OurSpecs, err = ourSpecs(f.Containerd.CDISpecDirs, files.CDIDir); err != nil {
			fail(err, "cdi-other-dirs")
		}
	}
	if out, err := runCmd(ctx, "journalctl", "-b", "-u", "kubelet", "-o", "cat", "--no-pager"); err != nil {
		fail(fmt.Errorf("journalctl: %w", err), "kubelet-verbosity")
	} else {
		f.KubeletVerbosity = kubeletVerbosity(string(out))
	}
	if _, err := nftTable(ctx, nftcount.Table); err != nil {
		fail(fmt.Errorf("table inet %s: %w", nftcount.Table, err), "nft")
		return
	}
	for _, c := range counters {
		if _, err := nftCounter(ctx, nftcount.Table, c); err != nil {
			fail(fmt.Errorf("counter %s: %w", c, err), "nft")
			return
		}
	}
}

// podSecurityDefault returns the level that the kube-apiserver running here
// enforces in a namespace without a label for it. It fails when there are
// several that differ, as on a host that also runs a kind cluster.
func podSecurityDefault() (string, error) {
	cmdlines, err := filepath.Glob(filepath.Join(procDir, "[0-9]*", "cmdline"))
	if err != nil {
		return "", err
	}
	level := ""
	for _, c := range cmdlines {
		b, _ := os.ReadFile(c)
		args := strings.Split(string(b), "\x00")
		if filepath.Base(args[0]) != "kube-apiserver" {
			continue
		}
		l, err := processLevel(filepath.Dir(c), args)
		if err != nil {
			return "", err
		}
		if level != "" && l != level {
			return "", fmt.Errorf("the kube-apiserver processes on this node enforce %s and %s by default", level, l)
		}
		level = l
	}
	if level == "" {
		return "", errors.New("no kube-apiserver process on this node")
	}
	return level, nil
}

// processLevel is podSecurityDefault for the kube-apiserver with args whose
// /proc directory is dir. With the PodSecurity plugin off or without a
// configuration of it, the level is privileged.
func processLevel(dir string, args []string) (string, error) {
	off, err := pluginNames(args, "--disable-admission-plugins")
	if err != nil {
		return "", err
	}
	// The deprecated flag names every plugin that is on.
	on, err := pluginNames(args, "--admission-control")
	if err != nil {
		return "", err
	}
	if len(flagValues(args, "--admission-control")) > 0 && !slices.Contains(on, "PodSecurity") {
		return "privileged", nil
	}
	configs := flagValues(args, "--admission-control-config-file")
	if len(configs) == 0 || slices.Contains(off, "PodSecurity") {
		return "privileged", nil
	}
	config := configs[len(configs)-1]
	if !filepath.IsAbs(config) {
		return "", fmt.Errorf("--admission-control-config-file %q is not an absolute path", config)
	}
	start, err := startTime(dir)
	if err != nil {
		return "", err
	}
	return enforceDefault(filepath.Join(dir, "root"), config, start)
}

// pluginNames returns the admission plugins that flag names in args. Like
// kube-apiserver, it reads each value as a line of CSV.
func pluginNames(args []string, flag string) ([]string, error) {
	var names []string
	for _, v := range flagValues(args, flag) {
		if v == "" {
			continue
		}
		l, err := csv.NewReader(strings.NewReader(v)).Read()
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", flag, v, err)
		}
		names = append(names, l...)
	}
	return names, nil
}

// startTime returns when the process with the /proc directory dir started.
func startTime(dir string) (time.Time, error) {
	stat, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		return time.Time{}, err
	}
	ticks, err := proc.StartTicks(stat)
	if err != nil {
		return time.Time{}, err
	}
	var up unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &up); err != nil {
		return time.Time{}, os.NewSyscallError("clock_gettime", err)
	}
	// A tick is 10 ms in /proc on every architecture we build for.
	return time.Now().Add(time.Duration(ticks)*10*time.Millisecond - time.Duration(up.Nano())), nil
}

// enforceDefault returns defaults.enforce of the PodSecurity plugin in the
// AdmissionConfiguration config, a file under root. The plugin's own
// configuration is in config or in the file it names. kube-apiserver reads
// both only at its start, so neither may have changed since start.
func enforceDefault(root, config string, start time.Time) (string, error) {
	type podSecurity struct {
		Defaults struct {
			Enforce string `json:"enforce"`
		} `json:"defaults"`
	}
	var ac struct {
		Plugins []struct {
			Name          string       `json:"name"`
			Path          string       `json:"path"`
			Configuration *podSecurity `json:"configuration"`
		} `json:"plugins"`
	}
	read := func(name string, into any) error {
		path, _, err := followLinks(root, name)
		if err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		b, err := io.ReadAll(f)
		if err != nil {
			return err
		}
		// Only after the read: what changed before it has its new time.
		changed, err := lastChange(f, root, name)
		if err != nil {
			return err
		}
		if changed.After(start) {
			return fmt.Errorf("%s changed after kube-apiserver started: restart kube-apiserver", filepath.Join(root, name))
		}
		return yaml.Unmarshal(b, into)
	}
	if err := read(config, &ac); err != nil {
		return "", err
	}
	for _, p := range ac.Plugins {
		if p.Name != "PodSecurity" {
			continue
		}
		ps := p.Configuration
		if ps == nil {
			ps = &podSecurity{}
			if !filepath.IsAbs(p.Path) {
				p.Path = filepath.Join(filepath.Dir(config), p.Path)
			}
			if err := read(p.Path, ps); err != nil {
				return "", err
			}
		}
		// kube-apiserver takes only the first entry of a plugin.
		return cmp.Or(ps.Defaults.Enforce, "privileged"), nil
	}
	return "privileged", nil
}

// lastChange returns the latest change time of f, the file name under root,
// and of each link that leads to it. A renamed file keeps its modification
// time. It is an error if name does not lead to f.
func lastChange(f *os.File, root, name string) (time.Time, error) {
	path, last, err := followLinks(root, name)
	if err != nil {
		return time.Time{}, err
	}
	var opened, st unix.Stat_t
	if err := errors.Join(unix.Fstat(int(f.Fd()), &opened), unix.Lstat(path, &st)); err != nil {
		return time.Time{}, fmt.Errorf("stat %s: %w", path, err)
	}
	if st.Dev != opened.Dev || st.Ino != opened.Ino {
		return time.Time{}, fmt.Errorf("%s is another file than the one read", path)
	}
	if c := time.Unix(opened.Ctim.Unix()); c.After(last) {
		last = c
	}
	return last, nil
}

// followLinks looks up name as a process with the root directory root does:
// each link, absolute or relative, leads to a file under root. It returns
// the path without links and the latest change time of the links.
func followLinks(root, name string) (string, time.Time, error) {
	var last time.Time
	links := 0
	// dir, under root, has no link in it, and rest is yet to be looked up.
	dir, rest := "/", name
	for rest != "" {
		var elem string
		elem, rest, _ = strings.Cut(rest, "/")
		if elem == "" || elem == "." || elem == ".." {
			dir = filepath.Join(dir, elem)
			continue
		}
		path := filepath.Join(root, dir, elem)
		var st unix.Stat_t
		if err := unix.Lstat(path, &st); err != nil {
			return "", last, &os.PathError{Op: "lstat", Path: path, Err: err}
		}
		if st.Mode&unix.S_IFMT != unix.S_IFLNK {
			dir = filepath.Join(dir, elem)
			continue
		}
		// As many as the kernel follows.
		if links++; links > 40 {
			return "", last, &os.PathError{Op: "lstat", Path: path, Err: unix.ELOOP}
		}
		if c := time.Unix(st.Ctim.Unix()); c.After(last) {
			last = c
		}
		target, err := os.Readlink(path)
		if err != nil {
			return "", last, err
		}
		if filepath.IsAbs(target) {
			dir = "/"
		}
		rest = target + "/" + rest
	}
	return filepath.Join(root, dir), last, nil
}

// ourSpecs returns the CDI spec files of our kind in dirs other than ours.
// Files that do not parse are left out, as CDI leaves them out.
func ourSpecs(dirs []string, ours string) ([]string, error) {
	var found []string
	for _, d := range dirs {
		if filepath.Clean(d) == ours {
			continue
		}
		entries, err := os.ReadDir(d)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if ext := filepath.Ext(e.Name()); e.IsDir() || ext != ".json" && ext != ".yaml" {
				continue
			}
			p := filepath.Join(d, e.Name())
			b, err := os.ReadFile(p)
			if err != nil {
				return nil, err
			}
			var spec struct {
				Kind string `json:"kind"`
			}
			if yaml.Unmarshal(b, &spec) == nil && spec.Kind == files.CDIKind {
				found = append(found, p)
			}
		}
	}
	return found, nil
}
