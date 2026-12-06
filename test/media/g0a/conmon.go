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
	"bytes"
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"time"
)

// ProcRoot is where CheckClean and RunM01 look for conmon processes; unit
// tests point it away from the host's.
var ProcRoot = "/proc"

// ownUID is the uid whose conmon processes count.
var ownUID = uint32(os.Getuid())

// conmonWait is how long down waits for a removed container's conmon to go.
var conmonWait = 2 * time.Second

// A conmonProc is a conmon of ours that runs a container by its name.
type conmonProc struct {
	pid               int
	name, id, runtime string
}

func (c conmonProc) String() string {
	return fmt.Sprintf("conmon pid %d of %s, container ID %s", c.pid, c.name, c.id)
}

// cleanup is the command that ended c when measured: conmon exits once crun
// has deleted its container. The root is spelled out, as crun given a root
// under an unset $XDG_RUNTIME_DIR finds nothing and still exits 0. Only
// crun was measured; for another runtime the root is a guess by its name.
func (c conmonProc) cleanup() string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = fmt.Sprintf("/run/user/%d", ownUID)
	}
	return fmt.Sprintf("%s --root %s delete --force %s", c.runtime, filepath.Join(dir, filepath.Base(c.runtime)), c.id)
}

// orphanConmons returns the conmon processes of this uid whose -n is one of
// names. A podman killed after starting conmon but before saving the
// container's state leaves conmon running, and podman rm -f then removes
// the container but not it. The scan finds nothing where ProcRoot cannot
// be read, and cannot see docker, podman remote, or a conmon of another
// uid, such as rootful podman's or one that hidepid hides.
func orphanConmons(names []string) []conmonProc {
	dirs, err := os.ReadDir(ProcRoot)
	if err != nil {
		return nil
	}
	var found []conmonProc
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil {
			continue
		}
		dir := filepath.Join(ProcRoot, d.Name())
		if fi, err := os.Stat(dir); err != nil || fi.Sys().(*syscall.Stat_t).Uid != ownUID {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, "cmdline"))
		if err != nil {
			continue
		}
		argv := bytes.Split(bytes.TrimSuffix(b, []byte{0}), []byte{0})
		if filepath.Base(string(argv[0])) != "conmon" {
			continue
		}
		var c conmonProc
		// The first of each counts: a later one may be --log-tag's value.
		for i := 1; i+1 < len(argv); i++ {
			switch string(argv[i]) {
			case "-n":
				c.name = cmp.Or(c.name, string(argv[i+1]))
			case "-c":
				c.id = cmp.Or(c.id, string(argv[i+1]))
			case "-r":
				c.runtime = cmp.Or(c.runtime, string(argv[i+1]))
			}
		}
		if slices.Contains(names, c.name) {
			c.pid = pid
			found = append(found, c)
		}
	}
	return found
}
