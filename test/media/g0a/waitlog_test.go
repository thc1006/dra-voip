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
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
)

// WaitLog reads the stream of a container started with FollowLogs, so a
// podman logs slower than the wait does not lose it the line (#3036).
func TestWaitLogFollowed(t *testing.T) {
	f := newFake(t).on("run -d", fixed("", nil)).on("rm -f dravoip-x", fixed("", nil)).hang("logs dravoip-x")
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	rt.Cmd = f.runtime().Cmd
	rt.Attach = func(ctx context.Context, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", "echo G2-READY >&2; exec sleep 60")
	}
	if err := rt.Start(t.Context(), containers.Spec{Name: "dravoip-x", Image: "img", FollowLogs: true}); err != nil {
		t.Fatal(err)
	}
	if err := WaitLog(t.Context(), rt, "dravoip-x", "G2-READY", 2*time.Second); err != nil {
		t.Error(err)
	}
	if err := rt.Remove(t.Context(), "dravoip-x"); err != nil {
		t.Fatal(err)
	}
	if calls := f.calls(); slices.Contains(calls, "logs dravoip-x") {
		t.Errorf("calls %q, want no podman logs", calls)
	}
}
