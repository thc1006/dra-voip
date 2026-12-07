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
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// labOps are the steps of a run on the lab itself.
type labOps struct{ d Deps }

func (o labOps) cp() (lab.VM, error) { return o.d.Lab.HostOf("kamailio") }

func (o labOps) kubectl(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	cp, err := o.cp()
	if err != nil {
		return nil, err
	}
	out, _, err := onVM(ctx, o.d.Exec, o.d.SSH, cp.Mgmt, stdin, slices.Concat(kubectl, args)...)
	return out, err
}

// teardown keeps Kamailio's log where Analyze reads it, deletes the relay
// Pods and waits for them to go, removes the manifest and the UA
// containers, and confirms none is left.
func (o labOps) teardown(ctx context.Context, rc RunContext) error {
	var errs []error
	out, err := o.kubectl(ctx, nil, "logs", "-n", "kube-system", "kamailio-cp")
	if err == nil {
		err = os.WriteFile(filepath.Join(rc.Dir, "logs", "dravoip-g0b-kamailio.log"), out, 0o644)
	}
	errs = append(errs, err)
	_, err = o.kubectl(ctx, nil, "delete", "pods", "-n", lab.Namespace, "--all", "--wait=true", "--timeout=60s")
	errs = append(errs, err)
	if _, err = o.d.vm(ctx, "cp", "sudo", "-n", "rm", "-f", "--", KamailioManifest); err != nil {
		errs = append(errs, err)
	}
	for _, ua := range []string{"ua-1", "ua-2"} {
		v, _ := o.d.Lab.VM(ua)
		rt := RemoteRuntime(o.d.Exec, o.d.SSH, v.Mgmt)
		for _, u := range o.d.Topology.UAs {
			if vm, _ := o.d.Lab.HostOf(u.Name); vm.Name == ua {
				if err := rt.Remove(ctx, o.d.Topology.Network+"-"+u.Name); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}
	for _, left := range leftovers(ctx, o.d) {
		if !strings.Contains(left, "dravoip-mon-") {
			errs = append(errs, errors.New(left))
		}
	}
	return errors.Join(errs...)
}
