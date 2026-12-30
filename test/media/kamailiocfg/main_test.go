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

package kamailiocfg_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
)

// TestMain starts a copy of the test binary that removes this process's
// containers once it ends without its cleanups, as on a -timeout panic.
func TestMain(m *testing.M) {
	if pid := os.Getenv("DRAVOIP_LEFTOVERS_OF"); pid != "" {
		removeLeftovers(pid)
		return
	}
	r, done, err := os.Pipe()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	c := exec.Command(os.Args[0])
	c.Env = append(os.Environ(), "DRAVOIP_LEFTOVERS_OF="+strconv.Itoa(os.Getpid()))
	c.Stdin, c.Stdout, c.Stderr = r, os.Stdout, os.Stderr
	// Out of this group, which a Ctrl-C or a kill of the group ends.
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	_ = r.Close()
	code := m.Run()
	// The cleanups ran.
	_, _ = done.Write([]byte{1})
	os.Exit(code)
}

// removeLeftovers waits for the test process pid to end and, unless it
// wrote that its cleanups ran, removes the containers whose names hold pid.
func removeLeftovers(pid string) {
	if b, _ := io.ReadAll(os.Stdin); len(b) > 0 {
		return
	}
	// go test closes the output WaitDelay after the test process ended.
	signal.Ignore(syscall.SIGPIPE)
	rt, err := containers.New()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	// A container that pid's last podman run was still creating shows up
	// only in a later list, so list again until no new name shows up.
	tried := map[string]bool{}
	for {
		// rm -f kills a container 10 s after it asked it to stop.
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		out, _, err := rt.Cmd(ctx, "ps", "-a", "--format", "{{.Names}}")
		cancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "listing the leftovers of test process %s: %v\n", pid, err)
			os.Exit(1)
		}
		names := slices.DeleteFunc(strings.Fields(string(out)), func(name string) bool {
			return tried[name] || !strings.HasPrefix(name, containers.Prefix) || !slices.Contains(strings.Split(name, "-"), pid)
		})
		if len(names) == 0 {
			return
		}
		for _, name := range names {
			tried[name] = true
			printLog(rt, name)
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			err := rt.Remove(ctx, name)
			cancel()
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				continue
			}
			fmt.Printf("removed %s, a leftover of test process %s\n", name, pid)
		}
	}
}

// printLog prints the last 50 lines of name's log: a test that the -timeout
// ended printed none.
func printLog(rt *containers.Runtime, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	log, err := rt.Logs(ctx, name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "log of %s: %v\n", name, err)
		return
	}
	lines := strings.SplitAfter(string(log), "\n")
	fmt.Printf("end of the log of %s:\n%s", name, strings.Join(lines[max(0, len(lines)-51):], ""))
}

// fakePodman puts a podman first on the PATH of env that lists the
// containers in the file DRAVOIP_LEFTOVERS_CHILD names, which starts as
// names, and removes them from it. Its first remove adds the names in the
// file list.late, if there is one. It fails to remove a name in list.stuck.
func fakePodman(t *testing.T, names string) (env []string, list string) {
	t.Helper()
	dir := t.TempDir()
	list = filepath.Join(dir, "containers")
	podman := `#!/bin/sh
c=$DRAVOIP_LEFTOVERS_CHILD
case $1 in
ps) cat "$c" ;;
logs) seq -f "$2 line %g" 60 ;;
rm) if grep -Fqx "$3" "$c.stuck" 2>/dev/null; then exit 1; fi
    grep -Fvx "$3" "$c" >"$c.new"; mv "$c.new" "$c"; [ ! -e "$c.late" ] || { cat "$c.late" >>"$c"; rm "$c.late"; } ;;
esac
`
	err := os.WriteFile(list, []byte(names), 0o644)
	if err := errors.Join(err, os.WriteFile(filepath.Join(dir, "podman"), []byte(podman), 0o755)); err != nil {
		t.Fatal(err)
	}
	return append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "CONTAINER_RUNTIME=podman", "DRAVOIP_LEFTOVERS_CHILD="+list), list
}

// TestTimeoutLeftovers checks that the container of a test process that
// the -timeout ends is removed after it, and another process's is not.
func TestTimeoutLeftovers(t *testing.T) {
	other := fmt.Sprintf("%sleftovers-test-%d\n", containers.Prefix, os.Getpid())
	env, list := fakePodman(t, other)
	cmd := exec.Command(os.Args[0], "-test.run=^TestTimeoutLeftoversChild$", "-test.timeout=1s")
	cmd.Env = env
	// It waits for the copy too, which writes to the same output.
	out, _ := cmd.CombinedOutput()
	removed := fmt.Sprintf("removed %sleftovers-test-%d,", containers.Prefix, cmd.Process.Pid)
	if !strings.Contains(string(out), "panic: test timed out after 1s") || !strings.Contains(string(out), removed) {
		t.Errorf("test process output:\n%s\nwant its timeout and %q", out, removed)
	}
	// The last 50 lines of its log, and no more, come first.
	left := strings.TrimSuffix(strings.TrimPrefix(removed, "removed "), ",")
	if log := string(out); strings.Contains(log, left+" line 10\n") || !strings.Contains(log, left+" line 11\n") || !strings.Contains(log, left+" line 60\n"+removed) {
		t.Errorf("test process output:\n%s\nwant lines 11 to 60 of the log of %s", out, left)
	}
	if b, err := os.ReadFile(list); err != nil || string(b) != other {
		t.Errorf("containers after it: %q, %v; want %q", b, err, other)
	}
}

// TestLeftoversWithoutOutput checks that the copy removes every leftover
// when its output is closed before it starts.
func TestLeftoversWithoutOutput(t *testing.T) {
	env, list := fakePodman(t, "dravoip-a-4242\ndravoip-b-4242-db\ndravoip-c-4243\n")
	stdin, ended, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	gone, output, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(env, "DRAVOIP_LEFTOVERS_OF=4242")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, output, output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Closing ended without a byte says the test process ended at once.
	for _, f := range []*os.File{stdin, output, gone, ended} {
		_ = f.Close()
	}
	err = cmd.Wait()
	if b, rerr := os.ReadFile(list); err != nil || rerr != nil || string(b) != "dravoip-c-4243\n" {
		t.Errorf("copy ended with %v; containers after it: %q, %v; want only dravoip-c-4243", err, b, rerr)
	}
}

// TestLateLeftovers checks that the copy also removes a container that
// appears after it listed the leftovers.
func TestLateLeftovers(t *testing.T) {
	env, list := fakePodman(t, "dravoip-a-4242\ndravoip-c-4243\n")
	if err := os.WriteFile(list+".late", []byte("dravoip-b-4242-db\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(env, "DRAVOIP_LEFTOVERS_OF=4242")
	out, err := cmd.CombinedOutput()
	if b, rerr := os.ReadFile(list); err != nil || rerr != nil || string(b) != "dravoip-c-4243\n" {
		t.Errorf("copy ended with %v, output:\n%s\ncontainers after it: %q, %v; want only dravoip-c-4243", err, out, b, rerr)
	}
}

// TestStuckLeftover checks that the copy ends when it cannot remove a
// leftover, and leaves that one listed.
func TestStuckLeftover(t *testing.T) {
	env, list := fakePodman(t, "dravoip-a-4242\ndravoip-b-4242\n")
	if err := os.WriteFile(list+".stuck", []byte("dravoip-a-4242\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0])
	cmd.Env = append(env, "DRAVOIP_LEFTOVERS_OF=4242")
	out, err := cmd.CombinedOutput()
	if b, rerr := os.ReadFile(list); err != nil || rerr != nil || string(b) != "dravoip-a-4242\n" {
		t.Errorf("copy ended with %v, output:\n%s\ncontainers after it: %q, %v; want exit 0 and only dravoip-a-4242", err, out, b, rerr)
	}
}

// TestTimeoutLeftoversChild adds a container to the list of the fake
// podman that TestTimeoutLeftovers made, and waits for the -timeout.
func TestTimeoutLeftoversChild(t *testing.T) {
	list := os.Getenv("DRAVOIP_LEFTOVERS_CHILD")
	if list == "" {
		t.Skip("run by TestTimeoutLeftovers")
	}
	f, err := os.OpenFile(list, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprintf(f, "%sleftovers-test-%d\n", containers.Prefix, os.Getpid())
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	select {}
}
