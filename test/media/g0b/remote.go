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

package g0b

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"path"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// RunsDir holds a directory for each run on the ua VMs.
const RunsDir = "/var/lib/dravoip/runs"

// ErrSudo is sudo on a VM refusing or failing to find podman, so podman
// never ran.
var ErrSudo = errors.New("sudo on the lab VM cannot run podman")

// sudoFailed is the last stderr line of a remote command whose sudo probe
// failed; podman never prints it.
const sudoFailed = "dravoip: sudo -n -l podman failed"

// RemoteRuntime runs podman as root on host over ssh. Rootful: an ssh
// session has no XDG_RUNTIME_DIR, which rootless podman needs. sudo's own
// failure exits 1, as podman container exists does for a missing
// container, so each command first asks sudo -n -l podman, in the same
// session, whether podman may run and is found; when not, the call is
// ErrSudo. ssh's own failure, exit status 255, is lab.ErrTransport.
func RemoteRuntime(e lab.Exec, s lab.SSH, host netip.Addr) *containers.Runtime {
	script := `sudo -n -l podman >/dev/null || { echo "` + sudoFailed + `" >&2; exit 1; }; exec sudo -n podman "$@"`
	return &containers.Runtime{Name: "podman", Cmd: func(ctx context.Context, args ...string) ([]byte, []byte, error) {
		argv, err := s.Argv(host, slices.Concat([]string{"sh", "-c", script, "sh"}, args))
		if err != nil {
			return nil, nil, err
		}
		stdout, stderr, err := e(ctx, argv, nil)
		if exit, ok := errors.AsType[*lab.ExitError](err); ok {
			lines := strings.Split(strings.TrimSpace(exit.Stderr), "\n")
			switch {
			case exit.Code == 255:
				err = fmt.Errorf("ssh to %v: %w: %s", host, lab.ErrTransport, exit.Stderr)
			case exit.Code == 1 && lines[len(lines)-1] == sudoFailed:
				err = fmt.Errorf("%v: %w: %s", host, ErrSudo, strings.TrimSpace(exit.Stderr))
			default:
				err = &containers.ExitError{Code: exit.Code, Stderr: exit.Stderr}
			}
		}
		return stdout, stderr, err
	}}
}

// UASpec is ua's container on its ua VM for run runID: the G0a UA on the
// VM's own addresses, with its in and out directories under RunsDir.
func UASpec(t topology.Topology, ua topology.UA, runID string, args []string) containers.Spec {
	dir := path.Join(RunsDir, runID, ua.Name)
	return containers.Spec{Name: t.Network + "-" + ua.Name, Image: g0a.PjsuaImage, HostNetwork: true,
		Labels: map[string]string{"io.dravoip.tool": "g0run", "io.dravoip.run": runID},
		Tmpfs:  []string{"/run/pjsua:rw,size=256m,mode=1777"},
		Mounts: []containers.Mount{
			{Host: path.Join(dir, "out"), Container: "/out"},
			{Host: path.Join(dir, "in"), Container: "/in", ReadOnly: true},
		},
		Args: append([]string{"pjsua-wrapper", "/out"}, args...)}
}
