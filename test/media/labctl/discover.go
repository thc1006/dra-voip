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
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// SystemURI is the only libvirt URI labctl takes: the lab table and image
// directory are handled on this host.
const SystemURI = "qemu:///system"

// Env is how labctl reaches the lab host. SSH uses the keys of the build
// at hand.
type Env struct {
	Exec                       lab.Exec
	Start                      lab.Starter
	Now                        func() time.Time
	Sleep                      func(context.Context, time.Duration) error
	Lab                        lab.Lab
	StateDir, EvidenceDir, URI string
	SSH                        lab.SSH
	Log                        io.Writer
}

// virsh runs virsh on e.URI in the C locale.
func (e Env) virsh(ctx context.Context, args ...string) ([]byte, error) {
	if e.URI != SystemURI {
		return nil, fmt.Errorf("libvirt URI %q is not %s", e.URI, SystemURI)
	}
	out, _, err := e.Exec(ctx, append([]string{"env", "LC_ALL=C", "virsh", "-c", e.URI}, args...), nil)
	if err != nil {
		return nil, fmt.Errorf("virsh %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

// virshList returns the names virsh prints one per line.
func (e Env) virshList(ctx context.Context, args ...string) ([]string, error) {
	out, err := e.virsh(ctx, args...)
	if err != nil {
		return nil, err
	}
	var names []string
	for l := range strings.Lines(string(out)) {
		if l = strings.TrimSuffix(l, "\n"); l != "" {
			names = append(names, l)
		}
	}
	return names, nil
}
