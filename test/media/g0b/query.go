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
	"fmt"
	"net/netip"
	"os"
	"path"
	"path/filepath"

	"github.com/thc1006/dra-voip/test/media/g0a"
)

// queryID names self-test 5's query of relay-1 among a run's timed steps.
const queryID = "query"

// queryRelay asks relay-1 about the call of callID, which caller places,
// with the ngquery in tools on relay-1's VM, and keeps the reply in the
// call's g0a.QueryFile (self-test 5). Sent on that VM, the query does not cross the lab bridge, where it
// would count as Kamailio's NG.
func queryRelay(ctx context.Context, d Deps, rc RunContext, tools, caller, callID string) error {
	relay := d.Topology.Relays[0]
	vm, err := d.Lab.HostOf(relay.Name)
	if err != nil {
		return err
	}
	ng := netip.AddrPortFrom(relay.IP, relay.NGPort).String()
	out, err := d.vm(ctx, vm.Name, path.Join(tools, "ngquery"), "-ng", ng, "-call-id", callID)
	if err != nil {
		return fmt.Errorf("query %s: %w", relay.Name, err)
	}
	file := filepath.Join(rc.Dir, g0a.QueryFile(caller))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(file, out, 0o644)
}
