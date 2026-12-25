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
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// UANatUp puts ua-a behind a NAT that keeps its port, on its lab VM. It
// first removes one that is there; if it fails, it removes its own.
func UANatUp(ctx context.Context, e Env) error {
	n, ua, err := nat.Behind(topology.G0b(), "ua-a", nat.Preserve)
	if err != nil {
		return err
	}
	cmds, err := lab.UANatUp(n, ua.IP)
	if err != nil {
		return err
	}
	vm, err := e.Lab.HostOf("ua-a")
	if err != nil {
		return err
	}
	if err := UANatDown(ctx, e); err != nil {
		return err
	}
	for _, c := range cmds {
		if _, err := e.rootOnVM(ctx, vm, c); err != nil {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer cancel()
			return errors.Join(err, UANatDown(ctx, e))
		}
	}
	return nil
}

func (e Env) rootOnVM(ctx context.Context, vm lab.VM, argv []string) ([]byte, error) {
	return e.onVM(ctx, vm, slices.Concat([]string{"sudo", "-n"}, argv)...)
}

// uaNatLists print what is on the VM of the kind each command of
// lab.UANatDown removes, and the name to look for.
var uaNatLists = []struct {
	argv []string
	name string
}{
	{[]string{"ip", "-o", "link", "show", "type", "veth"}, lab.UANatVeth + "@"},
	{[]string{"ip", "netns", "list"}, lab.UANatNetns},
	{[]string{"nft", "list", "tables", "ip"}, "table ip " + nat.Table},
}

// UANatDown removes the NAT of UANatUp, what of it is there. The sysctls
// stay as UANatUp set them.
func UANatDown(ctx context.Context, e Env) error {
	vm, err := e.Lab.HostOf("ua-a")
	if err != nil {
		return err
	}
	for i, l := range uaNatLists {
		there := func() (bool, error) {
			out, err := e.rootOnVM(ctx, vm, l.argv)
			return strings.Contains(string(out), l.name), err
		}
		found, err := there()
		if err == nil && !found {
			continue
		}
		if err == nil {
			_, err = e.rootOnVM(ctx, vm, lab.UANatDown()[i])
		}
		if err == nil {
			found, err = there()
		}
		if err != nil {
			return err
		}
		if found {
			return fmt.Errorf("%s: %s is still there", vm.Name, l.name)
		}
	}
	return nil
}
