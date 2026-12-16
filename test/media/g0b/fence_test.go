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
	"slices"
	"testing"
)

func TestDestroy(t *testing.T) {
	f := newLabFake(t)
	f.answer = func(_ string, argv []string) (string, error, bool) {
		return "Domain 'dravoip-lab-worker-a' destroyed\n", nil, slices.Contains(argv, "destroy")
	}
	d := testDeps(t, f)
	start, end, err := Destroy(context.Background(), d, "worker-a")
	if err != nil || start.IsZero() || end.Before(start) || !slices.Contains(f.calls, ": env LC_ALL=C virsh -c qemu:///system destroy dravoip-lab-worker-a") {
		t.Errorf("Destroy = %v, %v, %v; calls %q", start, end, err, f.calls)
	}
	for _, vm := range []string{"cp", "ua-1", "worker-z"} {
		f.calls = nil
		if _, _, err := Destroy(context.Background(), d, vm); err == nil || len(f.calls) > 0 {
			t.Errorf("Destroy(%s) = %v with calls %q, want an error and none", vm, err, f.calls)
		}
	}
}
