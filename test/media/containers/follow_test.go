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

package containers_test

import (
	"context"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
)

// followRuntime is a Runtime from New whose podman calls succeed and whose
// logs -f runs script. It records the argv of logs -f and its command.
type followRuntime struct {
	*containers.Runtime
	argv []string
	cmd  *exec.Cmd
}

func newFollowRuntime(t *testing.T, script string) *followRuntime {
	t.Helper()
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	f := &followRuntime{Runtime: rt}
	rt.Cmd = func(context.Context, ...string) ([]byte, []byte, error) { return nil, nil, nil }
	rt.Attach = func(ctx context.Context, args ...string) *exec.Cmd {
		f.argv = args
		f.cmd = exec.CommandContext(ctx, "sh", "-c", script)
		return f.cmd
	}
	return f
}

// wantFollowed waits up to 5 s for Followed(name) to return want and ok.
func (f *followRuntime) wantFollowed(t *testing.T, name, want string, ok bool) {
	t.Helper()
	var log []byte
	var got bool
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) { //nolint:forbidigo // poll interval
		if log, got = f.Followed(name); string(log) == want && got == ok {
			return
		}
	}
	t.Errorf("Followed(%s) = %q, %v; want %q, %v", name, log, got, want, ok)
}

func TestFollowLogs(t *testing.T) {
	f := newFollowRuntime(t, "echo out; echo err >&2; exec sleep 60")
	spec := containers.Spec{Name: "dravoip-x", Image: "img"}
	if err := f.Start(t.Context(), spec); err != nil || f.cmd != nil {
		t.Fatalf("Start without FollowLogs: %v, logs -f %v", err, f.argv)
	}
	spec.FollowLogs = true
	if err := f.Start(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.argv, " "); got != "logs -f dravoip-x" {
		t.Errorf("stream argv %q, want logs -f dravoip-x", got)
	}
	f.wantFollowed(t, "dravoip-x", "out\nerr\n", true)
	if err := f.Remove(t.Context(), "dravoip-x"); err != nil {
		t.Fatal(err)
	}
	// A logs -f that ended by itself would not have been stopped.
	if log, ok := f.Followed("dravoip-x"); ok || f.cmd.ProcessState == nil || !f.cmd.ProcessState.Sys().(syscall.WaitStatus).Signaled() {
		t.Errorf("after Remove: Followed = %q, %v and logs -f %v; want no stream and its process killed", log, ok, f.cmd.ProcessState)
	}
}

// A stream that fails, as logs -f of a container podman does not know,
// leaves the caller to Logs.
func TestFollowLogsFailed(t *testing.T) {
	f := newFollowRuntime(t, "echo 'no such container' >&2; exit 125")
	if err := f.Start(t.Context(), containers.Spec{Name: "dravoip-x", Image: "img", FollowLogs: true}); err != nil {
		t.Fatal(err)
	}
	f.wantFollowed(t, "dravoip-x", "", false)
}
