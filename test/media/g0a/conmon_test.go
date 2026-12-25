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

package g0a

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
)

// fakeProc is a /proc with a process for each cmdline, by pid.
func fakeProc(t *testing.T, cmdlines map[int][]string) string {
	t.Helper()
	root := t.TempDir()
	for pid, argv := range cmdlines {
		dir := filepath.Join(root, strconv.Itoa(pid))
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(strings.Join(argv, "\x00")+"\x00"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Not processes.
	if err := os.Mkdir(filepath.Join(root, "self"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "uptime"), []byte("1 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func conmonArgv(id, name string) []string {
	return []string{"/usr/bin/conmon", "--api-version", "1", "-c", id, "-u", "u" + id, "-r", "/usr/bin/crun", "-n", name, "--exit-dir", "/x"}
}

func useProc(t *testing.T, root string) {
	old := ProcRoot
	ProcRoot = root
	t.Cleanup(func() { ProcRoot = old })
}

func TestOrphanConmons(t *testing.T) {
	useProc(t, fakeProc(t, map[int][]string{
		100: conmonArgv("abc", "dravoip-g0a-relay-1"),
		101: conmonArgv("bcd", "dravoip-g0a-relay-10"), // not a fixed name
		102: append([]string{"conmon"}, conmonArgv("def", "dravoip-g0a-ua-a")[1:]...),
		103: {"sleep", "30", "-n", "dravoip-g0a-relay-2"},
		104: conmonArgv("efg", "other"),
		// podman puts --log-tag after -n, -c and -r; its value may be -n.
		105: append(conmonArgv("fgh", "dravoip-g0a-ua-b"), "--log-tag", "-n", "-c", "-r", "--syslog"),
	}))
	got := orphanConmons(&containers.Runtime{Name: "podman"}, []string{"dravoip-g0a-relay-1", "dravoip-g0a-relay-2", "dravoip-g0a-ua-a", "dravoip-g0a-ua-b"})
	want := []conmonProc{{100, "dravoip-g0a-relay-1", "abc", "/usr/bin/crun"}, {102, "dravoip-g0a-ua-a", "def", "/usr/bin/crun"},
		{105, "dravoip-g0a-ua-b", "fgh", "/usr/bin/crun"}}
	slices.SortFunc(got, func(a, b conmonProc) int { return a.pid - b.pid })
	if !slices.Equal(got, want) {
		t.Errorf("orphanConmons = %v, want %v", got, want)
	}
	// Another uid's conmon does not count.
	ownUID++
	got = orphanConmons(&containers.Runtime{Name: "podman"}, []string{"dravoip-g0a-relay-1"})
	ownUID--
	if len(got) != 0 {
		t.Errorf("orphanConmons of another uid = %v", got)
	}
	// Without $XDG_RUNTIME_DIR the root is under /run/user.
	t.Setenv("XDG_RUNTIME_DIR", "")
	if got, want := want[0].cleanup(), fmt.Sprintf("/usr/bin/crun --root /run/user/%d/crun delete --force abc", os.Getuid()); got != want {
		t.Errorf("cleanup = %q, want %q", got, want)
	}
	// The root is named after the runtime; only crun was measured.
	runc := conmonProc{100, "dravoip-g0a-relay-1", "abc", "/usr/bin/runc"}
	if got, want := runc.cleanup(), fmt.Sprintf("/usr/bin/runc --root /run/user/%d/runc delete --force abc", os.Getuid()); got != want {
		t.Errorf("cleanup = %q, want %q", got, want)
	}
	// Where the root cannot be read there is nothing to find.
	useProc(t, filepath.Join(t.TempDir(), "missing"))
	if got := orphanConmons(&containers.Runtime{Name: "podman"}, []string{"dravoip-g0a-relay-1"}); len(got) != 0 {
		t.Errorf("orphanConmons without a proc root = %v", got)
	}
}

func TestCheckCleanConmon(t *testing.T) {
	// podman rm -f removed the container but not its conmon.
	useProc(t, fakeProc(t, map[int][]string{4242: conmonArgv("abc123", "dravoip-g0a-relay-1")}))
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/7")
	f := cleanHost(t)
	wantErr(t, checkClean(t, f), "conmon pid 4242 of dravoip-g0a-relay-1", "/usr/bin/crun --root /run/user/7/crun delete --force abc123")
	noRemovals(t, f)

	// The conmon of a container podman lists is that container's own.
	f = cleanHost(t).on("container exists dravoip-g0a-relay-1", fixed("", nil))
	err := checkClean(t, f)
	wantErr(t, err, "podman rm -f dravoip-g0a-relay-1")
	if strings.Contains(err.Error(), "crun") {
		t.Errorf("CheckClean offered crun for a listed container: %v", err)
	}
}

func TestDownConmon(t *testing.T) {
	old := conmonWait
	conmonWait = time.Second
	t.Cleanup(func() { conmonWait = old })
	root := fakeProc(t, map[int][]string{
		4242: conmonArgv("abc123", "dravoip-g0a-kamailio"),
		4343: conmonArgv("def456", "dravoip-g0a-relay-1"),
	})
	useProc(t, root)
	// relay-1's conmon exits 50 ms after its rm -f; kamailio's stays.
	f := downHost(t).on("rm -f dravoip-g0a-relay-1", func([]string) (string, string, error) {
		time.AfterFunc(50*time.Millisecond, func() { _ = os.RemoveAll(filepath.Join(root, "4343")) })
		return "", "", nil
	})
	err := down(t.Context(), downSession(t, f))
	wantErr(t, err, "conmon", "4242", "dravoip-g0a-kamailio", "abc123")
	if strings.Contains(err.Error(), "4343") {
		t.Errorf("down reported a conmon that exited: %v", err)
	}

	// The wait ends with down's context.
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		start := time.Now()
		if got := conmonGone(ctx, &containers.Runtime{Name: "podman"}, "dravoip-g0a-kamailio"); got == nil || time.Since(start) != 0 {
			t.Errorf("conmonGone on a done context = %v after %v, want an error at once", got, time.Since(start))
		}
	})

	// A container that rm -f did not remove still owns its conmon.
	f = downHost(t).on("rm -f dravoip-g0a-kamailio", fixed("", errors.New("rm failed")))
	err = down(t.Context(), downSession(t, f))
	wantErr(t, err, "rm failed")
	if strings.Contains(err.Error(), "crun") {
		t.Errorf("down offered crun for a container it did not remove: %v", err)
	}
}
