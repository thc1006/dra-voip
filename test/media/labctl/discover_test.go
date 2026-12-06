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
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

func TestVirsh(t *testing.T) {
	h := newFakeHost(t)
	h.domains["other-vm"] = &fakeDomain{state: "running", persistent: true}
	e := h.env()
	names, err := e.virshList(t.Context(), "list", "--all", "--name")
	if err != nil || !slices.Equal(names, []string{"other-vm"}) {
		t.Errorf("list: %q %v", names, err)
	}
	if want := []string{"env", "LC_ALL=C", "virsh", "-c", "qemu:///system", "list", "--all", "--name"}; !slices.Equal(h.calls[0], want) {
		t.Errorf("argv %q, want %q", h.calls[0], want)
	}
	h.fail[virshKey("list", "--name")] = &lab.ExitError{Code: 1, Stderr: "error: failed to connect to the hypervisor"}
	if names, err := e.virshList(t.Context(), "list", "--name"); err == nil {
		t.Errorf("a failed virsh listed %q", names)
	}
	for _, uri := range []string{"", "qemu+ssh://lab/system", "qemu:///session"} {
		e.URI = uri
		if _, err := e.virsh(t.Context(), "list", "--all", "--name"); err == nil {
			t.Errorf("URI %q was taken", uri)
		}
	}
	if len(h.calls) != 2 {
		t.Errorf("%d calls, want 2: another URI must not reach virsh", len(h.calls))
	}
}
