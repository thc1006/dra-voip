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
	"bytes"
	"fmt"
	"maps"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// Item is a G0 baseline item a run runs, with its seed, the oracle it runs
// with and that oracle file's SHA-256. Purpose is the run's, baseline if
// empty: a check of the lab counts toward no baseline, and a calibration
// run is measured, not judged.
type Item struct {
	baseline.Item
	Seed         uint64
	Oracle       oracle.Params
	OracleSHA256 string
	Purpose      runjson.Purpose
	// Netem is a robustness run's netem, nil for the design's, or a
	// formal run's, from its plan.
	Netem *lab.Netem
	// Series, Attempt and PlanSHA256 place a formal run in its case's
	// plan.
	Series, Attempt int
	PlanSHA256      string
	// Ready is the file that the driver of M10 or M11 writes once relay-1 is
	// ready for X, which a run of theirs waits for.
	Ready string
}

// netem is the netem of a robustness run of it.
func (it *Item) netem() lab.Netem {
	if it == nil || it.Netem == nil {
		return lab.DefaultNetem
	}
	return *it.Netem
}

// ExtraClock is the VMs besides the UAs' whose clocks a run of it reads
// off the G2 path: worker-a, relay-1's, where pidwatch times relay-1's stop.
func (it *Item) ExtraClock() []string {
	if it != nil && (it.CaseID == "T3" || it.CaseID == "T4" || it.Variant == "stop-relay") {
		return []string{"worker-a"}
	}
	return nil
}

// relayMedia reports whether a run of it captures the relays' media and
// gate ingress too: X04 and M12 judge what reaches a relay VM.
func (it *Item) relayMedia() bool {
	return it != nil && (it.CaseID == "X04" || it.CaseID == "M12")
}

// behindNAT reports whether the caller in a run of it is behind the lab's
// NAT.
func (it *Item) behindNAT() bool { return it != nil && g0a.NATModes[it.CaseID] != "" }

// behind returns the NAT that UA caller of t is behind in a run of it, and
// the UA at its address inside. In N02's return-dropped the NAT drops the
// RTP to the caller.
func (it *Item) behind(t topology.Topology, caller string) (nat.NAT, topology.UA, error) {
	n, inner, err := nat.Behind(t, caller, g0a.NATModes[it.CaseID])
	if it.dropsReturn() {
		n.DropReturn = netip.AddrPortFrom(inner.IP, inner.RTPPort)
	}
	return n, inner, err
}

// dropsReturn reports whether the caller's NAT in a run of it drops the RTP
// to the caller.
func (it *Item) dropsReturn() bool { return it.CaseID == "N02" && it.Variant == "return-dropped" }

// overSRTP reports whether the call in a run of it is over SRTP.
func (it *Item) overSRTP() bool { return it != nil && it.CaseID == "F05" }

// overDTLS reports whether the call in a run of it is over DTLS-SRTP.
func (it *Item) overDTLS() bool {
	return it != nil && (it.CaseID == "M01-DTLS" || Reoffers(it.CaseID))
}

// Reoffers reports whether the callee refuses a re-INVITE in caseID's lab call.
func Reoffers(caseID string) bool { return caseID == "M19" || caseID == "NG15" }

// rtpengine is the reference of the image its relays run.
func (it *Item) rtpengine() string {
	if it != nil && Reoffers(it.CaseID) {
		return g0a.RTPengine263Image
	}
	return g0a.RTPengineImage
}

// pjsua returns the name and the reference of the image its UAs run.
func (it *Item) pjsua() (name, ref string) {
	if it.overDTLS() {
		return "pjsua-dtls", g0a.PjsuaDTLSImage
	}
	return "pjsua", g0a.PjsuaImage
}

// setup is how an item's run differs from M01's: its Kamailio config, a
// tone mixed into the callee's play file, the environment of the callee's
// wrapper, whether the callee records, whether its wrapper kills it, the
// rules it loads on the lab host or the stop of relay-1 after the
// connect, what T1 holds back from before the call until its unblock,
// whether pidwatch watches relay-1, the call's duration if not c's, the
// lab tool it runs: ngquery on each call's relay's VM, or on every relay's
// VM on the G2 path, the injector in the injection point, the address
// relay-1 advertises if not its own, and whether
// the injector marks the bridge capture before and after the call, the
// taps of a robustness run's netem, the NAT the caller is behind, with the
// caller at its address inside, whether both UAs require session timers,
// the arguments with which both require SRTP, and whether every UA's jitter
// buffer covers the netem of a formal run.
type setup struct {
	kamailio  kamailiocfg.Variant
	mix       *playfile.Mix
	calleeEnv map[string]string
	noAutoRec bool
	killed    bool
	timed     []g0a.Timed
	hold      string
	watch     bool
	duration  time.Duration
	tool      string
	advertise netip.Addr
	marks     bool
	netem     []netemTap
	nat       *nat.NAT
	inner     topology.UA
	timers    bool
	srtp      []string
	formalJB  bool
	// calleeEnds says that the callee hangs up, not the caller.
	calleeEnds bool
}

// relayArgs is relay r's command line on t in a run of su: relay-1 puts
// su.advertise in its SDP, if set.
func relayArgs(t topology.Topology, r topology.Relay, su setup) []string {
	args := g0a.RelayArgs(r)
	if su.advertise.IsValid() && r.Name == t.Relays[0].Name {
		args = g0a.AdvertisingRelayArgs(r, su.advertise)
	}
	return append(args, "--scheduling=fifo", fmt.Sprintf("--priority=%d", MediaPriority))
}

// stopAt is the stop of relay-1 after the connect.
func stopAt(after time.Duration) g0a.Timed {
	return g0a.Timed{After: after, ID: g0a.StopID, Kind: "stop-relay"}
}

// wrapperEnv is the environment of the callee's wrapper: su.calleeEnv
// with the file call writes the connect to, or none.
func (su setup) wrapperEnv() map[string]string {
	if len(su.calleeEnv) == 0 {
		return nil
	}
	env := maps.Clone(su.calleeEnv)
	env[g0a.ConnectFileEnv] = g0a.ConnectFile
	return env
}

// stops reports whether su stops relay-1, which leaves the lab to revert.
func (su setup) stops() bool {
	return slices.ContainsFunc(su.timed, func(t g0a.Timed) bool { return t.Kind == "stop-relay" })
}

// setupOf returns the setup of item it of call c on t, none for the smoke
// M01. A robustness run puts netem on the taps of the directions it cuts,
// a formal run on both UAs' taps.
// A baseline, check or robustness run of an item judged for no
// transcoding also queries the relay of each call; a calibration run runs
// as the approved batch did.
func setupOf(it *Item, t topology.Topology, c g0a.Call) (setup, error) {
	su, err := itemSetup(it, t, c)
	switch {
	case err == nil && it != nil && it.Purpose == "robustness":
		su.netem, err = netemTaps(t, c, su)
	case err == nil && it != nil && it.Purpose == "formal":
		su.netem, err = formalNetemTaps(t, c, it)
		su.formalJB = err == nil && *it.Netem == FormalNetem
	}
	if err != nil || it == nil || !it.Query || it.Purpose == "calibration" {
		return su, err
	}
	i := slices.IndexFunc(su.timed, func(tm g0a.Timed) bool { return tm.After > g0a.QueryAfter })
	if i < 0 {
		i = len(su.timed)
	}
	su.timed, su.tool = slices.Insert(su.timed, i, g0a.Timed{After: g0a.QueryAfter, ID: queryID}), "ngquery"
	return su, nil
}

// itemSetup is how it differs from M01. G0b runs only the items that
// differ from M01 in their setup alone.
func itemSetup(it *Item, t topology.Topology, c g0a.Call) (setup, error) {
	switch {
	case it == nil, it.CaseID == "M01", it.CaseID == "M04", it.CaseID == "NG11", it.failsOver(), it.drains():
		return setup{}, nil
	case it.CaseID == "T1":
		// The callee's media is held back from before the call until delay
		// after the connect; 0ms holds nothing back.
		delay, err := time.ParseDuration(it.Variant)
		if err != nil || delay == 0 {
			return setup{}, err
		}
		match, err := mediaMatch(t, c, c.Callee)
		return setup{hold: match, timed: []g0a.Timed{{After: delay, ID: g0a.UnblockID, Kind: "unblock"}}}, err
	case it.CaseID == "T6" && it.Variant == "no-auto-rec":
		return setup{noAutoRec: true}, nil
	case it.CaseID == "crosstalk" && (it.Variant == "different-relay" || it.Variant == "same-relay"):
		// Item.Topology routes same-relay's calls.
		return setup{}, nil
	case it.CaseID == "X01" && (it.Variant == "first" || it.Variant == "second"):
		// fork adds the further branch's UA.
		return setup{}, nil
	case it.behindNAT() && (it.Variant == string(g0a.NATModes[it.CaseID]) || it.dropsReturn()):
		n, inner, err := it.behind(t, c.Caller)
		// Kamailio sends the callee's BYE on to the caller there.
		return setup{nat: &n, inner: inner, calleeEnds: true}, err
	case it.CaseID == "M15-P2" && it.Variant == "update":
		return setup{timers: true, duration: timerCall}, nil
	case it.overSRTP() && g0a.F05Kinds[it.Variant] != "":
		// The query comes once the injector is done.
		return setup{srtp: g0a.SRTPArgs, tool: "ngquery", timed: []g0a.Timed{{After: g0a.F05After, ID: it.Variant, Kind: g0a.F05Kinds[it.Variant]},
			{After: g0a.InjectAfter, ID: queryID}}}, nil
	case it.CaseID == "M01-DTLS" && it.Variant == "":
		return setup{srtp: g0a.DTLSArgs}, nil
	case Reoffers(it.CaseID) && it.Variant == "dtls":
		return setup{srtp: g0a.DTLSArgs, duration: rollbackCall, timed: []g0a.Timed{{After: g0a.InjectAfter, ID: reofferID, Kind: reofferID}}}, nil
	case it.CaseID == "M20" && it.Variant == "wrong-advertised-ip":
		// No RTP reaches the bridge: the marks show the capture ran.
		return setup{advertise: g0a.WrongAdvertisedIP, marks: true, tool: "injector"}, nil
	case it.CaseID == "T6" && it.Variant == "wrong-ip-no-auto-rec":
		return setup{noAutoRec: true, advertise: g0a.WrongAdvertisedIP, marks: true, tool: "injector"}, nil
	case it.CaseID == "T6" && it.Variant == "kill":
		return setup{calleeEnv: g0a.KillEnv(c), killed: true}, nil
	case it.CaseID == "T8" && it.Variant == "1.5s":
		return setup{calleeEnv: g0a.PauseEnv(c)}, nil
	case it.CaseID == "T3" && it.Variant == "no-stop":
		return setup{watch: true}, nil
	case it.CaseID == "T3" && it.Variant == "late-stop":
		return setup{watch: true, timed: []g0a.Timed{stopAt(c.Duration - 2*time.Second)}}, nil
	case it.CaseID == "M20" && it.Variant == "stop-relay":
		// ua-c's call through relay-2 goes on.
		return setup{watch: true, timed: []g0a.Timed{stopAt(g0a.InjectAfter)}}, nil
	case it.CaseID == "T4":
		// The caller hangs up 2 s after the stop.
		return setup{watch: true, duration: 10 * time.Second, timed: []g0a.Timed{stopAt(g0a.InjectAfter)}}, nil
	case it.CaseID == "T5" && it.Variant == "stop-relay":
		pre, err := preBlockRelayRule(t, c)
		return setup{watch: true, timed: []g0a.Timed{{After: g0a.PreBlockAfter, ID: g0a.PreBlockID, Kind: "pre-block", Rule: pre},
			stopAt(g0a.InjectAfter)}}, err
	case it.CaseID == "T7":
		block, err := portBlockRule(t, c, g0a.BlockID)
		return setup{timed: []g0a.Timed{{After: g0a.InjectAfter, ID: g0a.BlockID, Kind: "half-block", Rule: g0a.HalfBlock(block)}}}, err
	case it.CaseID == "M20" && it.Variant == "port-block", it.CaseID == "T8" && it.Variant == "400ms":
		block, err := portBlockRule(t, c, g0a.BlockID)
		su := setup{timed: []g0a.Timed{{After: g0a.InjectAfter, ID: g0a.BlockID, Kind: "port-block", Rule: block}}}
		if it.CaseID == "T8" {
			su.calleeEnv = g0a.BlockPauseEnv()
		}
		return su, err
	case it.CaseID == "T5" && it.Variant == "port-block":
		// The same block twice: the first leaves the second nothing.
		pre, err := portBlockRule(t, c, g0a.PreBlockID)
		block, _ := portBlockRule(t, c, g0a.BlockID)
		return setup{timed: []g0a.Timed{{After: g0a.PreBlockAfter, ID: g0a.PreBlockID, Kind: "pre-block", Rule: pre},
			{After: g0a.InjectAfter, ID: g0a.BlockID, Kind: "port-block", Rule: block}}}, err
	}
	if it.CaseID == "selftest" && it.Variant == "4a" {
		m := g0a.SelfTest4aMix(t)
		return setup{mix: &m}, nil
	}
	if it.CaseID == "selftest" && it.Variant == "5" {
		return setup{kamailio: kamailiocfg.Variant{OfferFlags: []string{kamailiocfg.ForceTranscoding}},
			timed: []g0a.Timed{{After: g0a.QueryAfter, ID: queryID}}, tool: "ngquery"}, nil
	}
	if it.CaseID == "selftest" && it.Variant == "4b" {
		return setup{timed: []g0a.Timed{{After: g0a.QueryAfter, ID: foreignID, Kind: "foreign-rtp"}}, tool: "injector"}, nil
	}
	if v, ok := g0a.SelfTests[it.Variant]; ok && it.CaseID == "selftest" {
		return setup{kamailio: v}, nil
	}
	return setup{}, fmt.Errorf("g0b does not run item %s, variant %q", it.CaseID, it.Variant)
}

// wrapperReads fails unless the wrapper in the pjsua image the build of d
// loaded reads each setting of env: a run whose callee needs a pause or a
// kill the wrapper ignores would run as M01.
func wrapperReads(d Deps, env map[string]string) error {
	if len(env) == 0 {
		return nil
	}
	i := slices.IndexFunc(d.Build.Images, func(im lab.ImageRef) bool { return im.Ref == g0a.PjsuaImage && im.Kind == "archive" })
	if i < 0 {
		return fmt.Errorf("pjsua: the build loaded no archive of %s to read its wrapper from", g0a.PjsuaImage)
	}
	im := d.Build.Images[i]
	_, inputs, err := archiveImage(buildFile(d, filepath.Join("images", im.Archive)), im.ConfigDigest)
	if err != nil {
		return fmt.Errorf("pjsua: %w", err)
	}
	for _, k := range slices.Sorted(maps.Keys(env)) {
		if !bytes.Contains(inputs[wrapperInput], []byte(k)) {
			return fmt.Errorf("pjsua: the wrapper of the image the build loaded does not read %s; rebuild the lab with a newer pjsua image", k)
		}
	}
	return nil
}

// Topology returns t with the relay sets of a run of it: crosstalk
// same-relay puts every caller in relay-1's set.
func (it *Item) Topology(t topology.Topology) topology.Topology {
	if it != nil && it.CaseID == "crosstalk" && it.Variant == "same-relay" {
		return kamailiocfg.Variant{SameRelay: true}.Topology(t)
	}
	return t
}

// calls are the calls of a run of it: c and, in a crosstalk item, M20
// stop-relay and M10, ua-c's call of ua-d beside it.
func (it *Item) calls(c g0a.Call) []g0a.Call {
	if it.drains() {
		return []g0a.Call{c, {Caller: "ua-c", Callee: "ua-d", Duration: drainedCall}}
	}
	if it != nil && (it.CaseID == "crosstalk" || it.stops()) {
		return []g0a.Call{c, {Caller: "ua-c", Callee: "ua-d", Duration: c.Duration}}
	}
	return []g0a.Call{c}
}

// apart reports whether a run of it on the G2 path needs its two calls on
// two relays: M20's stop-relay stops the relay of the first, and that of M10
// refuses the second.
func (it *Item) apart() bool {
	return it.stops() || it.drains() || it != nil && it.CaseID == "crosstalk" && it.Variant == "different-relay"
}

// stops reports whether it is M20's stop-relay.
func (it *Item) stops() bool {
	return it != nil && it.CaseID == "M20" && it.Variant == "stop-relay"
}

// cut reports whether a run of it on the G2 path cuts its first call: the
// oracle bounds the transit time that such a cut needs only for the relay
// that the call has in G0b.
func (it *Item) cut() bool {
	return it.stops() || it != nil && it.CaseID == "M20" && it.Variant == "port-block"
}

// failsOver reports whether the relay that the call of a run of it is first
// offered to may not take it: it ends before it answers, in M11 it drains, or
// in NG11's tombstone it answers too late. Kamailio then tries the other relay.
func (it *Item) failsOver() bool {
	return it != nil && (it.CaseID == "M11" || it.CaseID == "M16" || it.CaseID == "NG05" ||
		it.CaseID == "M17" && it.Variant == "replaced" || it.CaseID == "NG11" && it.Variant == "tombstone")
}

// drainedCall is how long the second call of an item that drains lasts,
// within the first.
const drainedCall = 20 * time.Second

// drains reports whether the driver of a run of it drains the first call's
// relay while that holds the offer of the second, which the other relay then
// takes.
func (it *Item) drains() bool {
	return it != nil && it.CaseID == "M10"
}

// pinned reports whether the first call of a run of it on the G2 path has to
// go to the relay that it has in G0b.
func (it *Item) pinned() bool {
	return it.cut() || it.failsOver() || it.drains() || it != nil && it.CaseID == "NG11"
}

// uaNames are the UAs of calls, each caller before its callee.
func uaNames(calls []g0a.Call) []string {
	var names []string
	for _, c := range calls {
		names = append(names, c.Caller, c.Callee)
	}
	return names
}

// fork is the further branch of a run of it: X01's, to ua-d, which
// answers in variant second. Other items have none.
func (it *Item) fork() *g0a.Fork {
	if it == nil || it.CaseID != "X01" {
		return nil
	}
	return &g0a.Fork{To: "ua-d", ToAnswers: it.Variant == "second"}
}

// judged returns call c of a run of it as the analysis judges it, and the
// UA whose branch only rang, if c was forked: in X01's variant second, the
// fork's UA answers in the callee's place.
func (it *Item) judged(c g0a.Call) (g0a.Call, string) {
	f := it.fork()
	switch {
	case f == nil:
		return c, ""
	case f.ToAnswers:
		ring := c.Callee
		c.Callee = f.To
		return c, ring
	}
	return c, f.To
}

// uas are the UAs of a run of it with call c: those of its calls and the
// fork's.
func (it *Item) uas(c g0a.Call) []string {
	names := uaNames(it.calls(c))
	if f := it.fork(); f != nil {
		names = append(names, f.To)
	}
	return names
}

// callArgs returns pjsua's argv of each UA of the calls of a run of it
// with call c on t, by name: setup su changes c's alone, but for the
// jitter buffers.
func callArgs(t topology.Topology, it *Item, c g0a.Call, su setup) (map[string][]string, error) {
	args := map[string][]string{}
	for i, call := range it.calls(c) {
		if i > 0 {
			su = setup{formalJB: su.formalJB}
		}
		caller, callee, err := uaArgs(t, call, su)
		if err != nil {
			return nil, err
		}
		if i > 0 && t.G2 && it.apart() {
			// It only rings until startApart has it answer.
			callee[slices.Index(callee, "--auto-answer=200")] = "--auto-answer=180"
		}
		args[call.Caller], args[call.Callee] = caller, callee
	}
	if f := it.fork(); f != nil {
		callee, to, err := g0a.ForkArgs(t, c, *f)
		if err != nil {
			return nil, err
		}
		args[c.Callee], args[f.To] = append(callee, su.jbArgs()...), append(to, su.jbArgs()...)
	}
	return args, nil
}

// jbArgs make pjsua wait for 40 ms, two packets, before it plays at the
// start and after an empty buffer, and never discard a frame.
var jbArgs = []string{"--jb-init=40", "--jb-min-pre=40", "--jb-discard=0"}

// FormalNetem is the netem of the formal runs (docs/cases/g2.md).
var FormalNetem = lab.Netem{DelayMs: 150, JitterMs: 70}

// NeedsFormalNetem reports whether a formal run of caseID counts only under
// FormalNetem.
func NeedsFormalNetem(caseID string) bool { return caseID == "M15-P2" || Reoffers(caseID) }

// formalJBArgs are jbArgs with 160 ms: the 140 ms between FormalNetem's
// shortest and longest delay, and one packet.
var formalJBArgs = []string{"--jb-init=160", "--jb-min-pre=160", "--jb-discard=0"}

// jbArgs are the jitter buffer options of the UAs of a run of su.
func (su setup) jbArgs() []string {
	if su.formalJB {
		return formalJBArgs
	}
	return jbArgs
}

// reofferID is the step in which the caller sends the re-INVITE to refuse.
const reofferID = "reoffer"

// rollbackCall is how long that call lasts: some 20 s of media after the
// refusal.
const rollbackCall = 30 * time.Second

// timerCall is how long M15-P2's call lasts, more than the 10 minutes it
// needs. pjsua refreshes every 45 s, so it ends between two refreshes.
const timerCall = 11 * time.Minute

// uaArgs returns pjsua's argv of the caller and the callee of call c on t
// with setup su.
func uaArgs(t topology.Topology, c g0a.Call, su setup) (caller, callee []string, err error) {
	if callee, err = g0a.CalleeArgs(t, c); err != nil {
		return nil, nil, err
	}
	if su.nat != nil {
		t = g0a.WithUA(t, su.inner)
	}
	caller, _ = g0a.CallerArgs(t, c)
	// The caller's last argument is the URI it calls.
	caller = slices.Insert(caller, len(caller)-1, su.jbArgs()...)
	callee = append(callee, su.jbArgs()...)
	caller, callee = slices.Concat(su.srtp, caller), slices.Concat(su.srtp, callee)
	if su.noAutoRec {
		callee = slices.DeleteFunc(callee, func(a string) bool { return a == "--auto-rec" })
	}
	if su.calleeEnds {
		length := func(a string) bool { return strings.HasPrefix(a, "--duration=") }
		i, j := slices.IndexFunc(caller, length), slices.IndexFunc(callee, length)
		caller[i], callee[j] = callee[j], caller[i]
	}
	if su.timers {
		caller, callee = g0a.TimerArgs(caller), g0a.TimerArgs(callee)
	}
	return caller, callee, nil
}
