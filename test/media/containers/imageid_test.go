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
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/containers"
)

func TestNormalizeImageID(t *testing.T) {
	hex := strings.Repeat("0123456789abcdef", 4)
	for _, tc := range []struct{ in, want string }{
		{hex, "sha256:" + hex},             // podman
		{"sha256:" + hex, "sha256:" + hex}, // docker
		{hex[1:], ""},
		{"sha256:" + hex[1:], ""},
		{strings.ToUpper(hex), ""},
		{hex + "0", ""},
		{"sha512:" + hex, ""},
		{"", ""},
	} {
		got, err := containers.NormalizeImageID(tc.in)
		if got != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("NormalizeImageID(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}
