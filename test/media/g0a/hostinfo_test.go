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
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// testCommit is the commit the unit tests' git reports.
var testCommit = strings.Repeat("c0ffee", 10) + "c0ff"

func TestKernelRole(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "osrelease", "6.12.88+deb13-amd64\n")
	old := osRelease
	osRelease = filepath.Join(dir, "osrelease")
	t.Cleanup(func() { osRelease = old })
	// On a CI runner too: run.json wants the g0a-host in G0a.
	r := evidence(t, evidenceRunDir(t), captureSession())
	want := runjson.Kernel{Host: "g0a-host", Role: "g0a-host", Release: "6.12.88+deb13-amd64"}
	if len(r.Build.Kernels) != 1 || r.Build.Kernels[0] != want {
		t.Errorf("kernels %+v, want %+v", r.Build.Kernels, want)
	}
	if len(r.Captures) != 1 || r.Captures[0].Host != want.Host {
		t.Errorf("captures %+v, want the host %s", r.Captures, want.Host)
	}
}

func TestTestCommitEnv(t *testing.T) {
	head, other := testCommit, strings.Repeat("ab", 32)
	status := ""
	old := git
	git = func(args ...string) ([]byte, error) {
		if args[0] == "rev-parse" {
			return []byte(head + "\n"), nil
		}
		return []byte(status), nil
	}
	t.Cleanup(func() { git = old })
	ev := evidenceRunDir(t)
	if r := evidence(t, ev, testSession()); r.Commits != (runjson.Commits{Test: runjson.Commit(head), Analyzer: runjson.Commit(head)}) {
		t.Errorf("commits %+v, want HEAD", r.Commits)
	}
	// On a pull request, CI names the head; HEAD is GitHub's test merge.
	t.Setenv(TestCommitVar, other)
	status = " M test/media/g0a/m01.go\n"
	if r := evidence(t, ev, testSession()); r.Commits != (runjson.Commits{Test: runjson.Commit(other), Analyzer: runjson.Commit(other), TestDirty: true}) {
		t.Errorf("commits %+v, want %s and dirty", r.Commits, other)
	}
	for _, bad := range []string{other[:40], strings.ToUpper(other), "HEAD"} {
		t.Setenv(TestCommitVar, bad)
		if _, err := Evidence(EvidenceInput{Dir: ev, Topology: topology.G0a(), Call: m01, Session: testSession()}); err == nil || !strings.Contains(err.Error(), TestCommitVar) {
			t.Errorf("%s=%q: %v", TestCommitVar, bad, err)
		}
	}
}

func TestToolsDocker(t *testing.T) {
	var calls []string
	rt := &containers.Runtime{Name: "docker", Cmd: func(_ context.Context, args ...string) ([]byte, []byte, error) {
		calls = append(calls, strings.Join(args, " "))
		return []byte("28.0.4\n"), nil, nil
	}}
	dir := evidenceRunDir(t)
	r, err := Evidence(EvidenceInput{Dir: dir, Topology: topology.G0a(), Call: m01, Session: withImages(t, dir, captureSession()), Runtime: rt})
	want := runjson.Tools{Tcpdump: "4.99.5", Libpcap: "1.10.5", Go: runtime.Version(), ContainerRuntime: "docker 28.0.4", Pjsua: "2.18-9-g1ddb4e0f"}
	if err != nil || r.Build.Tools != want || strings.Join(calls, "\n") != "version --format {{.Client.Version}}" {
		t.Errorf("tools %+v, %v; want %+v; calls %q", r.Build.Tools, err, want, calls)
	}
}
