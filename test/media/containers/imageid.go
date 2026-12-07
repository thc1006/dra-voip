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

package containers

import (
	"fmt"
	"regexp"
	"strings"
)

var imageHex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// NormalizeImageID returns an image ID as podman (bare) or docker
// (sha256:) prints it, in the docker form.
func NormalizeImageID(id string) (string, error) {
	if !imageHex.MatchString(strings.TrimPrefix(id, "sha256:")) {
		return "", fmt.Errorf("%q is not an image ID", id)
	}
	return "sha256:" + strings.TrimPrefix(id, "sha256:"), nil
}
