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

package baseline

import (
	"slices"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Premise is a fact a run declared void or injection-invalid must show
// before the analyzer's reasons are compared with the declared ones.
type Premise string

const (
	// PremiseCapture: every capture point is complete where needed.
	PremiseCapture Premise = "capture-complete"
	// PremiseCaptureByMarkers: the same, with the markers before and after
	// in place of control traffic, for a wrong advertised IP.
	PremiseCaptureByMarkers Premise = "capture-complete-by-markers"
	// PremisePidwatchRunning: pidwatch saw the relay run all through the
	// call, and the runtime saw no exit.
	PremisePidwatchRunning Premise = "pidwatch-running"
	// PremisePidwatchExit: pidwatch saw the relay exit before the BYE of
	// the call the stop cuts.
	PremisePidwatchExit Premise = "pidwatch-exit"
	// PremiseBothLoads: both rules of T5 port-block loaded.
	PremiseBothLoads Premise = "both-loads"
	// PremisePreBlockLoad: the rule at 3 s loaded.
	PremisePreBlockLoad Premise = "pre-block-load"
	// PremisePreBlockCounter: the counter of the rule at 3 s went up.
	PremisePreBlockCounter Premise = "pre-block-counter"
	// PremiseWrapperKill: the wrapper log has the kill.
	PremiseWrapperKill Premise = "wrapper-kill"
	// PremiseNoFrames: the WAV has no frames.
	PremiseNoFrames Premise = "no-frames"
	// PremiseStopAndCont: the wrapper log has both STOP and CONT.
	PremiseStopAndCont Premise = "stop-and-cont"
	// PremisePauseInCheck: the pause is in the span the anchors check.
	PremisePauseInCheck Premise = "pause-in-check"
)

var (
	declaredFail runjson.Declared = "fail"
	g0aOnly                       = []runjson.Environment{"g0a-podman", "g0a-docker"}
	envOnly                       = Policy{EnvOnly: true}
	negatives                     = []judge.Kind{judge.NegativeArrival, judge.NegativeAudio}
	// queried are the cases whose runs need a no transcoding judgment, but
	// for a wrong advertised IP, whose media never reach the relay.
	queried = []string{"M01", "crosstalk", "M20", "T2"}
)

func reasonKeys(k ...judge.Key) []judge.Key { return k }

func withCapture(p ...Premise) []Premise { return append([]Premise{PremiseCapture}, p...) }

// table holds the items of the G0 baseline, one per case and
// variant. G0b runs neither T2 nor T9.
var table = []Item{
	{CaseID: "M01", Declared: "pass"},
	{CaseID: "crosstalk", Variant: "different-relay", Declared: "pass"},
	{CaseID: "crosstalk", Variant: "same-relay", Declared: "pass"},
	{CaseID: "M20", Variant: "port-block", Declared: "negative"},
	{CaseID: "M20", Variant: "stop-relay", Declared: "negative"},
	{CaseID: "M20", Variant: "wrong-advertised-ip", Declared: "negative"},
	{CaseID: "selftest", Variant: "1", Declared: declaredFail, Checks: []judge.Kind{judge.SDP, judge.Packets}},
	{CaseID: "selftest", Variant: "2", Declared: declaredFail, Checks: []judge.Kind{judge.SDP}},
	{CaseID: "selftest", Variant: "3", Declared: declaredFail, Checks: []judge.Kind{judge.OwnFrequency}},
	{CaseID: "selftest", Variant: "4a", Declared: declaredFail, Checks: []judge.Kind{judge.Crosstalk}},
	{CaseID: "selftest", Variant: "4b", Declared: declaredFail, Checks: []judge.Kind{judge.Packets}},
	{CaseID: "selftest", Variant: "5", Declared: declaredFail, Checks: []judge.Kind{judge.NoTranscoding}},
	{CaseID: "T1", Variant: "0ms", Declared: "condition"},
	{CaseID: "T1", Variant: "200ms", Declared: "condition"},
	{CaseID: "T1", Variant: "2000ms", Declared: "condition"},
	{CaseID: "T2", Envs: g0aOnly, Declared: "condition"},
	{CaseID: "T3", Variant: "no-stop", Declared: "injection-invalid", Rerun: envOnly,
		DeclaredReasons: reasonKeys(judge.ObservationInjectionEvent), Premises: withCapture(PremisePidwatchRunning)},
	{CaseID: "T3", Variant: "late-stop", Declared: "injection-invalid", Rerun: envOnly,
		DeclaredReasons: reasonKeys(judge.ObservationNegativeWindowCells), Premises: withCapture(PremisePidwatchExit)},
	{CaseID: "T4", Declared: "injection-invalid", Rerun: envOnly,
		DeclaredReasons: reasonKeys(judge.ObservationNegativeWindowCells), Premises: withCapture(PremisePidwatchExit)},
	{CaseID: "T5", Variant: "port-block", Declared: "injection-invalid", Rerun: envOnly,
		DeclaredReasons: reasonKeys(judge.ObservationPreInjectionCells, judge.ObservationNFTCounter),
		Premises:        withCapture(PremiseBothLoads, PremisePreBlockCounter)},
	{CaseID: "T5", Variant: "stop-relay", Declared: "injection-invalid", Rerun: envOnly,
		DeclaredReasons: reasonKeys(judge.ObservationPreInjectionCells),
		Premises:        withCapture(PremisePreBlockLoad, PremisePreBlockCounter, PremisePidwatchExit)},
	{CaseID: "T6", Variant: "kill", Declared: "void", Rerun: envOnly,
		DeclaredReasons: reasonKeys(judge.DerivationWAVStructure), Premises: withCapture(PremiseWrapperKill)},
	{CaseID: "T6", Variant: "no-auto-rec", Declared: "void", Rerun: envOnly,
		DeclaredReasons: reasonKeys(judge.ObservationW0Log), Premises: withCapture(PremiseNoFrames)},
	{CaseID: "T6", Variant: "wrong-ip-no-auto-rec", Declared: "void", Rerun: envOnly,
		DeclaredReasons: reasonKeys(judge.ObservationW0Log), Premises: []Premise{PremiseCaptureByMarkers, PremiseNoFrames}},
	{CaseID: "T7", Declared: declaredFail, Checks: negatives},
	{CaseID: "T8", Variant: "1.5s", Declared: "void", Rerun: envOnly,
		DeclaredReasons: reasonKeys(judge.ToleranceRecordingLength), Premises: withCapture(PremiseStopAndCont)},
	{CaseID: "T8", Variant: "400ms", Declared: "void", Rerun: Policy{EnvOnly: true, Pauses: 3},
		DeclaredReasons: reasonKeys(judge.ToleranceAnchorGap), Premises: withCapture(PremiseStopAndCont, PremisePauseInCheck)},
	{CaseID: "T9", Envs: g0aOnly, Declared: declaredFail, Checks: negatives},
}

// natTable holds G4's NAT items. They run and are judged as G0a items,
// on podman only, and are no part of the G0 baseline.
var natTable = []Item{
	{CaseID: "N01", Variant: "preserve", Envs: []runjson.Environment{"g0a-podman"}, Declared: "pass"},
	{CaseID: "N02", Variant: "rewrite", Envs: []runjson.Environment{"g0a-podman"}, Declared: "pass"},
}

// forkTable holds G4's fork item X01: a call Kamailio forks to two UAs
// in the lab, in variant first answered by the callee, in second by the
// fork's UA. It is no part of the G0 baseline.
var forkTable = []Item{
	{CaseID: "X01", Variant: "first", Envs: []runjson.Environment{"g0b"}, Declared: "pass"},
	{CaseID: "X01", Variant: "second", Envs: []runjson.Environment{"g0b"}, Declared: "pass"},
}

// labTable holds the lab items that run only formally, in environment lab,
// so runjson has no G0 item of them: M04, the calls that a relay's added
// block must not disturb, M16, M17 and NG05, a call whose first relay ends
// before it answers the offer, M10, a call through a relay and a second one
// that it refuses as it drains, M11, a call offered to a relay as it closes
// its admission, NG11, a call that its first relay still has to delete as it
// drains, the NAT cases, calls through the lab's NAT, in return-dropped one
// that drops the RTP to the caller, and calls over SRTP on the G2 path,
// F05's with SDES keys, M01-DTLS's with DTLS and those of M19 and NG15 with
// DTLS and a re-INVITE that the callee refuses.
var labTable = []Item{
	{CaseID: "M04", Variant: "load", Envs: []runjson.Environment{"g0b"}, Declared: "pass"},
	{CaseID: "M04", Variant: "main", Envs: []runjson.Environment{"g0b"}, Declared: "pass"},
	{CaseID: "M04", Variant: "worker-b", Envs: []runjson.Environment{"g0b"}, Declared: "pass"},
	{CaseID: "M10", Variant: "planned", Envs: []runjson.Environment{"g0b"}, Declared: "pass"},
	{CaseID: "M10", Variant: "sigterm", Envs: []runjson.Environment{"g0b"}, Declared: "pass"},
	{CaseID: "M11", Envs: []runjson.Environment{"g0b"}, Declared: "pass"},
	{CaseID: "M16", Envs: []runjson.Environment{"g0b"}, Declared: "pass"},
	{CaseID: "M17", Variant: "replaced", Envs: []runjson.Environment{"g0b"}, Declared: "pass"},
	{CaseID: "M01-DTLS", Envs: []runjson.Environment{"g0b"}, Declared: "pass"},
	{CaseID: "M19", Variant: "dtls", Envs: []runjson.Environment{"g0b"}, Declared: "pass"},
	{CaseID: "N01", Variant: "preserve", Envs: []runjson.Environment{"g0b"}, Declared: "pass"},
	{CaseID: "N02", Variant: "rewrite", Envs: []runjson.Environment{"g0b"}, Declared: "pass"},
	{CaseID: "N02", Variant: "return-dropped", Envs: []runjson.Environment{"g0b"}, Declared: "negative"},
	{CaseID: "NG05", Envs: []runjson.Environment{"g0b"}, Declared: "pass"},
	{CaseID: "NG11", Variant: "delete-delay", Envs: []runjson.Environment{"g0b"}, Declared: "pass"},
	{CaseID: "NG11", Variant: "tombstone", Envs: []runjson.Environment{"g0b"}, Declared: "pass"},
	{CaseID: "NG15", Variant: "dtls", Envs: []runjson.Environment{"g0b"}, Declared: "pass"},
	{CaseID: "F05", Variant: "replay", Envs: []runjson.Environment{"g0b"}, Declared: "pass"},
	{CaseID: "F05", Variant: "wrong-key", Envs: []runjson.Environment{"g0b"}, Declared: "pass"},
}

// timerTable holds G4's session timer item M15-P2: a long call in the lab
// whose UAs refresh the session, in variant update by UPDATE. It is no
// part of the G0 baseline.
var timerTable = []Item{
	{CaseID: "M15-P2", Variant: "update", Envs: []runjson.Environment{"g0b"}, Declared: "pass"},
}

// Find returns the item of caseID and variant that runs in env: one of
// Items(env), a NAT item, a fork item, a lab item or a session timer item.
func Find(env runjson.Environment, caseID, variant string) (Item, bool) {
	items := slices.Concat(Items(env), natTable, forkTable, labTable, timerTable)
	i := slices.IndexFunc(items, func(it Item) bool {
		return it.CaseID == caseID && it.Variant == variant && (it.Envs == nil || slices.Contains(it.Envs, env))
	})
	if i < 0 {
		return Item{}, false
	}
	return items[i], true
}

// Items returns the items of the G0 baseline that run in env.
func Items(env runjson.Environment) []Item {
	var items []Item
	for _, it := range table {
		if it.Envs == nil || slices.Contains(it.Envs, env) {
			it.Query = slices.Contains(queried, it.CaseID) && it.Variant != "wrong-advertised-ip"
			items = append(items, it)
		}
	}
	return items
}
