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
	"strings"
	"testing"
)

// The relay runs in its Pod's last container, whose status the API may
// list in any place.
func TestRelayContainer(t *testing.T) {
	pod := `{"spec":{"containers":[{"name":"log"},{"name":"helper"},{"name":"relay"}]},"status":{"containerStatuses":[
		{"name":"helper","containerID":"containerd://c1","restartCount":3},{"name":"relay","containerID":"containerd://c2","restartCount":0},
		{"name":"log","containerID":"containerd://c3","restartCount":3}]}}`
	f := newLabFake(t)
	f.answer = func(_ string, argv []string) (string, error, bool) {
		return pod, nil, strings.HasSuffix(strings.Join(argv, " "), "get pod relay-3 -n voip-ns1 -o json")
	}
	d := testDeps(t, f)
	if c, _, err := readRelayContainer(t.Context(), d, "relay-3", "voip-ns1"); err != nil || c.Name != "relay" || c.RestartCount != 0 {
		t.Errorf("readRelayContainer() = %+v, %v; want the container relay", c, err)
	}
	pod = `{"metadata":{"name":"relay-3","uid":"u1"},"spec":{"containers":[]}}`
	if _, _, err := relayProcess(t.Context(), d, "relay-1", "relay-3", "voip-ns1"); err == nil || !strings.Contains(err.Error(), "pod relay-3 has no container") {
		t.Errorf("relayProcess() of a Pod without containers = %v, want an error that says so", err)
	}
}
