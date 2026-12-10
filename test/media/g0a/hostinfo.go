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
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// TestCommitVar names the variable that gives the commit under test, for a
// checkout whose HEAD is another commit, such as GitHub's test merge.
const TestCommitVar = "DRAVOIP_TEST_COMMIT"

var (
	// git runs git in the working directory; unit tests replace it.
	git = func(args ...string) ([]byte, error) { return exec.Command("git", args...).Output() }
	// osRelease holds the kernel release.
	osRelease = "/proc/sys/kernel/osrelease"
	commitHex = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Commits returns the commit under test, which also analyzes the run, and
// whether the worktree had changes.
func Commits() (runjson.Commits, error) {
	c := os.Getenv(TestCommitVar)
	if c == "" {
		out, err := git("rev-parse", "--verify", "HEAD^{commit}")
		if err != nil {
			return runjson.Commits{}, fmt.Errorf("git rev-parse: %w; set %s", err, TestCommitVar)
		}
		c = strings.TrimSpace(string(out))
	}
	if !commitHex.MatchString(c) {
		return runjson.Commits{}, fmt.Errorf("commit %q from %s or git is not 64 hex digits", c, TestCommitVar)
	}
	status, err := git("status", "--porcelain")
	if err != nil {
		return runjson.Commits{}, fmt.Errorf("git status: %w", err)
	}
	return runjson.Commits{Test: runjson.Commit(c), Analyzer: runjson.Commit(c), TestDirty: len(bytes.TrimSpace(status)) > 0}, nil
}

// buildHost records the tools of the run and the kernel of its host.
func buildHost(in EvidenceInput) (runjson.Tools, []runjson.Kernel, error) {
	cr := in.Session.Setup.Capture
	// The Go that built the analyzer.
	t := runjson.Tools{Tcpdump: cr.Tcpdump, Libpcap: cr.Libpcap, Go: runtime.Version()}
	for _, im := range in.Session.Setup.Images {
		if im.Ref == PjsuaImage {
			t.Pjsua = im.Labels["dra-voip.upstream.version"]
		}
	}
	if in.Runtime != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		v, err := in.Runtime.Version(ctx)
		if err != nil {
			return t, nil, err
		}
		t.ContainerRuntime = in.Runtime.Name + " " + v
	}
	release, err := os.ReadFile(osRelease)
	if err != nil {
		return t, nil, err
	}
	role := hostRole()
	return t, []runjson.Kernel{{Host: runjson.Name(role), Role: runjson.KernelRole(role), Release: strings.TrimSpace(string(release))}}, nil
}
