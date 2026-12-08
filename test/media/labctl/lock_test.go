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
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// tempHome points HOME, and so LockPath, at a new directory.
func tempHome(t *testing.T) string {
	home := t.TempDir()
	t.Setenv("HOME", home)
	return home
}

func TestLockExclusive(t *testing.T) {
	home := tempHome(t)
	if p, err := LockPath(); err != nil || p != filepath.Join(home, ".dra-voip-lab.lock") {
		t.Fatalf("LockPath = %q, %v", p, err)
	}
	f, err := Lock("up", filepath.Join(home, "state"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = Lock("down", filepath.Join(home, "state"))
	if err == nil || !strings.Contains(err.Error(), "pid "+strconv.Itoa(os.Getpid())) || !strings.Contains(err.Error(), "up") {
		t.Errorf("second Lock = %v, want the holder's pid and command", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	g, err := Lock("down", filepath.Join(home, "state"))
	if err != nil {
		t.Fatalf("Lock after the holder closed: %v", err)
	}
	_ = g.Close()
}

func TestLockSharedAcrossStateDirs(t *testing.T) {
	home := tempHome(t)
	a, b := filepath.Join(home, "a"), filepath.Join(home, "b")
	if err := os.Mkdir(a, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(a, filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range [][4]string{
		{"up", a, "up", b},
		{"up", a, "down", b},
		{"g0run lab m01", a, "down", b},
		{"up", a, "down", filepath.Join(home, "link")},
		{"up", a, "down", a + "/"},
	} {
		f, err := Lock(tc[0], tc[1])
		if err != nil {
			t.Fatal(err)
		}
		if g, err := Lock(tc[2], tc[3]); err == nil {
			t.Errorf("%s on %s took the lock %s holds on %s", tc[2], tc[3], tc[0], tc[1])
			_ = g.Close()
		}
		_ = f.Close()
	}
}

// TestInheritedLockChild is the child of TestInheritedLock: it takes fd 3
// as the lock, checks that its own children would not get it, and exits,
// closing only its own fd.
func TestInheritedLockChild(t *testing.T) {
	if os.Getenv("LABCTL_LOCK_CHILD") == "" {
		t.Skip("run by TestInheritedLock")
	}
	f, err := InheritedLock(3)
	if err != nil {
		fmt.Println("child:", err)
		os.Exit(3)
	}
	if flags, err := unix.FcntlInt(f.Fd(), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC == 0 {
		fmt.Printf("child: fd 3 has flags %#x, %v; want FD_CLOEXEC\n", flags, err)
		os.Exit(4)
	}
	_ = f.Close()
	os.Exit(0)
}

// holds reports whether fd of this process holds a write flock.
func holds(t *testing.T, fd uintptr) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", fd))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(string(b), "FLOCK") && strings.Contains(string(b), "WRITE")
}

func TestInheritedLock(t *testing.T) {
	home := tempHome(t)
	lock, err := Lock("rebuild", home)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	child := func(f *os.File) error {
		cmd := exec.Command(os.Args[0], "-test.run=^TestInheritedLockChild$")
		cmd.Env = append(os.Environ(), "LABCTL_LOCK_CHILD=1")
		cmd.ExtraFiles = []*os.File{f}
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, out)
		}
		return nil
	}
	if err := child(lock); err != nil {
		t.Errorf("child with the held lock: %v", err)
	}
	if !holds(t, lock.Fd()) {
		t.Error("the parent lost its lock when the child exited")
	}
	if _, err := Lock("down", home); err == nil {
		t.Error("the lock is free after the child exited")
	}

	other, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	path, _ := LockPath()
	unlocked, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unlocked.Close() }()
	for name, f := range map[string]*os.File{"another file": other, "the lock file, not locked": unlocked} {
		if err := child(f); err == nil {
			t.Errorf("%s passed as the lock", name)
		}
	}
	if f, err := InheritedLock(9999); err == nil {
		t.Error("a closed fd passed as the lock")
		_ = f.Close()
	}
}
