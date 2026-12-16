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
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/labctl"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// Deps are what a G0b run needs from outside. Build is the record of the
// build StateDir/current names; Mono is the host's monotonic clock.
// Commits are the commits of the test and analyzer, which run.json records.
// With G2 the call goes through the Kamailio and relays of the chart, which
// the run neither starts nor removes. G2Mark is the run ID of the
// needs-revert mark of the run that installed the chart: the run starts
// on it and leaves it. G2Images are the NAME@DIGEST references of the
// images its stage loaded, as StageRefs gives them.
type Deps struct {
	Exec     lab.Exec
	Start    lab.Starter
	SSH      lab.SSH
	Lab      lab.Lab
	Topology topology.Topology
	StateDir string
	Build    lab.BuildRecord
	Commits  runjson.Commits
	Now      func() time.Time
	Mono     func() time.Duration
	Sleep    func(context.Context, time.Duration) error
	G2       bool
	G2Mark   string
	G2Images []string
}

// hostRoot is the lab host's /; tests replace it.
var hostRoot fs.FS = os.DirFS("/")

// env is d as labctl's Env, for the reads a run shares with the build
// checks.
func (d Deps) env() labctl.Env {
	return labctl.Env{Exec: d.Exec, Start: d.Start, Now: d.Now, Sleep: d.Sleep, Lab: d.Lab,
		StateDir: d.StateDir, URI: labctl.SystemURI, SSH: d.SSH, Log: io.Discard}
}

// host runs argv on the lab host.
func (d Deps) host(ctx context.Context, argv ...string) ([]byte, error) {
	out, stderr, err := d.Exec(ctx, argv, nil)
	if err != nil {
		return out, fmt.Errorf("%s: %w: %s", strings.Join(argv, " "), err, strings.TrimSpace(string(stderr)))
	}
	return out, nil
}

// sudo runs argv as root on the lab host, if the root allowlist has it.
func (d Deps) sudo(ctx context.Context, argv ...string) ([]byte, error) {
	c, err := lab.Sudo(lab.SudoCall{Argv: argv}, d.StateDir)
	if err != nil {
		return nil, err
	}
	return d.host(ctx, c.Argv...)
}

// injector runs the injector beside g0run with args, as root in the lab's
// injection point.
func (d Deps) injector(ctx context.Context, args ...string) ([]byte, error) {
	bin, err := lab.Tool("injector")
	if err != nil {
		return nil, err
	}
	return d.sudo(ctx, lab.InjectorExec(append([]string{bin}, args...)...)...)
}

// vm runs argv on lab VM name over ssh.
func (d Deps) vm(ctx context.Context, name string, argv ...string) ([]byte, error) {
	v, err := d.Lab.VM(name)
	if err != nil {
		return nil, err
	}
	out, _, err := onVM(ctx, d.Exec, d.SSH, v.Mgmt, nil, argv...)
	return out, err
}

// buildHost is the last lab host state the build recorded.
func (d Deps) buildHost() (lab.HostState, bool) {
	if len(d.Build.HostStates) == 0 {
		return lab.HostState{}, false
	}
	return d.Build.HostStates[len(d.Build.HostStates)-1], true
}
