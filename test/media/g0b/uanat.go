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
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/labctl"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// startNAT puts ua-a's namespace behind a NAT on its VM and keeps the
// NAT's state before any datagram.
func (o labOps) startNAT(ctx context.Context, rc RunContext) error {
	n, inner, err := rc.Item.behind(o.d.Topology, "ua-a")
	if err != nil {
		return err
	}
	if err := labctl.UANatUp(ctx, o.d.env(), n, inner.IP); err != nil {
		return err
	}
	return o.saveNAT(ctx, rc, "setup")
}

// saveNAT writes the ruleset and the conntrack table of the VM that is
// the NAT to nat/ under when. A table nat.ParseConntrack does not read is
// an error, after it is written.
func (o labOps) saveNAT(ctx context.Context, rc RunContext, when string) error {
	vm, err := o.d.Lab.HostOf("ua-a")
	if err != nil {
		return err
	}
	dir := filepath.Join(rc.Dir, "nat")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var errs []error
	for _, f := range []struct {
		name string
		argv []string
	}{
		{"ruleset", []string{"nft", "list", "table", "ip", nat.Table}},
		{"conntrack", []string{"cat", "/proc/net/nf_conntrack"}},
	} {
		out, err := o.d.vm(ctx, vm.Name, append([]string{"sudo", "-n"}, f.argv...)...)
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, f.name+"-"+when+".txt"), out, 0o600)
		}
		if err == nil && f.name == "conntrack" {
			_, err = nat.ParseConntrack(string(out))
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("the NAT's %s: %w", f.name, err))
		}
	}
	return errors.Join(errs...)
}

// dropCounter finds the packets that nat.NAT's drop rule dropped.
var dropCounter = regexp.MustCompile(`udp dport \d+ counter packets (\d+) bytes \d+ drop`)

// natChecks says why the run r in dir did not run behind its item's NAT:
// no datagram of ua-a crossed it, it mapped a port as its mode does not, or
// its drop rule dropped nothing.
func natChecks(dir string, r runjson.Run) []runjson.Reason {
	it := itemOf(r)
	if !it.behindNAT() {
		return nil
	}
	why := func(format string, a ...any) runjson.Reason {
		return runjson.Reason("execution/nat: " + fmt.Sprintf(format, a...))
	}
	n, _, err := it.behind(topology.G0b(), "ua-a")
	inPCAP, _, _, _ := natFiles(dir)
	inside, _, ierr := capture.ReadUDP(inPCAP)
	bridge, _, _, _ := captureFiles(dir, lab.MediaBridge)
	outside, _, oerr := capture.ReadUDP(bridge)
	if err := errors.Join(err, ierr, oerr); err != nil {
		return []runjson.Reason{why("%v", err)}
	}
	flows := n.Align(inside, outside)
	if len(flows) == 0 {
		return []runjson.Reason{why("no datagram of ua-a crossed the NAT")}
	}
	var out []runjson.Reason
	if n.DropReturn.IsValid() {
		rules, err := os.ReadFile(filepath.Join(dir, "nat", "ruleset-call.txt"))
		m := dropCounter.FindSubmatch(rules)
		switch {
		case err != nil:
			out = append(out, why("%s", g0a.MaskText(dir, err.Error())))
		case m == nil:
			out = append(out, why("nat/ruleset-call.txt has no drop rule"))
		case string(m[1]) == "0":
			out = append(out, why("the NAT dropped no RTP to ua-a"))
		}
	}
	for _, f := range flows {
		if err := n.Check(f.Inner, f.Outer); err != nil {
			out = append(out, why("%v", err))
		}
	}
	return out
}
