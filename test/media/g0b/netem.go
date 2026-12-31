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
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/netem"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// netemTap is netem on the media tap of UA's VM, which delays what Src,
// or with AnySrc any host, sends UA at Port and Port+1. For a UA behind a
// NAT that rewrites its ports, Relays are the sources, and Port is one of
// the NAT's: Kamailio's SIP goes to such a port too. The calibration sends
// from Src.
type netemTap struct {
	Tap, UA  string
	Src, Dst netip.Addr
	Port     uint16
	AnySrc   bool
	Relays   []netip.Addr
}

// mask is the mask of Port in tp's filters.
func (tp netemTap) mask() uint16 {
	if tp.Relays != nil {
		return lab.NATMask
	}
	return lab.RTPMask
}

// control is the first port above those tp's filters match.
func (tp netemTap) control() uint16 { return (tp.Port | ^tp.mask()) + 1 }

// filters are the tc commands of tp's filters.
func (tp netemTap) filters() [][]string {
	srcs := tp.Relays
	if srcs == nil {
		srcs = []netip.Addr{tp.Src}
	}
	if tp.AnySrc {
		srcs = []netip.Addr{{}}
	}
	var out [][]string
	for _, src := range srcs {
		out = append(out, lab.NetemFilter(tp.Tap, src, tp.Dst, tp.Port, tp.mask()))
	}
	return out
}

// delays reports whether tp's filters match u.
func (tp netemTap) delays(u capture.UDP) bool {
	src := tp.AnySrc || u.Src.Addr() == tp.Src || slices.Contains(tp.Relays, u.Src.Addr())
	return src && u.Dst.Addr() == tp.Dst && u.Dst.Port()&tp.mask() == tp.Port&tp.mask()
}

// tapNames are the taps of taps, each once: two UAs of a VM share one.
func tapNames(taps []netemTap) []string {
	var names []string
	for _, tp := range taps {
		if !slices.Contains(names, tp.Tap) {
			names = append(names, tp.Tap)
		}
	}
	return names
}

// delayed returns how many of udps, captured on tap, the filters of taps
// match there.
func delayed(udps []capture.UDP, taps []netemTap, tap string) (n int64) {
	for _, u := range udps {
		if slices.ContainsFunc(taps, func(tp netemTap) bool { return tp.Tap == tap && tp.delays(u) }) {
			n++
		}
	}
	return n
}

// netemTaps are the taps a robustness run of call c with setup su puts
// netem on: at the receiver of each direction its injection cuts, the
// callee for a port block and both UAs for a relay stop, for the media of
// the call's relay.
func netemTaps(t topology.Topology, c g0a.Call, su setup) ([]netemTap, error) {
	var uas []string
	switch {
	case slices.ContainsFunc(su.timed, func(tm g0a.Timed) bool { return tm.Kind == "port-block" }):
		uas = []string{c.Callee}
	case su.stops():
		uas = []string{c.Callee, c.Caller}
	default:
		return nil, errors.New("a robustness run blocks a port or stops a relay")
	}
	return receiverTaps(t, c, uas, false)
}

// formalNetemTaps are the taps a formal run of it puts the netem of its
// plan on: those of c's caller and of the UA that answers, and in an item that
// drains those of its second call, for what any relay sends them, since on the
// G2 path Kamailio picks the relay. Its plan must give a netem of a judged cell.
func formalNetemTaps(t topology.Topology, c g0a.Call, it *Item) ([]netemTap, error) {
	switch {
	case it.Netem == nil:
		return nil, errors.New("a formal run's plan gives no netem")
	case it.Netem.Stress():
		return nil, fmt.Errorf("netem jitter %d ms is a stress run's, over %d ms", it.Netem.JitterMs, lab.StressJitterMs)
	}
	calls := it.calls(c)
	c, _ = it.judged(c)
	uas := []string{c.Callee, c.Caller}
	if it.drains() {
		uas = append(uas, calls[1].Callee, calls[1].Caller)
	}
	taps, err := receiverTaps(t, c, uas, true)
	if err == nil && g0a.NATModes[it.CaseID] == nat.Rewrite {
		tp := &taps[1]
		tp.Port, tp.AnySrc = nat.RewriteMin, false
		for _, r := range t.Relays {
			tp.Relays = append(tp.Relays, r.IP)
		}
	}
	return taps, err
}

// receiverTaps are the netem taps of uas, receivers of call c on t, for
// the media of the call's relay, or of any relay with anySrc.
func receiverTaps(t topology.Topology, c g0a.Call, uas []string, anySrc bool) ([]netemTap, error) {
	relay, err := t.Relay(t.Sets[c.Caller])
	if err != nil {
		return nil, err
	}
	var taps []netemTap
	for _, name := range uas {
		ua, err := t.UA(name)
		if err != nil {
			return nil, err
		}
		vm, err := lab.G0b().HostOf(name)
		if err != nil {
			return nil, err
		}
		taps = append(taps, netemTap{Tap: lab.MediaTap(vm.Name), UA: name, Src: relay.IP, Dst: ua.IP, Port: ua.RTPPort, AnySrc: anySrc})
	}
	return taps, nil
}

// tcQdiscFile keeps each read of the netem taps' qdiscs and filters.
const tcQdiscFile = "lab/netem/tc-qdisc.json"

// tcRead is a read of a tap's qdiscs and filters, as tc prints them, at
// a stage of the run. At is the time just before the read after the run.
type tcRead struct {
	Stage  string    `json:"stage"`
	Tap    string    `json:"tap"`
	At     time.Time `json:"at,omitzero"`
	Qdisc  string    `json:"qdisc"`
	Filter string    `json:"filter"`
	Error  string    `json:"error,omitempty"`
}

// hostNetem is what a run put on the lab host's taps, with each read of
// them.
type hostNetem struct {
	d     Deps
	dir   string
	netem lab.Netem
	taps  []netemTap
	reads []tcRead
}

// startNetem puts netem nm on each of taps once every ua tap has the
// noqueue root it has without netem; why names a tap that does not. For a
// run with taps it returns a netem even when it fails, which removes what
// it put on.
func startNetem(ctx context.Context, d Deps, dir string, taps []netemTap, nm lab.Netem) (*hostNetem, []string, error) {
	var n *hostNetem
	if len(taps) > 0 {
		n = &hostNetem{d: d, dir: dir, netem: nm, reads: []tcRead{}}
	}
	var why []string
	for _, vm := range d.Lab.VMs {
		if vm.Role != lab.RoleUA {
			continue
		}
		tap := lab.MediaTap(vm.Name)
		out, err := d.sudo(ctx, lab.NetemReads(tap)[0]...)
		var k string
		if err == nil {
			k, err = rootQdisc(out)
		}
		if err != nil {
			return n, nil, err
		}
		if k != "noqueue" {
			why = append(why, reason("netem", "%s has a %s root qdisc, not noqueue", tap, k))
		}
	}
	if len(why) > 0 || n == nil {
		return nil, why, nil
	}
	n.read(ctx, "before", taps)
	for _, tp := range taps {
		cmds := tp.filters()
		if !n.on(tp.Tap) { // a further UA of the tap needs its filters alone
			cmds = slices.Concat(lab.NetemAdd(tp.Tap, tp.Src, tp.Dst, tp.Port, nm)[:3], cmds)
		}
		// A command that ends with an error may have taken effect.
		n.taps = append(n.taps, tp)
		for _, cmd := range cmds {
			if _, err := d.sudo(ctx, cmd...); err != nil {
				return n, nil, err
			}
		}
	}
	n.read(ctx, "attached", n.taps)
	return n, nil, nil
}

// on reports whether n has netem on tap.
func (n *hostNetem) on(tap string) bool {
	return slices.ContainsFunc(n.taps, func(tp netemTap) bool { return tp.Tap == tap })
}

// rootQdisc returns the kind of the root qdisc among the qdiscs of tc -j
// qdisc show.
func rootQdisc(qdiscs []byte) (string, error) {
	var qs []struct {
		Kind string `json:"kind"`
		Root bool   `json:"root"`
	}
	if err := json.Unmarshal(qdiscs, &qs); err != nil {
		return "", fmt.Errorf("tc qdisc show: %w", err)
	}
	for _, q := range qs {
		if q.Root {
			return q.Kind, nil
		}
	}
	return "", errors.New("tc qdisc show: no root qdisc")
}

// read reads the qdiscs and filters of taps at stage.
func (n *hostNetem) read(ctx context.Context, stage string, taps []netemTap) {
	for _, tp := range taps {
		n.reads = append(n.reads, n.readTap(ctx, stage, tp.Tap))
	}
}

func (n *hostNetem) readTap(ctx context.Context, stage, tap string) tcRead {
	reads := lab.NetemReads(tap)
	q, qerr := n.d.sudo(ctx, reads[0]...)
	f, ferr := n.d.sudo(ctx, reads[1]...)
	r := tcRead{Stage: stage, Tap: tap, Qdisc: string(q), Filter: string(f)}
	if err := errors.Join(qerr, ferr); err != nil {
		r.Error = err.Error()
	}
	return r
}

// settleTries is how many more times readSettled reads a tap that is not
// quiet.
const settleTries = 10

// readSettled reads tap after the run until netem holds nothing and two
// reads have the same count, and returns the last read. That of a tap that
// stays busy may count datagrams sent after its At, but lacks none before.
func (n *hostNetem) readSettled(ctx context.Context, tap string) tcRead {
	r := n.readTap(ctx, "after-run", tap)
	for range settleTries {
		at, last := time.Now().UTC(), r
		r = n.readTap(ctx, "after-run", tap)
		r.At = at
		a, aerr := netemStats(last.Qdisc)
		b, berr := netemStats(r.Qdisc)
		if aerr != nil || berr != nil || a.Packets == b.Packets && b.Qlen == 0 {
			break
		}
		if n.d.Sleep(ctx, n.netem.Hold()) != nil {
			break
		}
	}
	return r
}

// Stop reads the taps after the run, removes the netem, reads them again
// and writes the reads to tc-qdisc.json. It fails if a tap's root is not
// noqueue then.
func (n *hostNetem) Stop(ctx context.Context) error {
	for _, tp := range n.taps {
		n.reads = append(n.reads, n.readSettled(ctx, tp.Tap))
	}
	var errs []error
	for _, tap := range tapNames(n.taps) {
		if _, err := n.d.sudo(ctx, lab.NetemDel(tap)...); err != nil {
			errs = append(errs, err)
		}
	}
	n.read(ctx, "removed", n.taps)
	for _, r := range n.reads[len(n.reads)-len(n.taps):] {
		k, err := rootQdisc([]byte(r.Qdisc))
		if err == nil && k != "noqueue" {
			err = fmt.Errorf("%s still has a %s root qdisc", r.Tap, k)
		}
		errs = append(errs, err)
	}
	path := filepath.Join(n.dir, tcQdiscFile)
	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err == nil {
		err = lab.WriteRecord(path, n.reads)
	}
	return errors.Join(append(errs, err)...)
}

// netemCalibrationFile keeps what the calibration before a robustness
// run found.
const netemCalibrationFile = "lab/netem/calibration.json"

// probeDuration is how long each probe stream of a calibration lasts:
// 250 datagrams.
const probeDuration = 5 * time.Second

// readCapture is capture.ReadUDP; tests replace it.
var readCapture = capture.ReadUDP

// netemCalibration is calibration.json: netem's delay and jitter, what
// the probes of each tap showed, or the error that stopped them.
type netemCalibration struct {
	DelayMs  int64            `json:"delayMs"`
	JitterMs int64            `json:"jitterMs"`
	Taps     []tapCalibration `json:"taps"`
	Error    string           `json:"error,omitempty"`
	Accepted bool             `json:"accepted"`
}

// tapCalibration is what the probes of a tap showed: its filters, the
// probe stream netem delays, the control stream above their ports, which it
// must not, netem's drops after both, and why the tap does not hold.
type tapCalibration struct {
	Tap     string       `json:"tap"`
	UA      string       `json:"ua"`
	Filter  string       `json:"filter"`
	Probe   netem.Stream `json:"probe"`
	Control netem.Stream `json:"control"`
	Drops   int64        `json:"drops"`
	Why     []string     `json:"why,omitempty"`
}

// calibrate sends, with the injector on the relay's VM, a probe stream to
// each tap's port and a control stream above its filters', while the lab
// host captures the relay VM's tap and the netem taps, and writes what
// the probes showed to calibration.json. It returns why the netem does
// not hold.
func (n *hostNetem) calibrate(ctx context.Context, runID string) (why []string, err error) {
	dir := filepath.Join(n.dir, "lab", "netem", "calibration")
	var c netemCalibration
	defer func() { err = errors.Join(err, n.writeCalibration(c, why, err)) }()
	if err = os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	src := n.taps[0].Src
	i := slices.IndexFunc(n.d.Lab.VMs, func(vm lab.VM) bool { return slices.Contains(vm.Media, src) })
	if i < 0 {
		return nil, fmt.Errorf("no lab VM has %s", src)
	}
	vm := n.d.Lab.VMs[i]
	tools := path.Join(RunsDir, runID+"-netem")
	defer func() { _, _ = n.d.vm(context.WithoutCancel(ctx), vm.Name, "rm", "-rf", "--", tools) }()
	if err = pushTool(ctx, n.d, n.dir, vm, "injector", tools); err != nil {
		return nil, err
	}
	ifaces := []string{lab.MediaTap(vm.Name)}
	var caps []*g0a.Capture
	stop := func() error {
		var errs []error
		for _, cp := range caps {
			_, err := cp.Stop()
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	}
	ifaces = append(ifaces, tapNames(n.taps)...)
	for _, iface := range ifaces {
		cp, err := HostTcpdump(n.d.StateDir).StartFiles(ctx, iface, filepath.Join(dir, iface+".pcap"), filepath.Join(dir, iface+".stderr"))
		if err != nil {
			return nil, errors.Join(err, stop())
		}
		caps = append(caps, cp)
	}
	sent := map[netip.AddrPort]int{}
	for _, tp := range n.taps {
		for _, dst := range []netip.AddrPort{netip.AddrPortFrom(tp.Dst, tp.Port), netip.AddrPortFrom(tp.Dst, tp.control())} {
			var out []byte
			if err == nil {
				// Nothing listens on either port yet.
				out, err = n.d.vm(ctx, vm.Name, path.Join(tools, "injector"), "foreign", "-from", src.String(), "-to", dst.String(),
					"-duration", probeDuration.String(), "-unconnected")
			}
			for l := range strings.Lines(string(out)) {
				if strings.HasPrefix(l, "sent ") {
					sent[dst]++
				}
			}
			err = errors.Join(err, os.WriteFile(filepath.Join(dir, "injector-"+strings.ReplaceAll(dst.String(), ":", "-")+".txt"), out, 0o644))
		}
	}
	// netem holds a datagram for up to n.netem.Hold().
	if err = errors.Join(err, n.d.Sleep(ctx, lab.CaptureTail), stop()); err != nil {
		return nil, err
	}
	udps := map[string][]capture.UDP{}
	for _, iface := range ifaces {
		if udps[iface], _, err = readCapture(filepath.Join(dir, iface+".pcap")); err != nil {
			return nil, err
		}
	}
	n.read(ctx, "calibrated", n.taps)
	for k, tp := range n.taps {
		var filters []string
		for _, f := range tp.filters() {
			filters = append(filters, strings.Join(f, " "))
		}
		t := tapCalibration{Tap: tp.Tap, UA: tp.UA, Filter: strings.Join(filters, "; ")}
		probe, control := netip.AddrPortFrom(tp.Dst, tp.Port), netip.AddrPortFrom(tp.Dst, tp.control())
		var pw, cw []string
		t.Probe, pw = netem.Judge(n.netem, probe, sent[probe], netem.Delays(udps[ifaces[0]], udps[tp.Tap], src, probe), false)
		t.Control, cw = netem.Judge(n.netem, control, sent[control], netem.Delays(udps[ifaces[0]], udps[tp.Tap], src, control), true)
		t.Why = slices.Concat(pw, cw)
		st, serr := netemStats(n.reads[len(n.reads)-len(n.taps)+k].Qdisc)
		if t.Drops = st.Drops; serr != nil {
			t.Why = append(t.Why, serr.Error())
		} else if t.Drops > 0 {
			t.Why = append(t.Why, fmt.Sprintf("netem dropped %d datagrams", t.Drops))
		}
		for _, w := range t.Why {
			why = append(why, reason("netem", "%s %s", tp.Tap, w))
		}
		c.Taps = append(c.Taps, t)
	}
	return why, nil
}

// writeCalibration writes c to calibration.json with netem's settings,
// the error err that stopped the calibration, and whether it held: no
// error and no reason why not.
func (n *hostNetem) writeCalibration(c netemCalibration, why []string, err error) error {
	c.DelayMs, c.JitterMs = n.netem.DelayMs, n.netem.JitterMs
	if err != nil {
		c.Error = err.Error()
	}
	c.Accepted = err == nil && len(why) == 0
	path := filepath.Join(n.dir, netemCalibrationFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return lab.WriteRecord(path, c)
}

// qdiscStats are a qdisc's counters as tc -s -j qdisc show prints them:
// the datagrams it sent and dropped, and those it holds; and a netem's
// delay and jitter in seconds.
type qdiscStats struct {
	Kind    string `json:"kind"`
	Packets int64  `json:"packets"`
	Drops   int64  `json:"drops"`
	Qlen    int64  `json:"qlen"`
	Options struct {
		Delay struct {
			Delay  float64 `json:"delay"`
			Jitter float64 `json:"jitter"`
		} `json:"delay"`
	} `json:"options"`
}

// netem is the netem that tc printed, in whole ms.
func (q qdiscStats) netem() lab.Netem {
	d := q.Options.Delay
	return lab.Netem{DelayMs: int64(d.Delay * 1000), JitterMs: int64(d.Jitter * 1000)}
}

// netemStats returns the counters of the netem qdisc among qdiscs.
func netemStats(qdiscs string) (qdiscStats, error) {
	var qs []qdiscStats
	if err := json.Unmarshal([]byte(qdiscs), &qs); err != nil {
		return qdiscStats{}, fmt.Errorf("tc qdisc show: %w", err)
	}
	for _, q := range qs {
		if q.Kind == "netem" {
			return q, nil
		}
	}
	return qdiscStats{}, errors.New("no netem qdisc")
}

// RunNetem returns the netem the run in dir was put under, from its
// calibration record: nil without one.
func RunNetem(dir string) (*lab.Netem, error) {
	var c netemCalibration
	err := readJSON(filepath.Join(dir, netemCalibrationFile), &c)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return &lab.Netem{DelayMs: c.DelayMs, JitterMs: c.JitterMs}, err
}

// netemDelays returns the delay netem may add on the way to each UA of
// the run in dir, by name, as its calibration record has the netem and
// the taps: none without one.
func netemDelays(dir string) (map[string]time.Duration, error) {
	var c netemCalibration
	err := readJSON(filepath.Join(dir, netemCalibrationFile), &c)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	out := map[string]time.Duration{}
	for _, t := range c.Taps {
		out[t.UA] = lab.Netem{DelayMs: c.DelayMs, JitterMs: c.JitterMs}.Hold()
	}
	return out, err
}

// netemReason makes a reason of the netem check of the run in dir.
func netemReason(dir string) func(format string, a ...any) runjson.Reason {
	return func(format string, a ...any) runjson.Reason {
		return runjson.Reason("execution/netem: " + runjson.Line(g0a.MaskText(dir, fmt.Sprintf(format, a...))))
	}
}

// netemChecks says why the robustness run r in dir did not run under the
// netem it planned: the calibration did not hold, the netem delayed the
// media to other UAs than the receivers of the directions r's injections
// cut, as the analyzer has them, a formal run that needs FormalNetem had
// another, tc printed another netem for a tap, or a tap's netem did not
// send, after the calibration, exactly the datagrams the run's captures of
// that tap hold from the relay to the UA up to the time of the read after
// the run, or it dropped or kept one.
func netemChecks(dir string, r runjson.Run) []runjson.Reason {
	why := netemReason(dir)
	var c netemCalibration
	var reads []tcRead
	err := readJSON(filepath.Join(dir, netemCalibrationFile), &c)
	err = errors.Join(err, readJSON(filepath.Join(dir, tcQdiscFile), &reads))
	call, cerr := g0a.ReadCall(dir)
	// A formal run's taps need the netem of its plan, which the record has.
	nm := lab.Netem{DelayMs: c.DelayMs, JitterMs: c.JitterMs}
	su, serr := setupOf(&Item{Item: baseline.Item{CaseID: r.CaseID, Variant: string(r.Variant)}, Purpose: r.Purpose, Netem: &nm}, topology.G0b(), call)
	call, _ = itemOf(r).judged(call)
	if err = errors.Join(err, cerr, serr); err != nil {
		return []runjson.Reason{why("%v", err)}
	}
	var out []runjson.Reason
	if !c.Accepted {
		out = append(out, why("the calibration did not hold"))
	}
	if NeedsFormalNetem(r.CaseID) && r.Purpose == "formal" && nm != FormalNetem {
		out = append(out, why("%d ms with %d ms of jitter, want %d ms with %d ms", nm.DelayMs, nm.JitterMs, FormalNetem.DelayMs, FormalNetem.JitterMs))
	}
	i := slices.IndexFunc(r.Directions, func(d runjson.Direction) bool { return string(d.From) == call.Caller && string(d.To) == call.Callee })
	if i < 0 {
		return append(out, why("run.json has no direction from %s to %s", call.Caller, call.Callee))
	}
	var on, cut []string
	for _, t := range c.Taps {
		on = append(on, t.UA)
	}
	for _, in := range r.Injections {
		for _, d := range offline.Cut(in, judge.Direction{CallID: r.Directions[i].CallID, From: call.Caller, To: call.Callee}) {
			cut = append(cut, d.To)
		}
	}
	slices.Sort(on)
	slices.Sort(cut)
	// A formal run cuts nothing; its netem is on both UAs.
	if r.Purpose == "robustness" && !slices.Equal(on, cut) {
		out = append(out, why("netem delayed the media to %q, but the run's injections cut the directions to %q", on, cut))
	}
	return append(out, tapChecks(dir, nm, reads, su.netem, why)...)
}

// tapChecks says why the netem of taps, by reads, was not nm or did not
// delay after its calibration exactly the datagrams that the captures of
// dir hold for them, up to the time of the read after the run if it has one.
func tapChecks(dir string, nm lab.Netem, reads []tcRead, taps []netemTap, why func(string, ...any) runjson.Reason) (out []runjson.Reason) {
	for _, tp := range taps {
		at := func(stage string) (qdiscStats, time.Time, error) {
			i := slices.IndexFunc(reads, func(r tcRead) bool { return r.Stage == stage && r.Tap == tp.Tap })
			if i < 0 {
				return qdiscStats{}, time.Time{}, fmt.Errorf("no %s read", stage)
			}
			st, err := netemStats(reads[i].Qdisc)
			return st, reads[i].At, err
		}
		cal, _, cerr := at("calibrated")
		end, until, eerr := at("after-run")
		udps, rerr := allCaptured(dir, tp.Tap)
		if err := errors.Join(cerr, eerr, rerr); err != nil {
			out = append(out, why("%s: %v", tp.Tap, err))
			continue
		}
		if a, b := cal.netem(), end.netem(); a != nm || b != nm {
			out = append(out, why("%s: tc printed netem %+v after the calibration and %+v after the run, want %+v", tp.Tap, a, b, nm))
		}
		if !until.IsZero() {
			udps = slices.DeleteFunc(udps, func(u capture.UDP) bool { return u.At.After(until) })
		}
		n := delayed(udps, taps, tp.Tap)
		if sent := end.Packets - cal.Packets; sent != n || end.Drops > 0 || end.Qlen > 0 {
			out = append(out, why("%s: netem sent %d datagrams after the calibration, dropped %d and held %d, and the run's captures of the tap have %d",
				tp.Tap, sent, end.Drops, end.Qlen, n))
		}
	}
	return out
}

// allCaptured returns the datagrams of the captures of tap in dir: the
// run's and those that recapture set aside.
func allCaptured(dir, tap string) ([]capture.UDP, error) {
	pcap, _, _, _ := captureFiles(dir, tap)
	aside, err := filepath.Glob(filepath.Join(dir, "capture-*", filepath.Base(pcap)))
	if err != nil {
		return nil, err
	}
	var all []capture.UDP
	for _, p := range append(aside, pcap) {
		udps, _, err := readCapture(p)
		if err != nil {
			return nil, err
		}
		all = append(all, udps...)
	}
	return all, nil
}

// readJSON decodes the JSON file path into v.
func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, v)
	}
	return err
}
