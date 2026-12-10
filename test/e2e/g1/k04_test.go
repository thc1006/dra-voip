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
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestRejects(t *testing.T) {
	const byName = `Error from server (Forbidden): error when creating "second.json": pods "second" is forbidden: ` +
		`ValidatingAdmissionPolicy 'relay-pods.dra.voip' with binding 'relay-pods.dra.voip' denied request: ` +
		"a relay Pod gets its claim from a template, not by resourceClaimName\n"
	request := func(name, policy, message, reply string) Request {
		return Request{Name: name, Policy: policy, Message: message, Reply: reply}
	}
	second := request("resource-claim-name", "relay-pods.dra.voip", "a relay Pod gets its claim from a template", byName)
	control := Request{Name: "controller-pod", Control: true, Allowed: true, Reply: `{"kind": "Pod"}`}
	for _, tc := range []struct {
		name     string
		requests []Request
		want     runjson.JudgmentResult
	}{
		{"denied as it should be", []Request{second, control, request("admin-pod", "", "", byName)}, "holds"},
		{"nothing sent", nil, "void"},
		{"allowed", []Request{{Name: "admin-pod", Allowed: true, Reply: `{"kind": "Pod"}`}}, "fail"},
		{"denied by another policy", []Request{request("resource-claim-name", "relay-images.dra.voip", "", byName)}, "void"},
		{"denied with another message", []Request{request("second-container", "relay-pods.dra.voip", "exactly one container", byName)}, "void"},
		{"refused, not by a policy", []Request{request("admin-pod", "", "", `Error from server (NotFound): namespaces "voip-ns9" not found`)}, "void"},
		{"control denied", []Request{second, {Name: "controller-pod", Control: true, Reply: byName}}, "void"},
	} {
		if o := Rejects(tc.requests); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}
