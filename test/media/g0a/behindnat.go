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

package g0a

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// natWait bounds the wait for a flow in the NAT's conntrack table.
const natWait = 10 * time.Second

// RunNAT runs call c as RunM01 does, with the caller behind a NAT of mode
// m in a router container. The run fails when the NAT maps the caller's
// SIP or RTP as m does not. nat/ in dir has the NAT's ruleset and its
// conntrack table after the setup and after the call.
func RunNAT(ctx context.Context, rt *containers.Runtime, td Tcpdump, dir, runID string, c Call, m nat.Mode) (Session, error) {
	return runNAT(ctx, defaultDeps(rt, td), dir, runID, c, m)
}

func runNAT(ctx context.Context, d deps, dir, runID string, c Call, m nat.Mode) (Session, error) {
	t := topology.G0a()
	calleeArgs, err := CalleeArgs(t, c)
	if err != nil {
		return Session{}, err
	}
	n, inner, err := nat.Behind(t, c.Caller, m)
	if err != nil {
		return Session{}, err
	}
	rules, _ := n.Ruleset() // Behind checked the mode
	behind := t
	behind.UAs = slices.Clone(t.UAs)
	behind.UAs[slices.IndexFunc(t.UAs, func(u topology.UA) bool { return u.Name == c.Caller })] = inner
	callerArgs, _ := CallerArgs(behind, c) // same checks as CalleeArgs
	d.nat, d.natUA, d.nft, d.extra, d.rules = &n, inner, true, 1, []string{rules}
	return runWith(ctx, d, t, dir, runID, c, func(ctx context.Context, r *runner) error {
		return r.call(ctx, c, callerArgs, calleeArgs, nil)
	})
}

// natNetwork is the caller's private network.
func natNetwork(t topology.Topology) string { return t.Network + "-nat" }

// natSpec is the NAT router, on t's network at n's outside address; the
// caller's private network is connected once it runs.
func natSpec(t topology.Topology, dir string, labels map[string]string, n nat.NAT) containers.Spec {
	return containers.Spec{Name: containerName(t, "nat"), Image: NftHelperImage, Labels: labels,
		Network: t.Network, IP: n.Outside, CapAdd: []string{"NET_ADMIN"}, Sysctls: nat.Sysctls,
		Mounts: []containers.Mount{{Host: filepath.Join(dir, "nat"), Container: "/nat", ReadOnly: true}},
		Args:   []string{"sh", "-c", "trap exit TERM; sleep infinity & wait"}}
}

// startNAT creates the caller's private network, routed to t's through
// the router, starts the router and a capture of that network, and loads
// the router's ruleset.
func (r *runner) startNAT(ctx context.Context) error {
	n, t := *r.d.nat, r.t
	rules, _ := n.Ruleset() // Behind checked the mode
	err := os.MkdirAll(filepath.Join(r.dir, "nat"), 0o755)
	if err == nil {
		err = os.WriteFile(filepath.Join(r.dir, "nat", "ruleset.nft"), []byte(rules), 0o644)
	}
	if err := r.step("write nat/ruleset.nft", err); err != nil {
		return err
	}
	inner := natNetwork(t)
	r.networks = append(r.networks, inner)
	route := containers.Route{Dst: t.Subnet, Via: n.Router}
	if err := r.step("create network "+inner, r.rt.NetworkCreate(ctx, inner, n.Inside, r.labels, route)); err != nil {
		return err
	}
	s := natSpec(t, r.dir, r.labels, n)
	if err := r.start(ctx, s, nil); err != nil {
		return err
	}
	if err := r.step("connect "+s.Name+" to "+inner, r.rt.NetworkConnect(ctx, inner, s.Name, n.Router)); err != nil {
		return err
	}
	// The bridge exists once the router has joined.
	bridge, err := r.rt.NetworkInterface(ctx, inner)
	if err := r.step("find bridge "+bridge, err); err != nil {
		return err
	}
	c, err := r.d.td.StartFiles(ctx, bridge, filepath.Join(r.dir, "capture/nat-inside.pcap"), filepath.Join(r.dir, "capture/nat-inside.stderr"))
	if c != nil {
		r.natCapture = c
	}
	if err := r.step("start the capture inside the NAT", err); err != nil {
		return err
	}
	_, err = r.rt.ExecOutput(ctx, s.Name, "nft", "-f", "/nat/ruleset.nft")
	if err := r.step("load nat/ruleset.nft", err); err != nil {
		return err
	}
	_, err = r.saveNAT(ctx, "setup")
	return r.step("record the NAT after the setup", err)
}

// saveNAT writes the router's ruleset and conntrack table to nat/ under
// when, and returns the table's flows.
func (r *runner) saveNAT(ctx context.Context, when string) ([]nat.Mapping, error) {
	name := containerName(r.t, "nat")
	rules, err := r.rt.ExecOutput(ctx, name, "nft", "list", "ruleset")
	ct, cerr := r.rt.ExecOutput(ctx, name, "cat", "/proc/net/nf_conntrack")
	if err = errors.Join(err, cerr); err != nil {
		return nil, err
	}
	err = errors.Join(os.WriteFile(filepath.Join(r.dir, "nat", "ruleset-"+when+".txt"), rules, 0o644),
		os.WriteFile(filepath.Join(r.dir, "nat", "conntrack-"+when+".txt"), ct, 0o644))
	if err != nil {
		return nil, err
	}
	return nat.ParseConntrack(string(ct))
}

// natMapping waits up to natWait for the NAT to map the caller's port
// from to a remote that match accepts, checks the mapping against the
// mode and returns the address the remote sees.
func (r *runner) natMapping(ctx context.Context, from uint16, match func(netip.AddrPort) bool, when string) (netip.AddrPort, error) {
	inner := netip.AddrPortFrom(r.d.natUA.IP, from)
	deadline := r.d.now().Add(natWait)
	for {
		ms, err := r.saveNAT(ctx, when)
		if err != nil {
			return netip.AddrPort{}, err
		}
		if i := slices.IndexFunc(ms, func(m nat.Mapping) bool { return m.Inner == inner && match(m.Remote) }); i >= 0 {
			r.logf("NAT maps %v to %v for %v", inner, ms[i].Outer, ms[i].Remote)
			return ms[i].Outer, r.d.nat.Check(inner, ms[i].Outer)
		}
		if r.d.now().After(deadline) {
			return netip.AddrPort{}, fmt.Errorf("no flow from %v in the NAT's conntrack table after %v", inner, natWait)
		}
		r.d.sleep(200 * time.Millisecond)
	}
}
