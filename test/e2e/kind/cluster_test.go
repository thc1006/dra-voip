//go:build e2e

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

package kind

import (
	"testing"
)

func TestKindCluster(t *testing.T) {
	for _, tc := range []struct{ env, want string }{
		{"", "dravoip-g1-e2e"},
		{"dravoip-g1-e2e-1", "dravoip-g1-e2e-1"},
	} {
		t.Setenv("DRAVOIP_E2E_CLUSTER", tc.env)
		if got := kindCluster(); got != tc.want {
			t.Errorf("DRAVOIP_E2E_CLUSTER=%q: cluster %q, want %q", tc.env, got, tc.want)
		}
	}
}
