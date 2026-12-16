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

package g1

import (
	"errors"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestCheckDone(t *testing.T) {
	for _, tc := range []struct {
		name        string
		fail, void  bool
		want        runjson.JudgmentResult
		wantReasons []runjson.Reason
	}{
		{"nothing wrong", false, false, "holds", nil},
		{"void", false, true, "void", []runjson.Reason{"precondition/k01-x: v"}},
		{"fail keeps the void", true, true, "fail", []runjson.Reason{"acceptance-limit/k01-x: f", "precondition/k01-x: v"}},
	} {
		c := check{kind: "k01-x"}
		if tc.fail {
			c.fail("f")
		}
		if tc.void {
			c.voidf("precondition", "v")
		}
		o := c.done("snapshot-1")
		if o.Result != tc.want || !slices.Equal(o.Reasons, tc.wantReasons) || !slices.Equal(o.Evidence, []runjson.ID{"snapshot-1"}) {
			t.Errorf("%s: got %+v, want %s with %q", tc.name, o, tc.want, tc.wantReasons)
		}
	}
}

func TestGone(t *testing.T) {
	for _, tc := range []struct {
		name, err string
		want      bool
	}{
		{"read", "", false},
		{"not found", `kubectl get: exit status 1: Error from server (NotFound): pods "relay-1" not found`, true},
		{"another object not found", `kubectl get: exit status 1: Error from server (NotFound): pods "relay-2" not found`, false},
		{"no such resource", "kubectl get: exit status 1: Error from server (NotFound): the server could not find the requested resource", false},
		{"no API server", "kubectl get: exit status 1: The connection to the server 127.0.0.1:6443 was refused", false},
		{"forbidden", `kubectl get: exit status 1: Error from server (Forbidden): pods "relay-1" is forbidden: User "u" cannot get resource "pods"`, false},
		{"not JSON", "unexpected end of JSON input", false},
	} {
		var err error
		if tc.err != "" {
			err = errors.New(tc.err)
		}
		g, got := gone(err, "relay-1")
		if g != tc.want || (got == nil) != (tc.want || err == nil) {
			t.Errorf("%s: gone = %v, %v, want %v", tc.name, g, got, tc.want)
		}
	}
}

func TestKubeletMissesPod(t *testing.T) {
	const logs = "kubectl --kubeconfig k logs -n dra-voip-system dra-voip-node-fhpwj: exit status 1: "
	for _, tc := range []struct {
		name, err string
		want      bool
	}{
		{"read", "", false},
		{"kubelet does not know the Pod", logs + "Error from server (NotFound): the server could not find the requested resource ( pods/log dra-voip-node-fhpwj)", true},
		{"no such Pod", logs + `Error from server (NotFound): pods "dra-voip-node-fhpwj" not found`, false},
		{"no API server", logs + "The connection to the server 127.0.0.1:6443 was refused", false},
	} {
		var err error
		if tc.err != "" {
			err = errors.New(tc.err)
		}
		if got := kubeletMissesPod(err); got != tc.want {
			t.Errorf("%s: kubeletMissesPod = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestTestedAbsent(t *testing.T) {
	for _, tc := range []struct {
		name, out, err string
		want           bool
	}{
		{"absent", "absent\n", "", true},
		{"present", "", "", false},
		{"no container", "", "podman exec node sh: exit status 125: Error: no container with name or ID \"node\" found", false},
		{"permission", "", "podman exec node sh: exit status 126: permission denied", false},
	} {
		var err error
		if tc.err != "" {
			err = errors.New(tc.err)
		}
		a, got := testedAbsent([]byte(tc.out), err)
		if a != tc.want || got != err {
			t.Errorf("%s: testedAbsent = %v, %v, want %v, %v", tc.name, a, got, tc.want, err)
		}
	}
}

func TestNewObservation(t *testing.T) {
	tests := []struct {
		name         string
		fails, voids []string
		want         runjson.JudgmentResult
	}{
		{name: "nothing wrong", want: "holds"},
		{name: "void", voids: []string{"no file"}, want: "void"},
		{name: "a fail wins over a void", fails: []string{"freed"}, voids: []string{"no file"}, want: "fail"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NewObservation("x", tt.fails, tt.voids); got.Result != tt.want {
				t.Errorf("NewObservation(%q, %q) = %s, want %s", tt.fails, tt.voids, got.Result, tt.want)
			}
		})
	}
}
