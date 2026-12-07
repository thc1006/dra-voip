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

package plan

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// maxStderr bounds the part of virsh's stderr that an error carries.
const maxStderr = 512

// MachineUUID reads a machine's UUID from outside the machine: from virsh
// domuuid of the domain source, or from the file source, which in kind is
// the node container's /kind/product_uuid.
func MachineUUID(ctx context.Context, from, source string) (string, error) {
	var b []byte
	var err error
	switch from {
	case "virsh":
		b, err = exec.CommandContext(ctx, "virsh", "domuuid", "--domain", source).Output()
	case "file":
		b, err = os.ReadFile(source)
	default:
		return "", fmt.Errorf("machine UUID: source kind %q is neither virsh nor file", from)
	}
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		// virsh says why, such as an unknown domain or no libvirtd.
		if msg := strings.TrimSpace(string(ee.Stderr)); msg != "" {
			err = fmt.Errorf("%w: %s", err, msg[:min(len(msg), maxStderr)])
		}
	}
	if err != nil {
		return "", fmt.Errorf("machine UUID from %s %s: %w", from, source, err)
	}
	return strings.TrimSpace(string(b)), nil
}
