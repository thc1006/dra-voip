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
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// deps are what runSession needs from outside; tests fake them.
type deps struct {
	rt            *containers.Runtime
	td            Tcpdump
	waitCallEnd   func(ctx context.Context, pcap string, caller netip.AddrPort, ended <-chan struct{}, timeout time.Duration) (time.Time, error)
	waitConnect   func(ctx context.Context, pcap string, callee netip.AddrPort, ended <-chan struct{}, timeout time.Duration) (time.Time, error)
	maxContainers int
	// extra is how many containers the run adds to a call's; nft, whether
	// it uses the nft-helper image; pin, whether relay-1 is a permanent
	// neighbor of the call's UAs; variant, how its Kamailio config
	// differs from M01's; mix, a tone mixed into the callee's play file;
	// advertise, the address relay-1 puts in its SDP, if not its own;
	// noAutoRec, whether the callee runs without --auto-rec; calleeEnv,
	// the environment of the callee's wrapper; beside, a second call whose
	// caller starts besideAfter after the first's; pidwatch, the host path
	// of pidwatch, which then watches relay-1 for a stop; marks, the host
	// path of the injector, which then marks the capture around the call.
	extra       int
	nft, pin    bool
	variant     kamailiocfg.Variant
	mix         *playfile.Mix
	advertise   netip.Addr
	noAutoRec   bool
	calleeEnv   map[string]string
	beside      *Call
	besideAfter time.Duration
	pidwatch    string
	marks       string
	// ngquery is the host path of ngquery, which then is in each relay
	// that the run starts, for the run's queries.
	ngquery string
	// pauseAt, if set, is when after the connect relay-1 is frozen for
	// 600 ms before a stop of relay-1 (T2).
	pauseAt time.Duration
	// rules are nft rules whose kernel modules must be loaded before the
	// run starts anything.
	rules []string
	// seed picks the phase of the play files' tone.
	seed uint64
	tone Tone
	// cleanNetns stops the run when its netns has ct rules or a nat chain
	// before the capture.
	cleanNetns bool
	// nftIn is the UA whose network namespace nftclock joins, relay-1's
	// if empty.
	nftIn string
	// vad turns the UAs' VAD on and makes their play files silent after
	// talk.
	vad  bool
	talk time.Duration
	// nat, if set, is the NAT the caller is behind, at natUA's address.
	nat   *nat.NAT
	natUA topology.UA
	// ctevents, if set, is the host path of the static ctevents, which the
	// NAT's router runs for the whole run.
	ctevents string
	// logWait bounds the wait for a relay's or Kamailio's ready line; uaWait,
	// for a UA's prompt.
	logWait, uaWait time.Duration
	now             func() time.Time
	sleep           func(time.Duration)
	records         string // the directory of the image build records
}

// RunM01 runs call c on topology t in dir, which must be missing or empty
// and which Prepare claims for runID, and tears everything down again,
// whatever failed. It does not judge the call. The session holds what
// started, also when the run failed. When t's relays run outside, it
// neither creates nor removes the network and starts no relay. Kamailio's
// config differs from M01's as v says.
func RunM01(ctx context.Context, rt *containers.Runtime, td Tcpdump, t topology.Topology, dir, runID string, c Call, v kamailiocfg.Variant) (Session, error) {
	d := defaultDeps(rt, td)
	d.variant = v
	return runSession(ctx, d, t, dir, runID, c)
}

// RunBeside runs call c as RunM01 does, with call b beside it: b's UAs
// start with c's, so the two calls run at once.
func RunBeside(ctx context.Context, rt *containers.Runtime, td Tcpdump, t topology.Topology, dir, runID string, c, b Call, v kamailiocfg.Variant) (Session, error) {
	d := defaultDeps(rt, td)
	d.beside, d.variant = &b, v
	return runSession(ctx, d, t, dir, runID, c)
}

func defaultDeps(rt *containers.Runtime, td Tcpdump) deps {
	return deps{rt: rt, td: td, waitCallEnd: WaitCallEnd, waitConnect: WaitConnect, maxContainers: maxContainers,
		logWait: 30 * time.Second, uaWait: 20 * time.Second, now: time.Now, sleep: time.Sleep, records: ImageRecords, tone: DefaultTone}
}

// teardownTimeout bounds the podman calls of a run's teardown.
const teardownTimeout = 2 * time.Minute

// runner is one run in progress.
type runner struct {
	d deps
	*session
	t      topology.Topology
	labels map[string]string
	live   int // containers started and not yet removed
	// images maps each image reference to the ID resolved at the start;
	// every container runs by ID.
	images map[string]string
	// captureEnded is closed once the capture has ended.
	captureEnded <-chan struct{}
}

func runSession(ctx context.Context, d deps, t topology.Topology, dir, runID string, c Call) (Session, error) {
	calleeArgs, err := CalleeArgs(t, c)
	if err != nil {
		return Session{}, err
	}
	callerArgs, _ := CallerArgs(t, c) // same checks as above
	if d.noAutoRec {
		calleeArgs = slices.DeleteFunc(calleeArgs, func(a string) bool { return a == "--auto-rec" })
	}
	if d.vad {
		noVAD := func(a string) bool { return a == "--no-vad" }
		callerArgs, calleeArgs = slices.DeleteFunc(callerArgs, noVAD), slices.DeleteFunc(calleeArgs, noVAD)
	}
	return runWith(ctx, d, t, dir, runID, c, func(ctx context.Context, r *runner) error {
		var during func(context.Context) error
		if ts := withQuery(d, nil); ts != nil {
			during = func(ctx context.Context) error { return r.block(ctx, nil, c, ts) }
		}
		if d.marks == "" {
			return r.call(ctx, c, callerArgs, calleeArgs, during)
		}
		if err := r.mark(ctx, d.marks, "before"); err != nil {
			return err
		}
		if err := r.call(ctx, c, callerArgs, calleeArgs, during); err != nil {
			return err
		}
		return r.mark(ctx, d.marks, "after")
	})
}

// runWith sets topology t up in dir as run runID of call c, then runs
// calls on it and tears it all down, whatever failed.
func runWith(ctx context.Context, d deps, t topology.Topology, dir, runID string, c Call, calls func(context.Context, *runner) error) (s Session, err error) {
	if dir, err = filepath.Abs(dir); err != nil {
		return s, err
	}
	adds := runContainers + d.extra
	if t.RelaysOutside {
		// Kamailio and the two UAs.
		adds = 3 + d.extra
	}
	if d.beside != nil {
		adds += 2
	}
	if err := CheckClean(ctx, d.rt, t, c, adds, d.nft); err != nil {
		return s, err
	}
	if err := PrepareTone(dir, runID, t, c, d.seed, d.tone, d.rt.Name); err != nil {
		return s, err
	}
	if err := WriteVariant(dir, d.variant); err != nil {
		return s, err
	}
	if d.mix != nil {
		if err := WriteMix(dir, t, c, *d.mix, d.seed, d.tone); err != nil {
			return s, err
		}
	}
	if d.vad {
		if err := WriteTalk(dir, t, c, d.seed, d.talk); err != nil {
			return s, err
		}
	}
	if d.beside != nil {
		if err := LayOutUAs(dir, t, *d.beside, d.seed, d.tone, d.rt.Name); err != nil {
			return s, err
		}
	}
	r := &runner{d: d, session: &session{rt: d.rt, runID: runID, dir: dir, now: d.now, sleep: d.sleep, mask: hostPaths(dir)}, t: t,
		labels: map[string]string{toolLabel: toolName, runLabel: runID}}
	r.rec.Start, r.rec.Beside = d.now(), d.beside
	r.logf("run %s: %s calls %s for %v", runID, c.Caller, c.Callee, c.Duration)
	defer func() {
		// Its own context, so a canceled run is still torn down.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), teardownTimeout)
		defer cancel()
		err = errors.Join(err, down(ctx, r.session))
		r.rec.End, r.rec.Call.End = d.now(), r.callEnd
		s = r.rec.utc()
		r.logf("done: %v", err)
		if r.logErr != nil {
			err = errors.Join(err, fmt.Errorf("g0run.log is incomplete: %w", r.logErr))
		}
	}()
	switch err = r.setUp(ctx); {
	case err == nil && d.pidwatch != "":
		err = r.watched(ctx, calls)
	case err == nil:
		err = calls(ctx, r)
	}
	return s, err
}

func (r *runner) step(name string, err error) error {
	if err != nil {
		r.logf("%s: %v", name, err)
		return fmt.Errorf("%s: %w", name, err)
	}
	r.logf("%s: ok", name)
	return nil
}

// setUp starts the network, the capture, the relays and Kamailio.
func (r *runner) setUp(ctx context.Context) error {
	t := r.t
	if err := r.step("record image IDs", r.recordImages(ctx)); err != nil {
		return err
	}
	if err := r.step("record build inputs", r.recordBuildInputs(ctx)); err != nil {
		return err
	}
	if err := r.checkModules(ctx); err != nil {
		return err
	}
	if err := r.checkWrapper(ctx); err != nil {
		return err
	}
	var relays []topology.Relay // the relays this run starts
	r.rec.Setup.Network = t.Network
	if !t.RelaysOutside {
		relays = t.Relays
		// Recorded first: podman may create it and its reply be lost.
		r.networks = append(r.networks, t.Network)
		if err := r.step("create network", r.rt.NetworkCreate(ctx, t.Network, t.Subnet, r.labels)); err != nil {
			return err
		}
		// Rootless podman creates the bridge with the network's first container.
		s := relaySpec(t, r.labels, relays[0], r.d.ngquery)
		if r.d.advertise.IsValid() {
			s.Args = AdvertisingRelayArgs(relays[0], r.d.advertise)
		}
		if err := r.start(ctx, s, nil); err != nil {
			return err
		}
	}
	bridge, err := r.rt.NetworkInterface(ctx, t.Network)
	r.rec.Setup.Bridge = bridge
	if err := r.step("find bridge "+bridge, err); err != nil {
		return err
	}
	if err := r.step("record "+snmpFiles[0], r.recordSNMP(ctx, snmpFiles[0])); err != nil {
		return err
	}
	if err := r.step("record "+HostStateFiles[0], r.recordHostState(ctx, HostStateFiles[0])); err != nil {
		return err
	}
	if err := r.checkNetns(ctx); err != nil {
		return err
	}
	cr := &r.rec.Setup.Capture
	cr.Tcpdump, cr.Libpcap, err = tcpdumpVersions(ctx, r.rt)
	if err := r.step("tcpdump version", err); err != nil {
		return err
	}
	capture, err := r.d.td.Start(ctx, bridge, r.dir)
	if capture != nil {
		// Start returns as tcpdump says it is listening.
		r.capture, cr.Start, cr.Argv, r.captureEnded = capture, r.d.now(), capture.cmd.Args, capture.Done()
	}
	if err := r.step("start capture", err); err != nil {
		return err
	}
	r.promisc = r.samplePromisc(ctx, bridge, promiscFile, promiscEvery)
	if err := r.step("record "+LinkStatsFiles[0], r.recordLinkStats(ctx, bridge, LinkStatsFiles[0])); err != nil {
		return err
	}
	for i, relay := range relays {
		if i == 0 {
			continue
		}
		if err := r.start(ctx, relaySpec(t, r.labels, relay, r.d.ngquery), nil); err != nil {
			return err
		}
	}
	// The rtpengine module disables a relay it cannot ping at startup.
	for _, relay := range relays {
		n := containerName(t, relay.Name)
		if err := r.step(n+" ready", WaitLog(ctx, r.rt, n, "Startup complete", r.d.logWait)); err != nil {
			return err
		}
	}
	if t.RelaysOutside {
		for _, relay := range t.Relays {
			if err := r.step(relay.Name+" answers NG", waitPong(ctx, r.rt, relay, r.d.logWait)); err != nil {
				return err
			}
		}
	}
	if err := r.checkKamailio(ctx); err != nil {
		return err
	}
	kam := kamailioSpec(t, r.dir, r.labels, false)
	if err := r.start(ctx, kam, nil); err != nil {
		return err
	}
	if err := r.step(kam.Name+" ready", WaitLog(ctx, r.rt, kam.Name, "G0-READY", r.d.logWait)); err != nil {
		return err
	}
	r.readKamailioCfg(ctx, "start")
	if r.d.nat != nil {
		return r.startNAT(ctx)
	}
	return nil
}

// call runs call c on the topology setUp started, and during, if any,
// once both UAs are up.
func (r *runner) call(ctx context.Context, c Call, callerArgs, calleeArgs []string, during func(context.Context) error) error {
	t := r.t
	type ua struct {
		name string
		args []string
	}
	uas, calls := []ua{{c.Callee, calleeArgs}, {c.Caller, callerArgs}}, []Call{c}
	// sip is where the caller's SIP comes from on t's network when it is
	// behind the NAT.
	var sip netip.AddrPort
	if b := r.d.beside; b != nil {
		bCallee, _ := CalleeArgs(t, *b) // checked by RunItem
		bCaller, _ := CallerArgs(t, *b)
		uas = []ua{{c.Callee, calleeArgs}, {b.Callee, bCallee}, {c.Caller, callerArgs}, {b.Caller, bCaller}}
		calls = append(calls, *b)
	}
	for _, ua := range uas {
		if r.d.beside != nil && ua.name == r.d.beside.Caller {
			r.d.sleep(r.d.besideAfter)
		}
		u, _ := t.UA(ua.name) // checked by CallerArgs
		s := UASpec(t, r.dir, r.labels, u, ua.args)
		behind := r.d.nat != nil && ua.name == c.Caller
		if behind {
			s.Network, s.IP = natNetwork(t), r.d.natUA.IP
		}
		if ua.name == c.Callee && len(r.d.calleeEnv) > 0 {
			s.Env = maps.Clone(r.d.calleeEnv)
			s.Env[ConnectFileEnv] = ConnectFile
			r.logf("%s schedule: %v", s.Name, s.Env)
		}
		r.logf("%s pjsua argv:\n\t%s", s.Name, strings.Join(ua.args, "\n\t"))
		if err := r.start(ctx, s, ua.args); err != nil {
			return err
		}
		if err := r.step(s.Name+" ready", WaitUA(ctx, r.rt, s.Name, r.d.uaWait)); err != nil {
			return err
		}
		if behind {
			kamailio := netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort)
			at, err := r.natMapping(ctx, t.SIPPort, func(u capture.UDP) bool { return u.Dst == kamailio }, "sip")
			if err := r.step(s.Name+"'s SIP through the NAT", err); err != nil {
				return err
			}
			sip = at
		}
		if r.d.pin && (ua.name == c.Caller || ua.name == c.Callee) {
			if err := r.pinRelay(ctx, ua.name); err != nil {
				return err
			}
		}
	}
	if len(r.d.calleeEnv) > 0 {
		if err := r.giveConnect(ctx, c); err != nil {
			return err
		}
	}
	if during != nil {
		if err := during(ctx); err != nil {
			return err
		}
	}
	pcap := filepath.Join(r.dir, "capture/bridge.pcap")
	for i, c := range calls {
		caller, _ := t.UA(c.Caller)
		at := netip.AddrPortFrom(caller.IP, t.SIPPort)
		if i == 0 && sip.IsValid() {
			at = sip
		}
		end, err := r.d.waitCallEnd(ctx, pcap, at, r.captureEnded, c.Duration+30*time.Second)
		if err := r.step(c.Caller+"'s call end", err); err != nil {
			return err
		}
		if i == 0 {
			r.callEnd = end
		}
	}
	if r.d.nat != nil {
		// RTP, not the RTCP from the next port.
		rtpTo := func(u capture.UDP) bool {
			_, _, err := rtp.Parse(u.Payload)
			return err == nil && t.Relays[0].InMedia(u.Dst)
		}
		_, err := r.natMapping(ctx, r.d.natUA.RTPPort, rtpTo, "end")
		if err := r.step(c.Caller+"'s RTP through the NAT", err); err != nil {
			return err
		}
	}
	r.readKamailioCfg(ctx, "end")
	var errs []error
	for _, ua := range slices.Backward(uas) {
		ua := ua.name
		n := containerName(t, ua)
		quit, want := QuitUA, 0
		if ua == c.Callee && r.d.calleeEnv[killAt] != "" {
			// Its wrapper kills pjsua, with SIGKILL, in place of q.
			quit, want = WaitUAExit, 128+9
		}
		code, err := quit(ctx, r.rt, n)
		step := n + " quit"
		if err == nil {
			step = fmt.Sprintf("%s quit, exit %d", n, code)
			if code != want {
				err = fmt.Errorf("exited with %d, want %d", code, want)
			}
		}
		errs = append(errs, r.step(step, err))
	}
	if len(r.d.calleeEnv) > 0 {
		r.checkConnect(c)
	}
	return errors.Join(errs...)
}

// recordImages resolves each image the run uses to its local ID, which the
// containers then run by: with --pull=never, a local tag names whatever was
// built last. It writes "<ref> <ID>" lines to images.txt, with the digest
// after them for a reference pinned by one.
func (r *runner) recordImages(ctx context.Context) error {
	var b strings.Builder
	r.images = map[string]string{}
	for _, im := range r.runImages() {
		ref := im.ref
		id, err := r.rt.ImageID(ctx, ref)
		if err != nil {
			return err
		}
		r.images[ref] = id
		fmt.Fprintf(&b, "%s %s", ref, id)
		if _, digest, ok := strings.Cut(ref, "@"); ok {
			fmt.Fprintf(&b, " %s", digest)
		}
		b.WriteString("\n")
	}
	return os.WriteFile(filepath.Join(r.dir, "images.txt"), []byte(b.String()), 0o644)
}

// sameImage fails unless container name runs the ID ref resolved to, and
// returns that ID with its sha256: prefix.
func (r *runner) sameImage(ctx context.Context, name, ref string) (string, error) {
	got, err := r.rt.ContainerImage(ctx, name)
	if err == nil && got != r.images[ref] {
		err = fmt.Errorf("%s runs image %s, want %s, resolved from %s", name, got, r.images[ref], ref)
	}
	if err != nil {
		return "", err
	}
	return containers.NormalizeImageID(got)
}

// byID is s run by the ID its image resolved to.
func (r *runner) byID(s containers.Spec) containers.Spec {
	s.Image = r.images[s.Image]
	return s
}

// start runs a container detached, recorded first so that down finds it
// even when run fails halfway. A UA's session record has pjsua's argv
// uaArgs; another's, its own.
func (r *runner) start(ctx context.Context, s containers.Spec, uaArgs []string) error {
	if err := r.room(); err != nil {
		return r.step("start "+s.Name, err)
	}
	r.containers = append(r.containers, s.Name)
	r.live++
	err := r.rt.Start(ctx, r.byID(s))
	if err == nil {
		c := Container{Name: s.Name, Argv: s.Args}
		c.Image, err = r.sameImage(ctx, s.Name, s.Image)
		if uaArgs != nil {
			c.Argv = uaArgs
			r.rec.Call.UAs = append(r.rec.Call.UAs, c)
		} else {
			r.rec.Setup.Containers = append(r.rec.Setup.Containers, c)
		}
	}
	return r.step("start "+s.Name, err)
}

// room fails when one more container would pass the limit.
func (r *runner) room() error {
	if r.live >= r.d.maxContainers {
		return fmt.Errorf("%d containers running, at the limit of %d", r.live, r.d.maxContainers)
	}
	return nil
}

func (r *runner) checkKamailio(ctx context.Context) error {
	s := kamailioSpec(r.t, r.dir, r.labels, true)
	if err := r.room(); err != nil {
		return r.step("kamailio -c", err)
	}
	// Recorded first: a killed podman client leaves the container running,
	// for down to stop, read and remove. Not --rm, which would remove it on
	// that stop, before down reads its log.
	r.containers = append(r.containers, s.Name)
	out, err := r.rt.Run(ctx, r.byID(s))
	if werr := os.WriteFile(filepath.Join(r.dir, KamailioCheckLog), []byte(r.masked(string(out))), 0o644); err == nil {
		err = werr
	}
	// It has exited unless ctx ended: check its image and remove it now, if
	// it is this run's. Whatever is left is down's.
	if ctx.Err() == nil {
		if label, lerr := r.rt.Label(ctx, s.Name, runLabel); lerr == nil && label == r.runID {
			_, ierr := r.sameImage(ctx, s.Name, s.Image)
			err = errors.Join(err, ierr)
			if r.rt.Remove(ctx, s.Name) == nil {
				r.containers = slices.DeleteFunc(r.containers, func(n string) bool { return n == s.Name })
			}
		}
	}
	return r.step("kamailio -c", err)
}

// relaySpec, kamailioSpec and UASpec describe the G0a containers. A
// relay has ngquery, a host path, if set.
func relaySpec(t topology.Topology, labels map[string]string, relay topology.Relay, ngquery string) containers.Spec {
	s := containers.Spec{Name: containerName(t, relay.Name), Image: RTPengineImage, Labels: labels,
		Network: t.Network, IP: relay.IP, Args: RelayArgs(relay)}
	if ngquery != "" {
		s.Mounts = []containers.Mount{{Host: ngquery, Container: "/usr/local/bin/ngquery", ReadOnly: true}}
	}
	return s
}

// kamailioSpec with check is the kamailio -c run, without a network.
func kamailioSpec(t topology.Topology, dir string, labels map[string]string, check bool) containers.Spec {
	s := containers.Spec{Name: containerName(t, "kamailio"), Image: kamailiocfg.Image, Labels: labels,
		Network: t.Network, IP: t.Kamailio.IP, Workdir: "/cfg", Args: KamailioArgs(check),
		Mounts: []containers.Mount{{Host: filepath.Join(dir, "kamailio"), Container: "/cfg", ReadOnly: true}}}
	if check {
		s.Name, s.Network, s.IP = containerName(t, "kamailio-check"), "", netip.Addr{}
	}
	return s
}

// UASpec gives each UA its own out directory; pjsua.log would clash otherwise.
func UASpec(t topology.Topology, dir string, labels map[string]string, ua topology.UA, args []string) containers.Spec {
	return containers.Spec{Name: containerName(t, ua.Name), Image: PjsuaImage, Labels: labels,
		Network: t.Network, IP: ua.IP, KeepID: true, Tmpfs: []string{"/run/pjsua:rw,size=256m,mode=1777"},
		Mounts: []containers.Mount{
			{Host: filepath.Join(dir, ua.Name, "out"), Container: "/out"},
			{Host: filepath.Join(dir, ua.Name, "in"), Container: "/in", ReadOnly: true},
		},
		Args:    append([]string{"pjsua-wrapper", "/out"}, args...),
		Secrets: Secrets(ua)}
}
