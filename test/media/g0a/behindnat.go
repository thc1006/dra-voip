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
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// natWait bounds the wait for the NAT's first datagram of a flow; a
// variable for tests.
var natWait = 10 * time.Second

// NATModes are the NAT modes of the NAT items by case; each item's
// variant is its mode.
var NATModes = map[string]nat.Mode{"N01": nat.Preserve, "N02": nat.Rewrite}

// RunNAT runs call c as RunM01 does, with the caller behind a NAT of mode
// m in a router container. The run fails when the NAT maps the caller's
// SIP or RTP as m does not. With dropReturn the NAT drops the RTP it
// forwards to the caller. nat/ in dir has the NAT's ruleset and its
// conntrack table after the setup, the caller's first SIP and the call.
// With ctevents, the host path of the static ctevents, the router's log
// has its conntrack events from before the ruleset loads.
func RunNAT(ctx context.Context, rt *containers.Runtime, td Tcpdump, dir, runID string, c Call, m nat.Mode, dropReturn bool, ctevents string) (Session, error) {
	d := defaultDeps(rt, td)
	d.ctevents = ctevents
	return runNAT(ctx, d, dir, runID, c, m, dropReturn)
}

func runNAT(ctx context.Context, d deps, dir, runID string, c Call, m nat.Mode, dropReturn bool) (Session, error) {
	t := topology.G0a()
	calleeArgs, err := CalleeArgs(t, c)
	if err != nil {
		return Session{}, err
	}
	n, inner, err := nat.Behind(t, c.Caller, m)
	if err != nil {
		return Session{}, err
	}
	if dropReturn {
		n.DropReturn = netip.AddrPortFrom(inner.IP, inner.RTPPort)
	}
	rules, _ := n.Ruleset()                          // Behind checked the mode
	callerArgs, _ := CallerArgs(WithUA(t, inner), c) // same checks as CalleeArgs
	d.nat, d.natUA, d.nft, d.extra, d.rules = &n, inner, true, 1, []string{rules}
	return runWith(ctx, d, t, dir, runID, c, func(ctx context.Context, r *runner) error {
		return r.call(ctx, c, callerArgs, calleeArgs, nil)
	})
}

// NATTopology returns t with UA caller behind a NAT of mode m, at its
// inside address, and that NAT.
func NATTopology(t topology.Topology, caller string, m nat.Mode) (topology.Topology, nat.NAT, error) {
	n, inner, err := nat.Behind(t, caller, m)
	if err != nil {
		return t, n, err
	}
	return WithUA(t, inner), n, nil
}

// WithUA returns t with its UA of ua's name replaced by ua.
func WithUA(t topology.Topology, ua topology.UA) topology.Topology {
	t.UAs = slices.Clone(t.UAs)
	t.UAs[slices.IndexFunc(t.UAs, func(u topology.UA) bool { return u.Name == ua.Name })] = ua
	return t
}

// NATCall is what the bridge capture of a run shows of its calls: UDPs
// and Topology with the caller at its address inside the NAT, if the run
// also captured inside one, whose flows are Flows, and as they are if not.
type NATCall struct {
	UDPs     []capture.UDP
	Topology topology.Topology
	Inner    topology.UA
	Flows    []nat.Flow
}

// ReadNATCall reads NATCall of the run in dir, of a call on t from caller.
// A flow the capture inside lacks, as any if it cannot be read, counts as
// one that kept its port.
func ReadNATCall(dir string, t topology.Topology, caller string) (NATCall, error) {
	udps, _, err := capture.ReadUDP(filepath.Join(dir, "capture/bridge.pcap"))
	if err != nil {
		return NATCall{}, err
	}
	inside, _, err := capture.ReadUDP(filepath.Join(dir, natInsidePcap))
	if errors.Is(err, fs.ErrNotExist) {
		return NATCall{UDPs: udps, Topology: t}, nil
	}
	n, inner, err := nat.Behind(t, caller, nat.Preserve) // the mode changes no address
	if err != nil {
		return NATCall{}, err
	}
	flows := n.Align(inside, udps)
	all := slices.Concat(flows, n.Unpaired(inner.IP, udps, flows))
	return NATCall{UDPs: nat.Unmap(udps, all), Topology: WithUA(t, inner), Inner: inner, Flows: flows}, nil
}

// AnalyzeNAT is Analyze of a run of RunNAT in mode m. Its checks read
// the bridge's capture through nat.Unmap, as the caller sent and got it
// at its inside address, which its SDP names. Checks of the NAT's own
// want capture/nat-inside.pcap read, each flow that nat.Align pairs
// with it mapped as m does, and the caller's return RTP there as
// CheckRTP wants a leg.
func AnalyzeNAT(dir string, t topology.Topology, c Call, m nat.Mode) []Check {
	udps, st, readErr := capture.ReadUDP(filepath.Join(dir, "capture/bridge.pcap"))
	inside, ist, insideErr := capture.ReadUDP(filepath.Join(dir, natInsidePcap))
	read := Check{Name: "nat inside capture read", Err: insideErr, Detail: fmt.Sprintf("%d UDP datagrams in %d frames", ist.UDP, ist.Frames)}
	mapping := Check{Name: "nat mapping"}
	n, inner, err := nat.Behind(t, c.Caller, m)
	if err != nil {
		mapping.Err = err
		return append(Analyze(dir, t, c), read, mapping)
	}
	flows := n.Align(inside, udps)
	var seen []string
	for _, f := range flows {
		mapping.Err = errors.Join(mapping.Err, n.Check(f.Inner, f.Outer))
		seen = append(seen, fmt.Sprintf("%v to %v as %v: %d out, %d in, %d not forwarded", f.Inner, f.Remote, f.Outer, f.Out, f.In, f.Dropped))
	}
	mapping.Detail = strings.Join(seen, "; ")
	if len(flows) == 0 {
		mapping.Err = errors.New("no datagram crossed the NAT")
	}
	behind, unmapped := WithUA(t, inner), nat.Unmap(udps, flows)
	checks := append(captureChecks(dir, st, readErr), callChecks(dir, behind, c, unmapped, st, readErr)...)
	// Unmap leaves the outside address on datagrams of no flow, which
	// CheckRTP, at the inside address, does not see.
	if callee, err := t.UA(c.Callee); err == nil {
		i := slices.IndexFunc(checks, func(ch Check) bool { return ch.Name == "rtp no direct path" })
		direct := 0
		for _, u := range unmapped {
			if s, d := u.Src.Addr(), u.Dst.Addr(); s == n.Outside && d == callee.IP || s == callee.IP && d == n.Outside {
				direct++
			}
		}
		if direct > 0 {
			checks[i].Err = errors.Join(checks[i].Err, fmt.Errorf("%d datagrams between %s and %s", direct, n.Outside, callee.IP))
		}
	}
	checks = append(checks, toneStartCheck(dir, t, c))
	return append(checks, read, mapping, returnCheck(behind, c, unmapped, inside))
}

// toneStartCheck checks the first 3 s of caller c's recording for the
// callee's tone.
func toneStartCheck(dir string, t topology.Topology, c Call) Check {
	_, callee, err := c.check(t)
	var s []int16
	if err == nil {
		_, s, err = wav.Read(filepath.Join(dir, c.Caller, "out/rec.wav"))
	}
	if err == nil {
		err = CheckToneStart(s, tone.Frequencies[callee.Tone], ToneAmplitude)
	}
	return Check{Name: c.Caller + " tone start", Err: err}
}

// returnCheck checks the RTP that reached caller c inside the NAT, from
// the relay address its SDP answer names, as legCheck does; the detail
// says how long after the caller's first RTP the first came back.
func returnCheck(t topology.Topology, c Call, udps, inside []capture.UDP) Check {
	legs, _ := CheckSIP(udps, t, c)
	relay, _ := t.Relay(t.Sets[c.Caller])
	groups, _ := rtp.Group("nat-inside", inside)
	ch := legCheck("nat rtp "+relay.Name+" to "+c.Caller, groups, inside, relay, legs.RelayForCaller, legs.Caller, legs.RelayForCaller)
	first := func(src, dst netip.AddrPort) int {
		return slices.IndexFunc(inside, func(u capture.UDP) bool { return u.Src == src && u.Dst == dst })
	}
	out, back := first(legs.Caller, legs.RelayForCaller), first(legs.RelayForCaller, legs.Caller)
	if ch.Err == nil && out >= 0 {
		ch.Detail += fmt.Sprintf("; first back %v after the first out", inside[back].At.Sub(inside[out].At))
	}
	return ch
}

// The files of the capture inside the NAT, as those of the bridge's, and
// NATInsideID, its ID in run.json.
const (
	NATInsideID                                   = "nat-inside"
	natInsidePcap, natInsideStderr, natInsideExit = "capture/nat-inside.pcap", "capture/nat-inside.stderr", "capture/nat-inside.exit"
	natPromiscFile                                = "capture/nat-inside-promisc.txt"
)

var natLinkStatsFiles = [2]string{"capture/nat-inside-link-stats-before.json", "capture/nat-inside-link-stats-after.json"}

// stopNATCapture stops the capture inside the NAT as down stops the
// bridge's, and records how it ended.
func (s *session) stopNATCapture(ctx context.Context) error {
	var errs []error
	if s.natPromisc != nil {
		errs = append(errs, s.natPromisc(ctx))
	}
	at := s.now()
	res, err := s.natCapture.Stop()
	c := &s.rec.Setup.NATCapture
	c.End, c.Stop = s.now(), res
	if res.Signaled {
		c.SignalAt = at
	}
	errs = append(errs, err)
	if res.Stderr != "" {
		errs = append(errs, os.WriteFile(filepath.Join(s.dir, natInsideStderr), []byte(s.masked(res.Stderr)), 0o644),
			os.WriteFile(filepath.Join(s.dir, natInsideExit), []byte(strconv.Itoa(res.ExitCode)+"\n"), 0o644))
	}
	return errors.Join(append(errs, s.recordLinkStats(ctx, s.rec.Setup.NATBridge, natLinkStatsFiles[1]))...)
}

// natNetwork is the caller's private network.
func natNetwork(t topology.Topology) string { return t.Network + "-nat" }

// natSpec is the NAT router, on t's network at n's outside address; the
// caller's private network is connected once it runs. With ctevents it
// also runs that tool, whose output is the router's log.
func natSpec(t topology.Topology, dir string, labels map[string]string, n nat.NAT, ctevents string) containers.Spec {
	s := containers.Spec{Name: containerName(t, "nat"), Image: NftHelperImage, Labels: labels,
		Network: t.Network, IP: n.Outside, CapAdd: []string{"NET_ADMIN"}, Sysctls: nat.Sysctls,
		Mounts: []containers.Mount{{Host: filepath.Join(dir, "nat"), Container: "/nat", ReadOnly: true}},
		Args:   []string{"sh", "-c", "trap exit TERM; sleep infinity & wait"}}
	if ctevents != "" {
		s.Mounts = append(s.Mounts, containers.Mount{Host: ctevents, Container: "/ctevents", ReadOnly: true})
		s.Args[2] = "trap exit TERM; /ctevents & sleep infinity & wait"
	}
	return s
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
	s := natSpec(t, r.dir, r.labels, n, r.d.ctevents)
	if err := r.start(ctx, s, nil); err != nil {
		return err
	}
	if r.d.ctevents != "" {
		if err := r.step(s.Name+" ctevents listening", WaitLog(ctx, r.rt, s.Name, "listening", r.d.logWait)); err != nil {
			return err
		}
	}
	if err := r.step("connect "+s.Name+" to "+inner, r.rt.NetworkConnect(ctx, inner, s.Name, n.Router)); err != nil {
		return err
	}
	// The bridge exists once the router has joined.
	bridge, err := r.rt.NetworkInterface(ctx, inner)
	if err := r.step("find bridge "+bridge, err); err != nil {
		return err
	}
	cr := &r.rec.Setup.NATCapture
	r.rec.Setup.NATBridge, cr.Tcpdump, cr.Libpcap = bridge, r.rec.Setup.Capture.Tcpdump, r.rec.Setup.Capture.Libpcap
	c, err := r.d.td.StartFiles(ctx, bridge, filepath.Join(r.dir, natInsidePcap), filepath.Join(r.dir, natInsideStderr))
	if c != nil {
		r.natCapture, cr.Start, cr.Argv = c, r.d.now(), c.cmd.Args
	}
	if err := r.step("start the capture inside the NAT", err); err != nil {
		return err
	}
	r.natPromisc = r.samplePromisc(ctx, bridge, natPromiscFile, promiscEvery)
	if err := r.step("record "+natLinkStatsFiles[0], r.recordLinkStats(ctx, bridge, natLinkStatsFiles[0])); err != nil {
		return err
	}
	_, err = r.rt.ExecOutput(ctx, s.Name, "nft", "-f", "/nat/ruleset.nft")
	if err := r.step("load nat/ruleset.nft", err); err != nil {
		return err
	}
	return r.step("record the NAT after the setup", r.saveNAT(ctx, "setup"))
}

// saveNAT writes the router's ruleset and conntrack table to nat/ under
// when, and logs the table's flows. Kernels built without
// CONFIG_NF_CONNTRACK_PROCFS have no table file, which is no error.
func (r *runner) saveNAT(ctx context.Context, when string) error {
	name := containerName(r.t, "nat")
	rules, err := r.rt.ExecOutput(ctx, name, "nft", "list", "ruleset")
	if err != nil {
		return err
	}
	ct, cerr := r.rt.ExecOutput(ctx, name, "cat", "/proc/net/nf_conntrack")
	if cerr != nil {
		ct = []byte("not read: " + cerr.Error() + "\n")
	}
	err = errors.Join(os.WriteFile(filepath.Join(r.dir, "nat", "ruleset-"+when+".txt"), rules, 0o644),
		os.WriteFile(filepath.Join(r.dir, "nat", "conntrack-"+when+".txt"), ct, 0o644))
	if err != nil || cerr != nil {
		return err
	}
	ms, err := nat.ParseConntrack(string(ct))
	for _, m := range ms {
		r.logf("NAT conntrack %s: %v to %v as %v, %d s left", when, m.Inner, m.Remote, m.Outer, m.Timeout)
	}
	return err
}

// WaitMapped follows pcap, a capture beyond n that ends when ended closes,
// for up to natWait, to a datagram from n that match accepts, and returns
// its source.
func WaitMapped(ctx context.Context, pcap string, n nat.NAT, ended <-chan struct{}, match func(capture.UDP) bool) (netip.AddrPort, error) {
	var at netip.AddrPort
	err := follow(ctx, pcap, ended, natWait, func(udps []capture.UDP) bool {
		i := slices.IndexFunc(udps, func(u capture.UDP) bool { return u.Src.Addr() == n.Outside && match(u) })
		if i >= 0 {
			at = udps[i].Src
		}
		return i >= 0
	})
	if err != nil {
		return at, fmt.Errorf("no datagram from the NAT in the capture: %w", err)
	}
	return at, nil
}

// natMapping waits for a datagram from the NAT on t's network that match
// accepts, records the NAT under when, and checks that the NAT mapped the caller's port from to that
// datagram's source as the mode does. It returns that source.
func (r *runner) natMapping(ctx context.Context, from uint16, match func(capture.UDP) bool, when string) (netip.AddrPort, error) {
	at, err := WaitMapped(ctx, filepath.Join(r.dir, "capture/bridge.pcap"), *r.d.nat, r.captureEnded, match)
	if err != nil {
		return at, err
	}
	inner := netip.AddrPortFrom(r.d.natUA.IP, from)
	r.logf("NAT maps %v to %v", inner, at)
	return at, errors.Join(r.saveNAT(ctx, when), r.d.nat.Check(inner, at))
}
