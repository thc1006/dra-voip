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

package g3

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// M07 judges Kamailio's restart while a call runs on the lab.
// m07-precondition holds when Kamailio kept its one Pod, and so its
// database, and a Pod that is Ready has restarted containers, by the
// variant's signal. m07-ready holds when the Pod was Ready again in
// time, and m07-call-kept when the call did not end early after the
// kill. m07-dialogs-kept holds when each dialog is listed after the
// restart with the same dra variable, which starts with its set, Claim
// UID and epoch, m07-media-unaffected when the call was not affected,
// as D08's, and m07-delete-after when its relay got its delete after
// the restart and its BYE. A delete between the kill and the BYE fails
// that, whatever else is void. A caller's BYE after the restart which got
// no 200 fails all three, unless the callee did not answer it. They are
// otherwise void unless the kill and the restart, and for
// m07-dialogs-kept that listing, came within the call, by evidence that
// can be used, but what a UA heard counts as for D08. A run with a call
// through each relay is judged so for each, and holds when both do.
// m07-oracle then holds when the oracle's judgment of that run does.
//
// In every variant SIPp places calls once the old process is gone.
// m07-new-call holds when one completed, whose time the driver
// recorded, and m07-oracle-call when the oracle call after that, and
// after the calls that ran at the kill, is ok and passes the oracle.
// The new-* variants kill Kamailio with no call running.
// api-sigkill does that with the API server stopped until SIPp's calls got
// 503, and m07-refused fails when one completed before.
//
// The ringing-* and bye-* variants kill it while the callee holds its 200
// to the INVITE or the BYE, which it sends once the Pod is Ready.
// m07-ringing-dropped fails when the caller got a 2xx, as the restarted
// Kamailio does not know the call, and m07-bye-delete when relay-1 got no
// delete after the BYE.
//
// In the ack-* variants the caller holds its ACK of the 200 until then, and
// ends the call with a BYE. m07-ack-relayed fails when the callee got no
// ACK, and m07-delete-after when the BYE got no 200, or when relay-1 got a
// delete before the BYE or none after it.
//
// These variants also have m07-dialogs-kept, of every dialog listed before
// the restart, which for bye-* is before the BYE. It notes a call that was
// not yet answered, and so not written, and one that ended by that BYE.
func M07(dir string) ([]g1.Observation, error) {
	// The marks that could be read may still show a failure.
	at, unmarked := marks(filepath.Join(dir, "marks.tsv"))
	pre, ready := kamailioBack(dir, at, unmarked == nil)
	obs := []g1.Observation{g1.NewObservation("m07-precondition", nil, pre), ready}
	kind, _, ok := strings.Cut(filepath.Base(dir), "-")
	if !ok {
		kept, err := keptCalls(dir, at)
		return slices.Concat(obs, kept, newCall(dir, "after", at)), errors.Join(unmarked, err)
	}
	obs = append(obs, variantDialogs(dir, kind))
	switch kind {
	case "ringing", "bye":
		obs = append(obs, heldCall(dir, at, kind == "bye"))
	case "ack":
		obs = append(obs, heldACK(dir, at)...)
	case "api":
		obs = append(obs, refusedUntil(dir, at))
	}
	return append(obs, newCall(dir, "call", at)...), unmarked
}

// keptCalls judges the calls that ran at the kill, in dir's call.
func keptCalls(dir string, at map[string]time.Time) ([]g1.Observation, error) {
	var call runjson.Run
	if err := readJSON(filepath.Join(dir, "call", "run.json"), &call); err != nil {
		return nil, err
	}
	if call.CaseID != "crosstalk" {
		return keptCall(dir, at, call, "", m07Call), nil
	}
	oracle := byOracle("m07-oracle", call)
	// The recorded length has the time for g0run's tries of the second call.
	c, err := g0a.ReadCall(filepath.Join(dir, "call"))
	if err != nil {
		return []g1.Observation{oracle}, err
	}
	calls, err := twoCalls(filepath.Join(dir, "call"), call, c.Duration)
	if err != nil {
		return []g1.Observation{oracle}, err
	}
	both := keptCall(dir, at, calls[0], calls[0].Resolved.CallIDs[0], c.Duration)
	for i, o := range keptCall(dir, at, calls[1], calls[1].Resolved.CallIDs[0], c.Duration) {
		if both[i].Result == "holds" || o.Result == "fail" {
			both[i].Result = o.Result
		}
		both[i].Reasons = append(both[i].Reasons, o.Reasons...)
	}
	return append([]g1.Observation{oracle}, both...), nil
}

// byOracle is an observation of kind by what g0run judge wrote to run.
func byOracle(kind string, run runjson.Run) g1.Observation {
	switch o := run.Outcome; {
	case judgmentFailed(run):
		return g1.NewObservation(kind, []string{fmt.Sprintf("the oracle failed the run: %q", o.Reasons)}, nil)
	case o == nil:
		return g1.NewObservation(kind, nil, []string{"g0run judge did not judge the run"})
	case !o.Holds:
		return g1.NewObservation(kind, nil, []string{fmt.Sprintf("the oracle's judgment of the run does not hold, but none that counts failed: %q", o.Reasons)})
	}
	return g1.NewObservation(kind, nil, nil)
}

// keptCall judges the call that ran at the kill for length: m07-call-kept,
// m07-dialogs-kept of its dialog id, or of each when that is empty,
// m07-media-unaffected and m07-delete-after.
func keptCall(dir string, at map[string]time.Time, call runjson.Run, id string, length time.Duration) []g1.Observation {
	// The run's own check fails too when Kamailio ended the call or the BYE
	// got no 200.
	waited := call
	waited.Smoke = slices.DeleteFunc(slices.Clone(call.Smoke), waitedOut)
	// The call ends with its BYE: a delete before it is Kamailio's fault,
	// and from it on Kamailio lists the dialog without its variables.
	bye := firstBYE(call)
	unshown := append(untilEnd(waited, bye, at, "kill"), pjsuaFailed(call)...)
	obs := []g1.Observation{m07CallKept(call, length, at["kill"], unshown)}
	// A BYE sent before Kamailio was Ready again says nothing about its
	// dialogs.
	var lost []string
	if ready, ok := at["ready"]; ok && bye.After(ready) && len(unshown) == 0 {
		lost = byeLost(call)
	}
	if len(lost) > 0 {
		call = waited
	}
	early := earlyDelete(call, at["kill"], bye)
	unlisted, voids := untilEnd(call, bye, at, "kill", "ready", "listed"), untilEnd(call, bye, at, "kill", "ready")
	if len(unlisted) > 0 {
		obs = append(obs, g1.NewObservation("m07-dialogs-kept", lost, unlisted))
	} else {
		obs = append(obs, dialogsKept(dir, id, lost))
	}
	// Evidence that cannot be used is lossless's to judge.
	media := lossless("m07-media-unaffected", call)
	if answer, _ := callTimes(call); len(outside(answer, bye, at, "kill", "ready")) > 0 {
		media = g1.NewObservation(media.Kind, lost, voids)
	}
	if len(voids) > 0 {
		return append(obs, media, g1.NewObservation("m07-delete-after", append(early, lost...), voids))
	}
	return append(obs, media, deleteAfter(call, bye, append(early, lost...)))
}

// m07Call is the length that m07lab.sh asks for the oracle calls at the
// kill, and m07OracleCall that of the one after it. g0run makes two calls
// longer, for its tries of the second.
const (
	m07Call       = 120 * time.Second
	m07OracleCall = 20 * time.Second
)

// m07CallKept judges m07-call-kept: the call that ran at the kill lasted its
// length, but for 10 s. voids are why the call's evidence cannot show
// that. An early BYE fails it beside them, unless g0run or a UA that
// failed may have ended the call.
func m07CallKept(call runjson.Run, length time.Duration, kill time.Time, voids []string) g1.Observation {
	var fails []string
	bye := firstBYE(call)
	i := slices.IndexFunc(call.NGRequests, func(n runjson.NGRequest) bool { return n.Command == "answer" })
	ran := slices.ContainsFunc(call.Smoke, func(c runjson.SmokeCheck) bool { return c.Name == "run" && !callBroke(c) })
	if i >= 0 && kill.After(call.NGRequests[i].At) && bye.After(kill) && ran && len(pjsuaFailed(call)) == 0 {
		if lasted := bye.Sub(call.NGRequests[i].At); lasted < length-10*time.Second {
			fails = []string{fmt.Sprintf("the call ended %s after its answer, not %s, with the kill at %s", lasted, length, kill)}
		}
	}
	return g1.NewObservation("m07-call-kept", fails, voids)
}

// noBYE is the start of the error of g0run's run check when it waited in
// vain for the 200 to the caller's BYE. byeWait matches that error alone,
// and waitFirst also one that has the errors of later steps behind it,
// which come after the call's end.
const noBYE = `^execution/call: \S+ got no 200 for the BYE: not within [0-9a-z.]+`

var byeWait, waitFirst = regexp.MustCompile(noBYE + `$`), regexp.MustCompile(noBYE + `(; execution/|$)`)

// callBroke reports whether c, the run's own check, has another error of
// the call step: g0run may then have ended the call itself.
func callBroke(c runjson.SmokeCheck) bool {
	return !c.OK && strings.Contains(c.Error, "execution/call: ") && !waitFirst.MatchString(c.Error)
}

// waitedOut reports whether c is the run's own check, failed by that wait
// alone. Any other failure may mean that g0run ended the call itself.
func waitedOut(c runjson.SmokeCheck) bool {
	return !c.OK && c.Name == "run" && byeWait.MatchString(c.Error)
}

// pjsuaFailed says which UAs' pjsua failed in call.
func pjsuaFailed(call runjson.Run) (failed []string) {
	for _, c := range call.Smoke {
		if !c.OK && named(c, "pjsua exit", "pjsua destroyed") {
			failed = append(failed, smokeFailed(c))
		}
	}
	return failed
}

// byeLost says when the caller sent its BYE and got no 200 for it, and not
// because the callee did not answer.
func byeLost(call runjson.Run) (lost []string) {
	for _, c := range call.Smoke {
		if !c.OK && c.Name == "sip bye answered" && strings.HasPrefix(c.Error, "no 200 ") {
			lost = append(lost, smokeFailed(c))
		}
	}
	return lost
}

// newCalls is new-call.json: how many calls SIPp placed and when its
// statistics first had a completed one, in seconds since the epoch.
type newCalls struct {
	Placed         int
	FirstCompleted *float64
	Ended          bool // SIPp or its UAS, before the driver stopped the calls
}

func readNewCall(dir string) (c newCalls, err error) {
	return c, readJSON(filepath.Join(dir, "new-call.json"), &c)
}

// gateShut is SIPp's error for a call that g2.cfg refused while its gate
// was shut, with its time.
var gateShut = regexp.MustCompile(`(?m)\t([0-9]+\.[0-9]+): Aborting call .* received 'SIP/2\.0 503 Not Ready`)

// refusedUntil judges m07-refused: no call completed before the API server was
// started again, and SIPp's errors, which the driver copied before that,
// have a refusal by the restarted Kamailio.
func refusedUntil(dir string, at map[string]time.Time) g1.Observation {
	const kind = "m07-refused"
	down, up := at["api-down"], at["api-up"]
	if down.IsZero() || !at["kill"].After(down) || !up.After(at["kill"]) {
		return g1.NewObservation(kind, nil, []string{"marks.tsv has no kill while the API server was stopped"})
	}
	c, err := readNewCall(dir)
	if err != nil {
		return g1.NewObservation(kind, nil, []string{err.Error()})
	}
	if c.FirstCompleted != nil {
		if first := time.UnixMicro(int64(*c.FirstCompleted * 1e6)); first.Before(up) {
			return g1.NewObservation(kind, []string{fmt.Sprintf("a call completed by %s, before the API server's start at %s", first.UTC(), up)}, nil)
		}
	}
	if c.Ended {
		return g1.NewObservation(kind, nil, []string{"SIPp or its UAS ended early"})
	}
	b, err := os.ReadFile(filepath.Join(dir, "uac-new.err"))
	if err != nil {
		return g1.NewObservation(kind, nil, []string{err.Error()})
	}
	for _, m := range gateShut.FindAllSubmatch(b, -1) {
		if sec, err := strconv.ParseFloat(string(m[1]), 64); err == nil && time.UnixMicro(int64(sec*1e6)).After(at["kill"]) {
			return g1.NewObservation(kind, nil, nil)
		}
	}
	return g1.NewObservation(kind, nil, []string{"no call got 503 Not Ready before the API server's start"})
}

// newCall judges m07-new-call, and m07-oracle-call by the run of the oracle
// call in dir's call.
func newCall(dir, call string, at map[string]time.Time) []g1.Observation {
	c, err := readNewCall(dir)
	var fails, voids []string
	switch {
	case err != nil:
		voids = []string{err.Error()}
	case c.Placed == 0:
		voids = []string{"SIPp placed no call"}
	case c.FirstCompleted == nil && c.Ended:
		voids = []string{"no call completed, and SIPp or its UAS ended early"}
	case c.FirstCompleted == nil:
		fails = []string{fmt.Sprintf("none of SIPp's %d calls completed", c.Placed)}
	}
	return []g1.Observation{g1.NewObservation("m07-new-call", fails, voids), m07OracleAfter(filepath.Join(dir, call), at)}
}

// m07OracleAfter judges m07-oracle-call: the call's run in dir is ok, the
// oracle's judgment of it holds, and none of its smoke checks failed. It
// then notes when the call was answered, counted from the kill. The driver
// places it only once Kamailio's Pod is Ready again.
func m07OracleAfter(dir string, at map[string]time.Time) g1.Observation {
	if _, ok := at["ready"]; !ok {
		return g1.NewObservation("m07-oracle-call", nil, []string{"no oracle call without a Ready Kamailio"})
	}
	o := callOK("m07-oracle-call", dir)
	// callOK has the error of a run.json that cannot be used.
	run, _ := decodeCall(filepath.Join(dir, "run.json"))
	all := []g1.Observation{o, byOracle("m07-oracle-call", run), smokeOK("m07-oracle-call", dir)}
	for _, worst := range []runjson.JudgmentResult{"fail", "void"} {
		if i := slices.IndexFunc(all, func(o g1.Observation) bool { return o.Result == worst }); i >= 0 {
			return all[i]
		}
	}
	answer, _ := callTimes(run)
	if !answer.After(at["ready"]) || at["kill"].IsZero() {
		return g1.NewObservation("m07-oracle-call", nil, []string{"the oracle call's answer after Ready, or the kill, has no time"})
	}
	o.Reasons = append(o.Reasons, runjson.Reason(fmt.Sprintf("content/m07-oracle-call: its relay answered %.1f s after the kill", answer.Sub(at["kill"]).Seconds())))
	return o
}

// analyzeCall is the analysis of a call; tests replace it.
var analyzeCall = g0a.Analyze

// smokeOK is an observation of kind that holds when no smoke check of the
// call in dir, a run of g0run's item M01, failed. g0run makes these only
// for a run without an item. The tone of a UA without a good recording is
// not looked at.
func smokeOK(kind, dir string) g1.Observation {
	var t topology.Topology
	if err := readJSON(filepath.Join(dir, "topology.json"), &t); err != nil {
		return g1.NewObservation(kind, nil, []string{err.Error()})
	}
	checks := analyzeCall(dir, t, g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: m07OracleCall})
	smoke := g0a.SmokeChecks(checks)
	heard := slices.DeleteFunc(slices.Clone(smoke), func(c runjson.SmokeCheck) bool {
		ua, ok := strings.CutSuffix(c.Name, " tone")
		return ok && slices.ContainsFunc(smoke, func(r runjson.SmokeCheck) bool { return r.Name == ua+" recording" && !r.OK })
	})
	fails, voids := judgeSmoke(runjson.Run{Smoke: heard})
	return g1.NewObservation(kind, fails, voids)
}

// heldCall judges the call whose callee held its 200 to the INVITE, or
// with bye to the BYE, from before the kill until Kamailio was Ready again,
// by what the UAs and relay-1 logged.
func heldCall(dir string, at map[string]time.Time, bye bool) g1.Observation {
	kind, method := "m07-ringing-dropped", "INVITE"
	if bye {
		kind, method = "m07-bye-delete", "BYE"
	}
	aBefore, aAfter, aErr := sipSince(dir, "ua-a")
	bBefore, bAfter, bErr := sipSince(dir, "ua-b")
	var fails, voids []string
	for _, err := range []error{aErr, bErr} {
		if err != nil {
			voids = append(voids, err.Error())
		}
	}
	got := func(l sip.SIPLine) bool { return !l.Sent && l.Method == method && l.Status/100 == 2 }
	sent := func(l sip.SIPLine) bool { return l.Sent && l.Method == method && l.Status/100 == 2 }
	kill, ready := at["kill"], at["ready"]
	asked := func(l sip.SIPLine) bool { return !l.Sent && l.Method == method && l.Status == 0 && l.At.Before(kill) }
	early := func(l sip.SIPLine) bool { return (sent(l) || got(l)) && !l.At.After(kill) }
	if !slices.ContainsFunc(bBefore, asked) || slices.ContainsFunc(bBefore, sent) || slices.ContainsFunc(aBefore, got) ||
		slices.ContainsFunc(bAfter, early) || slices.ContainsFunc(aAfter, early) {
		return g1.NewObservation(kind, nil, append(voids, "the call did not wait for the callee's 200 to the "+method+" at the kill"))
	}
	answered := slices.IndexFunc(bAfter, func(l sip.SIPLine) bool { return sent(l) && !ready.IsZero() && l.At.After(ready) })
	if answered < 0 {
		voids = append(voids, "the callee sent no 200 to the "+method+" once Kamailio was Ready again")
	}
	if bye {
		_, deleted, err := heldDeletes(dir)
		if err != nil {
			voids = append(voids, err.Error())
		} else if !deleted {
			fails = []string{"relay-1 got no delete of the call after its BYE"}
		}
		return g1.NewObservation(kind, fails, voids)
	}
	if i := slices.IndexFunc(aAfter, got); i >= 0 {
		fails = []string{fmt.Sprintf("the caller got %q at %s, after the kill", aAfter[i].Start, aAfter[i].At)}
	} else if answered >= 0 && (len(aAfter) == 0 || aAfter[len(aAfter)-1].At.Before(bAfter[answered].At.Add(5*time.Second))) {
		voids = append(voids, "the caller's log does not go on for 5 s after the callee's 200")
	}
	return g1.NewObservation(kind, fails, voids)
}

// sipSince reads ua's SIP log up to the driver's last copy of it before
// the kill, and what came after that.
func sipSince(dir, ua string) (before, after []sip.SIPLine, err error) {
	before, err = sip.ReadSIPLog(filepath.Join(dir, ua+"-before.log"))
	all, aerr := sip.ReadSIPLog(filepath.Join(dir, "held", ua, "out", "sip.log"))
	err = errors.Join(err, aerr)
	if len(all) < len(before) || !slices.Equal(all[:len(before)], before) {
		return before, nil, errors.Join(err, fmt.Errorf("%s's SIP log does not go on from its copy before the kill", ua))
	}
	return before, all[len(before):], err
}

// heldNG matches the held call's commands in the log of its RTPengine.
var heldNG = regexp.MustCompile(`: \[m07-held[^]]*\]: \[control\] Received command '(offer|delete)'`)

// noACK is g2.cfg's noack_timeout: Kamailio ends a call whose 200 gets no
// ACK for longer.
const noACK = 60 * time.Second

// heldACK judges m07-ack-relayed and m07-delete-after of the call whose
// caller held its ACK of the 200 from before the kill until Kamailio was
// Ready again, and then sent its BYE.
func heldACK(dir string, at map[string]time.Time) []g1.Observation {
	aBefore, aAfter, aErr := sipSince(dir, "ua-a")
	bBefore, bAfter, bErr := sipSince(dir, "ua-b")
	kill, ready := at["kill"], at["ready"]
	ack := func(l sip.SIPLine) bool { return l.Method == "ACK" }
	early := func(l sip.SIPLine) bool { return ack(l) && !l.At.After(ready) }
	ok := slices.IndexFunc(aBefore, func(l sip.SIPLine) bool {
		return !l.Sent && l.Method == "INVITE" && l.Status/100 == 2 && l.At.Before(kill)
	})
	sent := slices.IndexFunc(aAfter, ack)
	var unset string
	switch {
	case ok < 0 || ready.IsZero() || slices.ContainsFunc(slices.Concat(aBefore, bBefore), ack) || slices.ContainsFunc(slices.Concat(aAfter, bAfter), early):
		unset = "the call did not wait for the caller's ACK from before the kill until Kamailio was Ready again"
	case sent < 0:
		unset = "the caller sent no ACK once Kamailio was Ready again"
	case aAfter[sent].At.Sub(aBefore[ok].At) > noACK:
		unset = fmt.Sprintf("the caller sent its ACK %s after the 200, and Kamailio waits %s", aAfter[sent].At.Sub(aBefore[ok].At), noACK)
	}
	var cut []string
	for _, err := range []error{aErr, bErr} {
		if err != nil {
			cut = append(cut, err.Error())
		}
	}
	if unset != "" {
		cut = append(cut, unset)
		return []g1.Observation{g1.NewObservation("m07-ack-relayed", nil, cut), g1.NewObservation("m07-delete-after", nil, cut)}
	}
	var lost, deletes []string
	unheard := slices.Clone(cut)
	if !slices.ContainsFunc(bAfter, ack) {
		// The callee's log shows that only if it goes on after the ACK.
		if len(bAfter) > 0 && bAfter[len(bAfter)-1].At.After(aAfter[sent].At.Add(5*time.Second)) && bErr == nil {
			lost = []string{fmt.Sprintf("the callee got no ACK, which the caller sent at %s", aAfter[sent].At)}
		} else {
			unheard = append(unheard, "the callee's log does not go on for 5 s after the caller's ACK")
		}
	}
	before, after, err := heldDeletes(dir)
	if before {
		deletes = append(deletes, "relay-1 got a delete of the call before its BYE")
	}
	hungUp := slices.IndexFunc(aAfter, func(l sip.SIPLine) bool { return l.Sent && l.Method == "BYE" && l.Status == 0 })
	if hungUp < 0 || !aAfter[hungUp].At.Before(at["logged"]) {
		// One that sipcase's end made the caller send does not count.
		return []g1.Observation{g1.NewObservation("m07-ack-relayed", lost, unheard),
			g1.NewObservation("m07-delete-after", deletes, append(cut, "the caller sent no BYE before the last copy of relay-1's log"))}
	}
	fails, voids := byeAnswered(aAfter[hungUp:], bAfter, aErr, bErr)
	deletes, cut = append(deletes, fails...), append(cut, voids...)
	switch waited := at["logged"].Sub(aAfter[hungUp].At); {
	case err != nil:
		cut = append(cut, err.Error())
	case !after && waited < deleteWait:
		cut = append(cut, fmt.Sprintf("the last copy of relay-1's log came %s after the BYE and has no delete", waited))
	case !after:
		deletes = append(deletes, "relay-1 got no delete of the call after its BYE")
	}
	return []g1.Observation{g1.NewObservation("m07-ack-relayed", lost, unheard), g1.NewObservation("m07-delete-after", deletes, cut)}
}

// deleteWait is how long after the BYE relay-1's log must go on to show that
// no delete came. The driver waits 60 s for one.
const deleteWait = 30 * time.Second

// byeAnswered judges by the UAs' logs, the caller's from its BYE on, that
// Kamailio relayed the BYE and its 200. aErr and bErr are why a log cannot be
// used whole. A callee that got the BYE and did not answer it leaves that
// void, also when the caller then got Kamailio's 408.
func byeAnswered(caller, callee []sip.SIPLine, aErr, bErr error) (fails, voids []string) {
	i := slices.IndexFunc(caller, func(l sip.SIPLine) bool { return !l.Sent && l.Method == "BYE" && l.Status >= 200 })
	got := slices.ContainsFunc(callee, func(l sip.SIPLine) bool { return !l.Sent && l.Method == "BYE" && l.Status == 0 })
	answered := slices.ContainsFunc(callee, func(l sip.SIPLine) bool { return l.Sent && l.Method == "BYE" && l.Status/100 == 2 })
	switch {
	case i >= 0 && caller[i].Status/100 == 2:
	case i >= 0 && caller[i].Status != 408:
		fails = []string{fmt.Sprintf("the caller's BYE got a %d", caller[i].Status)}
	case i < 0 && (aErr != nil || !caller[len(caller)-1].At.After(caller[0].At.Add(5*time.Second))):
		voids = []string{"the caller's log does not show for 5 s that its BYE got no 200"}
	case !answered && bErr != nil:
		voids = []string{"the callee's log does not show whether it answered the BYE"}
	case !answered && got:
		voids = []string{"the callee did not answer the BYE"}
	default:
		fails = []string{"the caller's BYE got no 200"}
	}
	return fails, voids
}

// heldDeletes reports whether relay-1 got a delete of the held call before
// the driver's copy of its log from before the BYE, and after it. The driver
// ends a log that it read whole with "# end".
func heldDeletes(dir string) (before, after bool, err error) {
	first, err := os.ReadFile(filepath.Join(dir, "relay-1-before.log"))
	if err != nil {
		return false, false, err
	}
	deleted := func(log []byte) bool {
		return slices.ContainsFunc(heldNG.FindAllSubmatch(log, -1), func(m [][]byte) bool { return string(m[1]) == "delete" })
	}
	before = deleted(first)
	all, err := os.ReadFile(filepath.Join(dir, "relay-1-after.log"))
	if err != nil {
		return before, false, err
	}
	log, ended := bytes.CutSuffix(all, []byte("# end\n"))
	rest, ok := bytes.CutPrefix(log, first)
	if !ended || !ok || !heldNG.Match(first) {
		return before, false, errors.New("relay-1's log is cut, or has no offer of the call before its BYE")
	}
	if err := g1.LogCut(log); err != nil {
		return before, false, fmt.Errorf("relay-1's log: %w", err)
	}
	return before, deleted(rest), nil
}

// kamailioBack judges m07-ready from Kamailio's Pods before the kill and
// after the wait, and says why the run does not show a restart in one Pod
// by the signal of its variant, dir's name. A mark that at lacks shows
// nothing unless at is whole.
func kamailioBack(dir string, at map[string]time.Time, whole bool) (pre []string, ready g1.Observation) {
	var before, after corev1.PodList
	var fails, voids []string
	for _, err := range []error{readJSON(filepath.Join(dir, "kamailio-before.json"), &before), readJSON(filepath.Join(dir, "kamailio-after.json"), &after)} {
		if err != nil {
			voids = append(voids, err.Error())
		}
	}
	_, seen := at["ready"]
	switch {
	case len(voids) > 0:
	case len(before.Items) != 1 || len(after.Items) != 1 || before.Items[0].UID != after.Items[0].UID:
		pre = []string{"Kamailio did not keep one Pod"}
	case podReady(after.Items[0]) == corev1.ConditionFalse && seen && restarts(after.Items[0]) > restarts(before.Items[0])+1:
		fails = []string{"Kamailio's containers restarted again and its Pod is not Ready"}
	case podReady(after.Items[0]) == corev1.ConditionFalse && seen:
		voids = []string{"Kamailio's Pod was Ready again and then not"}
	case podReady(after.Items[0]) == corev1.ConditionFalse:
		if whole {
			fails = []string{"Kamailio's Pod was not Ready again after the kill"}
		}
	case restarts(after.Items[0]) <= restarts(before.Items[0]):
		pre = []string{"Kamailio's containers did not restart"}
	}
	signal := filepath.Base(dir)
	signal = signal[strings.LastIndex(signal, "-")+1:]
	if _, ok := at[signal]; !ok && whole {
		pre = append(pre, "the driver did not send "+signal)
	}
	if !seen {
		voids = append(voids, "marks.tsv does not say that Kamailio's Pod was Ready again")
	}
	return pre, g1.NewObservation("m07-ready", fails, voids)
}

// podReady is the status of p's Ready condition, empty when it has none.
func podReady(p corev1.Pod) corev1.ConditionStatus {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status
		}
	}
	return ""
}

// dialogsKept judges m07-dialogs-kept from the two listings in dir, for
// the dialog id alone when that is not empty, and fails with byeLost.
func dialogsKept(dir, id string, byeLost []string) g1.Observation {
	before, err := dialogs(filepath.Join(dir, "dialogs-before.txt"))
	if id != "" {
		maps.DeleteFunc(before, func(other string, _ dialog) bool { return other != id })
	}
	if err == nil && len(before) == 0 {
		err = errors.New("the call has no dialog before the restart")
	}
	if err != nil {
		return g1.NewObservation("m07-dialogs-kept", byeLost, []string{err.Error()})
	}
	return compareDialogs(dir, before, false, byeLost)
}

// variantDialogs judges m07-dialogs-kept of the variants kind-*, by every
// dialog before the restart. The ringing-*, bye-* and ack-* variants have a
// held call.
func variantDialogs(dir, kind string) g1.Observation {
	const held = "m07-held"
	before, err := dialogs(filepath.Join(dir, "dialogs-before.txt"))
	if _, ok := before[held]; err == nil && !ok && slices.Contains([]string{"ringing", "bye", "ack"}, kind) {
		err = errors.New(held + " has no dialog before the restart")
	}
	if err != nil {
		return g1.NewObservation("m07-dialogs-kept", nil, []string{err.Error()})
	}
	return compareDialogs(dir, before, kind == "bye", nil)
}

// compareDialogs judges m07-dialogs-kept: each dialog of before is in the
// listing after the restart in dir with the same dra variable. Kamailio
// writes a dialog at its 200, so one from before that may be gone. With byed
// a BYE came between the listing before and the kill, so the dialog may also
// have ended. The observation notes both, and fails with fails.
func compareDialogs(dir string, before map[string]dialog, byed bool, fails []string) g1.Observation {
	const kind = "m07-dialogs-kept"
	after, err := dialogs(filepath.Join(dir, "dialogs-after.txt"))
	if err != nil {
		return g1.NewObservation(kind, fails, []string{err.Error()})
	}
	var lost, unread []string
	var notes []runjson.Reason
	for _, id := range slices.Sorted(maps.Keys(before)) {
		was := before[id]
		got, ok := after[id]
		if was.dra == "" || was.state == 0 {
			unread = append(unread, id+" has no state or no dra variable before the restart")
		}
		switch {
		case !ok && (was.state == 1 || was.state == 2):
			notes = append(notes, runjson.Reason("content/"+kind+": "+id+" was not yet written at the restart"))
		case byed && got.state == 5:
			notes = append(notes, runjson.Reason("content/"+kind+": "+id+" had ended when the dialogs were listed again"))
		case !ok || was.dra != "" && got.dra != was.dra:
			lost = append(lost, fmt.Sprintf("%s lost or changed (dra %q, after %q)", id, was.dra, got.dra))
		}
	}
	o := g1.NewObservation(kind, append(lost, fails...), unread)
	o.Reasons = append(o.Reasons, notes...)
	return o
}

// deleteAfter judges m07-delete-after: the relay that answered call got
// a delete once its BYE came, which was after the restart. It fails with
// fails too.
func deleteAfter(call runjson.Run, bye time.Time, fails []string) g1.Observation {
	relay, deletes := relayDeletes(call)
	if !slices.ContainsFunc(deletes, func(t time.Time) bool { return !t.Before(bye) }) {
		fails = append(fails, fmt.Sprintf("%q got no delete of the call after its BYE", relay))
	}
	return g1.NewObservation("m07-delete-after", fails, nil)
}

// earlyDelete says when the relay that answered call got a delete after
// kill and before bye, both by the clock of one capture. A capture with a
// failed check may have missed an earlier BYE.
func earlyDelete(call runjson.Run, kill, bye time.Time) (early []string) {
	if kill.IsZero() || len(call.Smoke) == 0 || slices.ContainsFunc(call.Smoke, func(c runjson.SmokeCheck) bool { return !c.OK && strings.HasPrefix(c.Name, "capture ") }) {
		return nil
	}
	relay, deletes := relayDeletes(call)
	for _, t := range deletes {
		if t.After(kill) && t.Before(bye) {
			early = append(early, fmt.Sprintf("%q got a delete at %s, before the call's BYE at %s", relay, t, bye))
		}
	}
	return early
}

// relayDeletes returns the relay that answered call first and when it got
// deletes after that.
func relayDeletes(call runjson.Run) (relay string, deletes []time.Time) {
	for _, n := range call.NGRequests {
		switch {
		case n.Command == "answer" && relay == "":
			relay = n.Relay
		case n.Command == "delete" && n.Relay == relay:
			deletes = append(deletes, n.At)
		}
	}
	return relay, deletes
}

// untilEnd says why marks do not all fall between the call's NG answer
// and end, or why the call's evidence cannot be used.
func untilEnd(call runjson.Run, end time.Time, at map[string]time.Time, marks ...string) []string {
	answer, _ := callTimes(call)
	return append(lostEvidence(call), outside(answer, end, at, marks...)...)
}

// firstBYE is when a capture saw call's first BYE, zero when none did.
func firstBYE(call runjson.Run) (bye time.Time) {
	for _, h := range call.CaptureHealth {
		if e := h.Stop.IntervalEnd; e != nil && (bye.IsZero() || e.Before(bye)) {
			bye = *e
		}
	}
	return bye
}

// A dialog is what kamcmd dlg.list shows of one: its state, which is 1 or 2
// before the 200, 3 until the ACK, then 4, and 5 once it ended, and its dra
// variable, empty when it has none.
type dialog struct {
	state int
	dra   string
}

// dialogs reads kamcmd dlg.list in file, by Call-ID. kamcmd prints an error
// and exits 0. The driver ends the file of a kamcmd that did with "# end".
func dialogs(file string) (map[string]dialog, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(string(b), "# end\n") {
		return nil, fmt.Errorf("%s is empty or cut", file)
	}
	out := map[string]dialog{}
	var id string
	for l := range strings.Lines(string(b)) {
		name, v, _ := strings.Cut(strings.TrimSpace(l), ": ")
		d := out[id]
		switch name {
		case "error":
			return nil, fmt.Errorf("%s: %s", file, strings.TrimSpace(l))
		case "call-id":
			id, d = v, dialog{}
		case "state":
			if d.state, err = strconv.Atoi(v); err != nil {
				return nil, fmt.Errorf("%s: %w", file, err)
			}
		case "dra":
			d.dra = v
		default:
			continue
		}
		out[id] = d
	}
	return out, nil
}
