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
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// EvidenceInput is what Evidence reads: the run directory Dir of call c on
// Topology, the Session of its run and the Runtime it ran on. CaseID and
// Variant name what the run was of, such as M01. Injections are its
// injected faults; Tools, the SHA-256 of the tools it mounted, by name.
// RelaysOutside are the containers of Topology's relays that run outside
// the run, named as in Topology, and RelayImages the images of those it
// did not build, each with its pinned Ref. Purpose is smoke if empty; a calibration
// or baseline run also has its Seed, the Judgments of its analysis.File,
// the FirstRTPOffsets of its directions, and either
// its Calibration or its Outcome and the OracleSHA256 it was judged by.
type EvidenceInput struct {
	Dir             string
	CaseID, Variant string
	Topology        topology.Topology
	Call            Call
	Session         Session
	Runtime         *containers.Runtime
	Injections      []runjson.Injection
	Tools           map[string]string
	RelaysOutside   []Container
	RelayImages     []Image
	Purpose         runjson.Purpose
	Seed            *runjson.Seed
	Judgments       []judge.Judgment
	FirstRTPOffsets map[runjson.DirectionKey]time.Duration
	Calibration     *runjson.Calibration
	Outcome         *runjson.Outcome
	OracleSHA256    runjson.SHA256
	// NAT, if set, is the NAT Call's caller is behind, at its address in
	// Topology.
	NAT *nat.NAT
}

// Evidence returns the run.json record of a G0a run, all but the checks
// of a smoke run, which SmokeChecks gives.
func Evidence(in EvidenceInput) (runjson.Run, error) {
	r := runjson.Run{SchemaVersion: runjson.SchemaVersion, CaseID: in.CaseID, Variant: runjson.Variant(in.Variant), Attempt: 1,
		Purpose: cmp.Or(in.Purpose, "smoke"), Environment: "g0a-podman", Start: in.Session.Start, End: in.Session.End,
		Seed: in.Seed, Calibration: in.Calibration, Outcome: in.Outcome, OracleSHA256: in.OracleSHA256}
	if in.Runtime != nil && in.Runtime.Name == "docker" {
		r.Environment = "g0a-docker"
	}
	id, err := os.ReadFile(filepath.Join(in.Dir, RunIDFile))
	if err != nil {
		return r, err
	}
	r.RunID = runjson.RunID(strings.TrimSpace(string(id)))
	calls := []Call{in.Call}
	if b := in.Session.Beside; b != nil {
		calls = append(calls, *b)
	}
	files, err := evidenceFiles(in.Dir, calls...)
	if err != nil {
		return r, err
	}
	r.Files = files
	have := map[runjson.ID]bool{}
	for _, f := range files {
		have[f.ID] = true
	}
	ref := func(id string) runjson.ID {
		if have[runjson.ID(id)] {
			return runjson.ID(id)
		}
		return ""
	}
	prefix := in.Topology.Network + "-"
	for _, c := range in.Session.Call.UAs {
		name := strings.TrimPrefix(c.Name, prefix)
		ua := runjson.UA{Name: runjson.Name(name), Host: runjson.Name(hostRole()), Image: runjson.ImageID(c.Image),
			Argv: append([]string{"pjsua"}, c.Argv...), WAV: ref(name + "-wav"), Log: ref(name + "-log"),
			Stdout: ref(name + "-stdout"), WAVPoll: ref(name + "-wav-poll")}
		// A UA whose container was killed has no outputs; the capture
		// still measured its call.
		r.UAs = append(r.UAs, ua)
	}
	for _, c := range slices.Concat(in.Session.Setup.Containers, in.RelaysOutside) {
		name := strings.TrimPrefix(c.Name, prefix)
		if slices.ContainsFunc(in.Topology.Relays, func(r topology.Relay) bool { return r.Name == name }) {
			r.Relays = append(r.Relays, runjson.Process{Name: runjson.Name(name), Host: runjson.Name(hostRole()),
				Image: runjson.ImageID(c.Image), Argv: runjson.Texts(c.Argv)})
		}
	}
	s := in.Session.Setup
	c, err := captureRecord(in, s.Capture, bridgeFiles(in.Dir), s.Bridge, promiscFile, LinkStatsFiles, "bridge-link-stats-before")
	if err != nil {
		return r, err
	}
	if c != nil {
		r.Captures = []runjson.Capture{*c}
	}
	if in.NAT != nil {
		c, err := captureRecord(in, s.NATCapture, natFiles(in.Dir), s.NATBridge, natPromiscFile, natLinkStatsFiles, "nat-inside-link-stats-before")
		if err != nil {
			return r, err
		}
		if c != nil {
			r.Captures = append(r.Captures, *c)
		}
	}
	// A run without the capture has none of it.
	_ = RecordBridgeCalls(&r, in.Dir, in.Topology, calls, in.Session.Call.Markers, in.NAT)
	r.G0aBridgeNetfilter = bridgeNetfilter(in.Dir, r.Environment == "g0a-docker")
	if r.Kamailio, err = kamailioRecord(in, files); err != nil {
		return r, err
	}
	r.NotStarted = in.Session.NotStarted
	r.Build.Images = BuildImages(in.Dir, slices.Concat(in.Session.Setup.Images, in.RelayImages), ref)
	if r.Build.Pjsua, err = PjsuaBuild(filepath.Join(in.Dir, "images/pjsua")); err != nil {
		return r, err
	}
	if r.Build.Tools, r.Build.Kernels, err = buildHost(in); err != nil {
		return r, err
	}
	r.Build.Tools.Nftclock = runjson.SHA256(in.Tools["nftclock"])
	r.Injections = in.Injections
	for _, inj := range in.Injections {
		if inj.Kind != "pre-block" {
			r.Events.FaultInjections++
		}
	}
	for _, j := range in.Judgments {
		r.Judgments = append(r.Judgments, Judgment(j))
	}
	for i, d := range r.Directions {
		if off, ok := in.FirstRTPOffsets[runjson.DirectionKey{CallID: d.CallID, From: d.From, To: d.To}]; ok {
			r.Directions[i].FirstRTPOffsetMs = new(float64(off) / float64(time.Millisecond))
		}
	}
	r.Commits, err = Commits()
	return r, err
}

// RecordBridgeCalls records in r what the bridge capture of the run in
// dir shows of calls on t: each call's Call-ID, the ports its relay gave
// its UAs, the RTP loss of each direction, the NG requests, and the health
// of r's one capture, if it has one, by the first call's control traffic
// or the markers around it. Unless the capture is whole, the loss is
// marked as of an incomplete capture. Only smoke runs may lack the loss;
// the rtp link type check tells why. With n, the NAT the caller of t is
// behind, the bridge is read through nat.Unmap of the flows nat.Align
// pairs with the capture inside the NAT, r's second capture, whose
// health the caller's RTP to the relay tells.
func RecordBridgeCalls(r *runjson.Run, dir string, t topology.Topology, calls []Call, markers []runjson.Marker, n *nat.NAT) error {
	udps, st, err := capture.ReadUDP(filepath.Join(dir, "capture/bridge.pcap"))
	if err != nil {
		return err
	}
	var inside []capture.UDP
	if n != nil {
		if inside, _, err = capture.ReadUDP(filepath.Join(dir, natInsidePcap)); err != nil {
			return err
		}
		udps = nat.Unmap(udps, n.Align(inside, udps))
	}
	// Only a capture measured whole: a request it lacks would go uncounted.
	if m, err := MeasureNGSizes(dir, t); err == nil {
		r.Events.NGCommands = m.NGCommands
		for _, q := range m.NGRequests {
			r.NGRequests = append(r.NGRequests, runjson.NGRequest{At: utc(q.At), Relay: q.Relay, Command: q.Command, Bytes: q.Bytes})
		}
	}
	var legs Legs // the first call's
	for i, c := range calls {
		callID, l, ok := SIPCall(udps, t, c)
		if i == 0 {
			legs = l
		}
		if callID != "" {
			r.Resolved.CallIDs, r.Events.Calls = append(r.Resolved.CallIDs, callID), r.Events.Calls+1
			r.Resolved.RelayPorts = append(r.Resolved.RelayPorts, relayPorts(t, c, callID, l)...)
		}
		if ok {
			d, _ := directionLoss(udps, st, l, callID, c)
			r.Directions = append(r.Directions, d...)
		}
	}
	// Behind a NAT the captures go by their IDs: either may lack a record.
	bridge, in := -1, -1
	switch {
	case n != nil:
		bridge = slices.IndexFunc(r.Captures, func(c runjson.Capture) bool { return c.ID == "bridge" })
		in = slices.IndexFunc(r.Captures, func(c runjson.Capture) bool { return c.ID == NATInsideID })
	case len(r.Captures) == 1:
		bridge = 0
	}
	if bridge < 0 {
		return nil
	}
	// The bridge carries what the receiving UA, the callee, sends, unless
	// T8 stops the callee's pjsua: then the caller's goes on as usual.
	control := calls[0].Callee
	if r.CaseID == "T8" {
		control = calls[0].Caller
	}
	h, whole := captureHealth(r.Captures[bridge], udps, t, calls[0], legs, markers, control, r.Start, time.Time{})
	r.CaptureHealth = []runjson.CaptureHealth{h}
	if !whole {
		// The counts stand, but say which capture was not whole.
		AddIncomplete(r, h.Capture)
	}
	if in >= 0 {
		_, connect, _, _ := CallTimes(udps, t, calls[0])
		h, whole := captureHealth(r.Captures[in], inside, t, calls[0], legs, nil, calls[0].Caller, r.Start, connect)
		r.CaptureHealth = append(r.CaptureHealth, h)
		if !whole {
			AddIncomplete(r, h.Capture)
		}
	}
	return nil
}

// AddIncomplete lists capture id as not whole in each loss count of r.
func AddIncomplete(r *runjson.Run, id runjson.ID) {
	for i := range r.Directions {
		l := &r.Directions[i].Loss
		for _, x := range []*runjson.LossResult{&l.SenderToRelay, &l.RelayToReceiver, &l.EndToEnd} {
			x.CaptureIncomplete = append(x.CaptureIncomplete, id)
		}
	}
}

// relayPorts are the RTP ports the relay of call callID, c, gave each UA in
// the SDP, as far as legs has them.
func relayPorts(t topology.Topology, c Call, callID string, legs Legs) []runjson.RelayPort {
	relay, err := t.Relay(t.Sets[c.Caller])
	if err != nil {
		return nil
	}
	var out []runjson.RelayPort
	for _, p := range []struct {
		ua   string
		port netip.AddrPort
	}{{c.Caller, legs.RelayForCaller}, {c.Callee, legs.RelayForCallee}} {
		if p.port.IsValid() {
			out = append(out, runjson.RelayPort{Relay: relay.Name, CallID: callID, UA: p.ua, Component: "rtp", Port: int(p.port.Port())})
		}
	}
	return out
}

// kamailioRecord returns the record of the run's Kamailio, or nil if the
// run did not read all its settings back.
func kamailioRecord(in EvidenceInput, files []runjson.File) (*runjson.Kamailio, error) {
	s := in.Session.Setup
	if len(s.CfgReads) != 2*len(kamailioCfg) {
		return nil, nil
	}
	k := &runjson.Kamailio{CfgReads: s.CfgReads}
	for _, c := range s.Containers {
		if c.Name == containerName(in.Topology, "kamailio") {
			k.Image = runjson.ImageID(c.Image)
		}
	}
	for _, f := range files {
		switch f.ID {
		case "kamailio-cfg":
			k.CfgSHA256 = f.SHA256
		case "kamailio-sets":
			k.SetsSHA256 = f.SHA256
		}
	}
	if k.Image == "" || k.CfgSHA256 == "" || k.SetsSHA256 == "" {
		return nil, nil
	}
	// A value from the config holds only with the evidence of it.
	for _, r := range s.CfgReads {
		if r.Source != "config" {
			continue
		}
		if sum, err := configEvidence(in.Dir, G0Cfg); err != nil || runjson.SHA256(sum) != k.CfgSHA256 || r.Reason != configReason(G0Cfg, sum) {
			return nil, nil
		}
	}
	var err error
	k.Modparams, err = Modparams(filepath.Join(in.Dir, G0Cfg))
	return k, err
}

// BuildImages records each image of the run with its build inputs: from
// its labels and run directory dir for one we build, from its pinned
// reference for one we pull.
func BuildImages(dir string, images []Image, ref func(string) runjson.ID) []runjson.Image {
	var out []runjson.Image
	for _, im := range images {
		ri := runjson.Image{Name: im.Name, Ref: im.Ref, ID: runjson.ImageID(im.ID)}
		if !strings.HasPrefix(im.Ref, runjson.OurImages) {
			// name:tag@digest, pulled by repo@digest.
			named, digest, _ := strings.Cut(im.Ref, "@")
			i := strings.LastIndex(named, ":")
			if i > strings.LastIndex(named, "/") {
				ri.RepoDigest, ri.Upstream.Version = runjson.PinnedRef(named[:i]+"@"+digest), named[i+1:]
			}
			out = append(out, ri)
			continue
		}
		l := im.Labels
		ri.Base, ri.SBOM = runjson.PinnedRef(l["dra-voip.base"]), ref(im.Name+"-sbom")
		ri.AptSnapshot = &runjson.AptSnapshot{Debian: runjson.SnapshotTime(l["dra-voip.apt-snapshot.debian"]),
			DebianSecurity: runjson.SnapshotTime(l["dra-voip.apt-snapshot.debian-security"])}
		ri.Upstream = runjson.Upstream{Version: l["dra-voip.upstream.version"], Commit: runjson.UpstreamCommit(l["dra-voip.upstream.commit"])}
		if im.Name == nftHelperImage.name {
			ri.Upstream = runjson.Upstream{Version: packageVersion(filepath.Join(dir, "images", im.Name, "sbom.txt"), nftHelperImage.pkg), FromPackages: true}
		}
		if b, err := os.ReadFile(filepath.Join(dir, "images", im.Name, "flush-patch.txt")); err == nil && l["dra-voip.upstream.patch"] != "" {
			ri.Upstream.Patch = &runjson.Patch{Description: l["dra-voip.upstream.patch"], Content: runjson.Text(b),
				SHA256: runjson.SHA256(l["dra-voip.upstream.patch.sha256"])}
		}
		out = append(out, ri)
	}
	return out
}

// PjsuaBuild reads how pjsua was built from the build inputs in dir, or
// is nil if the run did not copy them.
func PjsuaBuild(dir string) (*runjson.PjsuaBuild, error) {
	var text [3]string
	for i, name := range []string{"configure-args.txt", "conf-backend.txt", "config-site.sha256"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, nil
		}
		text[i] = string(b)
	}
	site := strings.Fields(text[2])
	if len(site) == 0 {
		return nil, errors.New("images/pjsua/config-site.sha256 is empty")
	}
	// One argument per line: one may hold spaces.
	var args []string
	for l := range strings.Lines(text[0]) {
		if l = strings.TrimSuffix(l, "\n"); l != "" {
			args = append(args, l)
		}
	}
	backend := runjson.ConfBackend(strings.TrimSpace(text[1]))
	return &runjson.PjsuaBuild{ConfigureArgs: args, ConferenceBackend: backend, ConfigSiteSHA256: runjson.SHA256(site[0])}, nil
}

// hostRole names the machine the run ran on by its role.
func hostRole() string { return "g0a-host" }

var (
	tcpdumpCaptured    = regexp.MustCompile(`(?m)^([0-9]+) packets? captured$`)
	tcpdumpByInterface = regexp.MustCompile(`(?m)^([0-9]+) packets? dropped by interface$`)
	tcpdumpLinkType    = regexp.MustCompile(`link-type (\S+)`)
)

// captureRecord returns the record of the capture of bridge that cr
// recorded, with its files f, its promiscuous flag sampled into promisc
// and its tx_dropped in the link statistics stats, the first of which
// has ID statsID; nil without a capture or promisc readings. A capture
// that started and left a pcap that does not parse is an error.
func captureRecord(in EvidenceInput, cr CaptureRecord, f CaptureFiles, bridge, promisc string, stats [2]string, statsID runjson.ID) (*runjson.Capture, error) {
	c := CaptureOf(cr, f)
	if c == nil && !cr.Start.IsZero() {
		if _, _, err := capture.ReadUDP(f.PCAP); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	samples := promiscSamples(filepath.Join(in.Dir, promisc))
	if c == nil || len(samples) == 0 {
		return nil, nil
	}
	c.Host, c.Netns, c.Interface, c.Promisc = runjson.Name(hostRole()), "rootless-netns", bridge, samples
	if in.Runtime != nil && in.Runtime.Name == "docker" {
		c.Netns = "host"
	}
	if n, err := readTxDropped(in.Dir, stats); err == nil {
		c.TxDropped = &runjson.TxDropped{Before: n[0], After: n[1], Stats: statsID}
	}
	return c, nil
}

// CaptureFiles are a capture's ID and those of its pcap and stderr files
// in run.json, and the paths of its pcap, tcpdump's stderr and the file
// with tcpdump's exit status.
type CaptureFiles struct {
	ID, PCAPID, StderrID runjson.ID
	PCAP, Stderr, Exit   string
}

// natFiles are the files of the capture inside the NAT of the run in dir.
func natFiles(dir string) CaptureFiles {
	return CaptureFiles{ID: NATInsideID, PCAPID: "nat-inside-pcap", StderrID: "nat-inside-stderr", PCAP: filepath.Join(dir, natInsidePcap),
		Stderr: filepath.Join(dir, natInsideStderr), Exit: filepath.Join(dir, natInsideExit)}
}

// bridgeFiles are the files of the bridge capture of the run in dir.
func bridgeFiles(dir string) CaptureFiles {
	return CaptureFiles{ID: "bridge", PCAPID: "bridge-pcap", StderrID: "bridge-stderr", PCAP: filepath.Join(dir, "capture/bridge.pcap"),
		Stderr: filepath.Join(dir, "capture/tcpdump.stderr"), Exit: filepath.Join(dir, "capture/tcpdump.exit")}
}

// CaptureOf returns the record of the capture in f, which cr recorded,
// from its pcap and tcpdump's stderr and exit status, or nil if the run
// left no capture or stderr. The caller says where it ran.
func CaptureOf(cr CaptureRecord, f CaptureFiles) *runjson.Capture {
	stderr, err := os.ReadFile(f.Stderr)
	_, st, rerr := capture.ReadUDP(f.PCAP)
	if cr.Start.IsZero() || err != nil || rerr != nil {
		return nil
	}
	c := &runjson.Capture{ID: f.ID, Tcpdump: cr.Tcpdump, Libpcap: cr.Libpcap, Snaplen: int(st.Snaplen),
		Start: cr.Start, End: cr.End, Stderr: runjson.Text(stderr), Stop: runjson.CaptureStop{Signal: "none", ExitCode: -1},
		TailComplete: !st.IncompleteTail, StatsPrinted: tcpdumpCaptured.Match(stderr),
		PCAP: f.PCAPID, StderrFile: f.StderrID}
	if err := st.Lost(); err != nil {
		c.Lost = err.Error()
	} else if m := tcpdumpCaptured.FindSubmatch(stderr); m != nil && string(m[1]) != strconv.Itoa(st.Frames) {
		c.Lost = fmt.Sprintf("holds %d of the %s frames tcpdump captured", st.Frames, m[1])
	}
	// libpcap's name, as run.json wants; st.LinkType is gopacket's.
	if m := tcpdumpLinkType.FindSubmatch(stderr); m != nil {
		c.LinkType = runjson.LinkType(m[1])
	}
	for _, a := range cr.Argv {
		c.ImmediateMode = c.ImmediateMode || slices.Contains(strings.Fields(a), "--immediate-mode")
	}
	if !cr.SignalAt.IsZero() {
		c.Stop.Signal, c.Stop.At = "SIGINT", &cr.SignalAt
	}
	// down writes it once tcpdump has exited.
	if b, err := os.ReadFile(f.Exit); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
			c.Stop.ExitCode = n
		}
	}
	// The drop counts are part of the statistics tcpdump printed.
	if m := kernelDrops.FindSubmatch(stderr); m != nil && c.StatsPrinted {
		n, _ := strconv.Atoi(string(m[1]))
		c.KernelDrops = &n
	}
	// tcpdump prints this count only when it is not 0, so null here is 0.
	if m := tcpdumpByInterface.FindSubmatch(stderr); m != nil && c.StatsPrinted {
		n, _ := strconv.Atoi(string(m[1]))
		c.DroppedByInterface = &n
	}
	if at, ok, err := capture.LastRecordTime(f.PCAP); err == nil && ok {
		at = utc(at)
		c.LastPacketAt = &at
	}
	return c
}

// promiscSamples reads the on and off lines of a promisc file.
func promiscSamples(name string) []runjson.PromiscSample {
	b, _ := os.ReadFile(name)
	var out []runjson.PromiscSample
	for l := range strings.Lines(string(b)) {
		at, v, _ := strings.Cut(strings.TrimSpace(l), " ")
		t, err := time.Parse(time.RFC3339Nano, at)
		if err == nil && (v == "on" || v == "off") {
			out = append(out, runjson.PromiscSample{At: utc(t), On: v == "on"})
		}
	}
	return out
}

// RecFile is where pjsua records, which the image's wavpoll watches.
const RecFile = "/run/pjsua/rec.wav"

// evidenceFiles lists the files of run directory dir that a judgment reads
// and that exist, with their IDs and kinds.
func evidenceFiles(dir string, calls ...Call) ([]runjson.File, error) {
	type entry struct{ id, kind, path string }
	var list []entry
	var uas []string
	for _, c := range calls {
		uas = append(uas, c.Caller, c.Callee)
		list = append(list, entry{c.Caller + "-ng-query", "ng-query", QueryFile(c.Caller)})
	}
	for _, ua := range uas {
		list = append(list, entry{ua + "-wav", "wav", ua + "/out/rec.wav"}, entry{ua + "-log", "pjsua-log", ua + "/out/pjsua.log"},
			entry{ua + "-stdout", "pjsua-stdout", ua + "/out/stdout.log"}, entry{ua + "-wav-poll", "wav-poll", ua + "/out/wavpoll.txt"},
			entry{ua + "-tone", "tone", ua + "/in/tone.wav"}, entry{ua + "-wrapper-log", "wrapper-log", ua + "/out/wrapper.log"})
	}
	for _, im := range append(slices.Clone(runImages), nftHelperImage) {
		if im.ours {
			list = append(list, entry{im.name + "-sbom", "sbom", "images/" + im.name + "/sbom.txt"})
		}
	}
	list = append(list, entry{"bridge-pcap", "pcap", "capture/bridge.pcap"}, entry{"bridge-stderr", "tcpdump-stderr", "capture/tcpdump.stderr"},
		entry{"nat-inside-pcap", "pcap", natInsidePcap}, entry{"nat-inside-stderr", "tcpdump-stderr", natInsideStderr},
		entry{"nat-inside-promisc", "promisc", natPromiscFile}, entry{"nat-inside-link-stats-before", "link-stats", natLinkStatsFiles[0]},
		entry{"nat-inside-link-stats-after", "link-stats", natLinkStatsFiles[1]},
		entry{"bridge-promisc", "promisc", promiscFile}, entry{"bridge-link-stats-before", "link-stats", LinkStatsFiles[0]},
		entry{"bridge-link-stats-after", "link-stats", LinkStatsFiles[1]},
		entry{"host-state-before", "g0a-bridge-netfilter", HostStateFiles[0]}, entry{"host-state-after", "g0a-bridge-netfilter", HostStateFiles[1]},
		entry{"bridge-snmp-before", "ip-counters", snmpFiles[0]}, entry{"bridge-snmp-after", "ip-counters", snmpFiles[1]},
		entry{"kamailio-cfg", "kamailio-cfg", "kamailio/g0.cfg"}, entry{"kamailio-sets", "kamailio-cfg", "kamailio/g0-sets.cfg"},
		entry{"kamailio-variant", "kamailio-cfg", "kamailio/g0-variant.cfg"},
		entry{"call-params", "call-params", CallFile}, entry{"analysis", "analysis", analysis.File},
		entry{"relay-1-state", "container-state", "injections/relay-1-state.json"},
		entry{"relay-1-events", "container-events", "injections/relay-1-events.txt"})
	logs, err := filepath.Glob(filepath.Join(dir, "logs", "*.log"))
	if err != nil {
		return nil, err
	}
	for _, l := range logs {
		base := filepath.Base(l)
		list = append(list, entry{strings.TrimSuffix(base, ".log") + "-log", "container-log", path.Join("logs", base)})
	}
	readings, err := filepath.Glob(filepath.Join(dir, "injections", "*.readings.txt"))
	if err != nil {
		return nil, err
	}
	for _, r := range readings {
		base := filepath.Base(r)
		list = append(list, entry{strings.TrimSuffix(base, ".readings.txt") + "-readings", "observer-readings", path.Join("injections", base)})
	}
	var files []runjson.File
	for _, e := range list {
		sum, n, err := HashFile(filepath.Join(dir, e.path))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		files = append(files, runjson.File{ID: runjson.ID(e.id), Kind: runjson.FileKind(e.kind), Path: runjson.RelPath(e.path),
			SHA256: runjson.SHA256(sum), Bytes: n})
	}
	return files, nil
}

// CheckFiles names each of files, which the run.json in dir lists, that is
// not there or has another SHA-256.
func CheckFiles(dir string, files []runjson.File) []error {
	var errs []error
	for _, f := range files {
		sum, _, err := HashFile(filepath.Join(dir, filepath.FromSlash(string(f.Path))))
		if err == nil && sum != string(f.SHA256) {
			err = fmt.Errorf("%s has SHA-256 %s, but run.json lists %s", f.Path, sum, f.SHA256)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// HashFile returns the SHA-256 and size of a file.
func HashFile(name string) (string, int64, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), n, nil
}

// packageVersion is "<pkg> <version>" from an image's sbom.txt, whose lines
// are package, version and architecture; "" if pkg is not listed.
func packageVersion(sbom, pkg string) string {
	b, _ := os.ReadFile(sbom)
	for l := range strings.Lines(string(b)) {
		if f := strings.Split(strings.TrimSuffix(l, "\n"), "\t"); len(f) == 3 && f[0] == pkg {
			return pkg + " " + f[1]
		}
	}
	return ""
}
