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

package runjson

import (
	"slices"
	"testing"
	"time"
)

func jdg(r *Run) *Judgment { return &r.Judgments[0] }

// failing makes the first judgment a failure of kind k, and adds its
// reasons to the outcome.
func failing(r *Run, k JudgmentKind, reasons ...Reason) {
	j := jdg(r)
	j.Kind, j.Result, j.Reasons = k, "fail", reasons
	j.MaintenanceSensitive = Sensitive(*j)
	if r.Outcome != nil {
		r.Outcome.Reasons = append(r.Outcome.Reasons, reasons...)
	}
}

func TestJudgmentRefs(t *testing.T) {
	const p = "judgments[0]"
	checkChanges(t, "g0b-baseline", []change{
		{"unknown evidence", func(r *Run) { jdg(r).Evidence[0] = "nowhere" }, p + ".evidence[0]", "nowhere is not a file, capture or injection"},
		{"injection evidence", func(r *Run) { jdg(r).Evidence[0] = r.Injections[0].ID }, "", ""},
		{"unknown direction", func(r *Run) { jdg(r).Direction.To = "ua-c" }, p + ".direction", "not in directions"},
		{"run-wide", func(r *Run) { jdg(r).Direction = nil }, "", ""},
		{"fail without reason", func(r *Run) { failing(r, "packets") }, p + ".reasons", "at least one"},
		{"fail", func(r *Run) { failing(r, "packets", "content/foreign-source: 10.0.0.9:4000") }, "", ""},
		{"kind vibes", func(r *Run) { jdg(r).Kind = "vibes" }, p + ".kind", "not one of"},
		{"path fails", func(r *Run) { failing(r, "path", "content/path-offered: another epoch") }, "", ""},
		{"ng-forward fails", func(r *Run) { failing(r, "ng-forward", "content/ng01-no-dra-keys: dra-relay-epoch sent on") }, "", ""},
		{"fork fails", func(r *Run) { failing(r, "fork", "content/fork: no CANCEL") }, "", ""},
		{"recording-length fails", func(r *Run) { failing(r, "recording-length", "derivation/short: 9 s") }, p + ".result", "cannot fail"},
		{"timing fails", func(r *Run) { failing(r, "timing", "derivation/late: 300 ms") }, p + ".result", "cannot fail"},
		{"void for content", func(r *Run) {
			jdg(r).Result, jdg(r).Reasons = "void", []Reason{"content/sdp: wrong relay"}
		}, p + ".reasons[0]", "not content"},
		{"void without reason", func(r *Run) { jdg(r).Result = "void" }, p + ".reasons", "at least one"},
		{"pass in an event", func(r *Run) { r.Judgments[0].Kind, r.Judgments[0].InEventUncertainty = "pass", true }, p + ".inEventUncertainty", "only for own-frequency and crosstalk"},
		{"fail without span", func(r *Run) { failing(r, "packets", "content/foreign-source: x"); jdg(r).EvidenceFrom = nil }, p + ".evidenceFrom", "required"},
		{"fail without span end", func(r *Run) { failing(r, "packets", "content/foreign-source: x"); jdg(r).EvidenceTo = nil }, p + ".evidenceTo", "required"},
		{"span backwards", func(r *Run) { jdg(r).EvidenceFrom, jdg(r).EvidenceTo = jdg(r).EvidenceTo, jdg(r).EvidenceFrom }, p + ".evidenceTo", "before evidenceFrom"},
		{"id twice", func(r *Run) { r.Judgments[1].ID = r.Judgments[0].ID }, "judgments[1].id", "twice"},
		{"not started", func(r *Run) { j := r.Judgments; notStartedG0b(r, "precondition/clocksource: tsc"); r.Judgments = j }, "judgments", "did not start"},
	})
}

func TestMaintenanceSensitive(t *testing.T) {
	const p = "judgments[0].maintenanceSensitive"
	freq := func(k JudgmentKind, in bool) func(r *Run) {
		return func(r *Run) {
			failing(r, k, "content/third-tone: 1400 Hz")
			jdg(r).InEventUncertainty = in
		}
	}
	checkChanges(t, "g0b-baseline", []change{
		{"crosstalk outside events, recorded true", func(r *Run) { freq("crosstalk", false)(r); jdg(r).MaintenanceSensitive = true }, p, "recomputed false"},
		{"crosstalk in an event, recorded false", func(r *Run) { freq("crosstalk", true)(r); jdg(r).MaintenanceSensitive = false }, p, "recomputed true"},
		{"own frequency in an event", func(r *Run) { freq("own-frequency", true)(r); jdg(r).MaintenanceSensitive = true }, "", ""},
		{"packets, recorded true", func(r *Run) { failing(r, "packets", "content/foreign-source: x"); jdg(r).MaintenanceSensitive = true }, p, "recomputed false"},
		{"ng-forward, recorded true", func(r *Run) {
			failing(r, "ng-forward", "content/ng01-offer: not sent")
			jdg(r).MaintenanceSensitive = true
		}, p, "recomputed false"},
		{"path, recorded true", func(r *Run) {
			failing(r, "path", "content/path-drained: quarantined")
			jdg(r).MaintenanceSensitive = true
		}, p, "recomputed false"},
		{"fork, recorded true", func(r *Run) {
			failing(r, "fork", "content/fork: no CANCEL")
			jdg(r).MaintenanceSensitive = true
		}, p, "recomputed false"},
		{"negative-delivery, recorded false", func(r *Run) { jdg(r).Kind, jdg(r).MaintenanceSensitive = "negative-delivery", false }, p, "recomputed true"},
		{"rtcp ssrc, recorded true", func(r *Run) { failing(r, "rtcp", "content/rtcp-ssrc: 0x1234"); jdg(r).MaintenanceSensitive = true }, p, "recomputed false"},
		{"rtcp missing, recorded false", func(r *Run) {
			failing(r, "rtcp", "content/rtcp-missing: ua-b to relay")
			jdg(r).MaintenanceSensitive = false
		}, p, "recomputed true"},
		{"rtcp void", func(r *Run) {
			jdg(r).Kind, jdg(r).Result, jdg(r).Reasons = "rtcp", "void", []Reason{"observation-requirement/rtcp-attr: no a=rtcp"}
			jdg(r).MaintenanceSensitive = true
			r.Outcome.Reasons = jdg(r).Reasons
		}, "", ""},
		{"clock void", func(r *Run) {
			jdg(r).Kind, jdg(r).Result, jdg(r).Reasons = "clock", "void", []Reason{"environment-assumption/clock-step: vm steps 3 to 4"}
			jdg(r).MaintenanceSensitive = false
		}, p, "recomputed true"},
	})
}

func TestAnalysisFile(t *testing.T) {
	noAnalysis := func(r *Run) {
		r.Files = slices.DeleteFunc(r.Files, func(f File) bool { return f.Kind == "analysis" })
	}
	checkChanges(t, "g0b-baseline", []change{
		{"judgments without analysis", noAnalysis, "files", "kind analysis"},
		{"neither", func(r *Run) { noAnalysis(r); r.Judgments = nil }, "", ""},
	})
}

func TestOutcomeCarriesReasons(t *testing.T) {
	const reason = "content/foreign-source: 10.0.0.9:4000"
	checkChanges(t, "g0b-baseline", []change{
		{"fail reason missing", func(r *Run) {
			failing(r, "packets", reason)
			r.Outcome.Holds, r.Outcome.Reasons = false, []Reason{"content/other: x"}
		}, "outcome.reasons", "lacks \"content/foreign-source"},
		{"fail reason carried", func(r *Run) {
			failing(r, "packets", reason)
			r.Outcome.Holds, r.Outcome.Reasons = false, []Reason{reason}
		}, "", ""},
	})
}

func TestDeclaredChecks(t *testing.T) {
	selftest1 := func(r *Run, kinds ...JudgmentKind) {
		r.CaseID, r.Variant, r.Outcome.Declared = "selftest", "1", "fail"
		r.Outcome.Reasons = nil
		for i, k := range kinds {
			j := &r.Judgments[i]
			reason := Reason("content/" + string(k) + ": seen")
			j.Kind, j.Result, j.Reasons = k, "fail", []Reason{reason}
			j.MaintenanceSensitive = Sensitive(*j)
			r.Outcome.Reasons = append(r.Outcome.Reasons, reason)
		}
	}
	checkChanges(t, "g0a-baseline", []change{
		{"sdp only", func(r *Run) { selftest1(r, "sdp"); r.Judgments[1].Kind = "packets" }, "outcome.holds", "no packets judgment failed"},
		{"sdp and packets", func(r *Run) { selftest1(r, "sdp", "packets") }, "", ""},
	})
}

func TestNotObservedNeedsInvalid(t *testing.T) {
	checkChanges(t, "g0b-t3-no-stop", []change{
		{"no injection-invalid judgment", func(r *Run) { r.Judgments[0].Result = "void" }, "judgments", "injection-preconditions"},
	})
}

func TestCoverageReasons(t *testing.T) {
	void := func(reason Reason) func(r *Run) {
		return func(r *Run) {
			j := &r.Judgments[0]
			j.Result, j.Reasons = "void", []Reason{reason}
			r.Outcome.Holds, r.Outcome.Reasons = false, []Reason{reason}
		}
	}
	checkChanges(t, "g0b-baseline", []change{
		{"declared-limit/coverage", void("declared-limit/coverage: 12 cells"), "judgments[0].reasons[0]", "observation-requirement/coverage"},
		{"observation-requirement/gap", void("observation-requirement/gap: 900 ms"), "judgments[0].reasons[0]", "declared-limit/gap"},
		{"observation-requirement/coverage", void("observation-requirement/coverage: 12 cells"), "", ""},
		{"declared-limit/gap", void("declared-limit/gap: 900 ms"), "", ""},
	})
}

func TestClockVoid(t *testing.T) {
	// The first judgment of g0b-baseline uses the probes of ua-1.
	voided := func(reason Reason) func(r *Run) {
		return func(r *Run) {
			j := &r.Judgments[0]
			j.Result, j.Reasons = "void", []Reason{reason}
			r.Outcome.Holds, r.Outcome.Reasons = false, []Reason{reason}
		}
	}
	step := func(r *Run) {
		p := probes(r)
		p.Steps.VMFirst, p.Steps.VMLast, p.StepHappened = 3, 4, true
	}
	const p = "judgments[0]"
	checkChanges(t, "g0b-baseline", []change{
		{"step, holds", step, p + ".result", "environment-assumption/clock-step"},
		{"step, fail", func(r *Run) {
			step(r)
			failing(r, "negative-arrival", "content/arrival: 3 packets")
			r.Outcome.Holds, r.Outcome.Reasons = false, r.Judgments[0].Reasons
		}, p + ".result", "environment-assumption/clock-step"},
		{"step, void", func(r *Run) { step(r); voided("environment-assumption/clock-step: vm steps 3 to 4")(r) }, "", ""},
		{"step, void for another reason", func(r *Run) { step(r); voided("observation-requirement/probe-coverage: x")(r) }, p + ".reasons", "environment-assumption/clock-step"},
		{"chronyd stepped on the host", func(r *Run) { r.Clocks.Chronyd[0].Stepped = true }, p + ".result", "environment-assumption/clock-step"},
		{"ua-1 rebooted", func(r *Run) { r.Clocks.Chronyd[1].BootIDTo = "9d1b" }, p + ".result", "environment-assumption/clock-step"},
		{"the host rebooted", func(r *Run) { r.Clocks.Chronyd[0].BootIDTo = "9d1b" }, p + ".result", "environment-assumption/clock-step"},
		{"journal read late", func(r *Run) { r.Clocks.Chronyd[1].CursorFromAt = probes(r).FirstAt.Add(1) }, p + ".result", "observation-requirement/probe-coverage"},
		{"journal read early", func(r *Run) { r.Clocks.Chronyd[1].CursorToAt = probes(r).LastAt.Add(-1) }, p + ".result", "observation-requirement/probe-coverage"},
		{"journal of another VM read late", func(r *Run) { r.Clocks.Chronyd[2].CursorFromAt = r.Clocks.Probes[1].FirstAt.Add(1) }, "", ""},
		{"domain events from late", func(r *Run) { r.Clocks.DomainEvents.From = probes(r).FirstAt.Add(1) }, p + ".result", "observation-requirement/probe-coverage"},
		{"domain events to early", func(r *Run) { r.Clocks.DomainEvents.To = probes(r).LastAt.Add(-1) }, p + ".result", "observation-requirement/probe-coverage"},
		{"domain event", func(r *Run) { r.Clocks.DomainEvents.Count = 1 }, p + ".result", "environment-assumption/domain-event"},
		{"infeasible", func(r *Run) { probes(r).Feasible = false }, p + ".result", "environment-assumption/clock-infeasible"},
		{"empty intersections", func(r *Run) { probes(r).EmptyIntersections = 2 }, p + ".result", "environment-assumption/clock-empty"},
		{"probes end 99 ms after", func(r *Run) { probes(r).LastT2 = new(probes(r).LastReadingAt.Add(99 * time.Millisecond)) }, p + ".result", "observation-requirement/probe-coverage"},
		{"probes end 100 ms after", func(r *Run) { probes(r).LastT2 = new(probes(r).LastReadingAt.Add(100 * time.Millisecond)) }, "", ""},
		{"uncovered readings", func(r *Run) { probes(r).UncoveredReadings = 1 }, p + ".result", "observation-requirement/probe-coverage"},
		{"uncovered readings, void", func(r *Run) {
			probes(r).UncoveredReadings = 1
			voided("observation-requirement/probe-coverage: 1 reading without a probe on one side")(r)
		}, "", ""},
		{"epsilon 25 ms", func(r *Run) { *probes(r).MaxEpsilonMs = 25 }, p + ".result", "declared-limit/epsilon-rel"},
		{"epsilon 25 ms, void", func(r *Run) { *probes(r).MaxEpsilonMs = 25; voided("declared-limit/epsilon-rel: 25 ms")(r) }, "", ""},
		// The second judgment does not use the probes of ua-1.
		{"step, packets fails", func(r *Run) {
			step(r)
			voided("environment-assumption/clock-step: vm steps 3 to 4")(r)
			j := &r.Judgments[1]
			j.Kind, j.Result, j.Reasons = "packets", "fail", []Reason{"content/foreign-source: 10.0.0.9:4000"}
			r.Outcome.Reasons = append(r.Outcome.Reasons, j.Reasons...)
		}, "", ""},
	})
}

func TestG0aCalibrationT2(t *testing.T) {
	checkChanges(t, "g0a-calibration", []change{
		{"T2", func(r *Run) { r.CaseID, r.Variant = "T2", "" }, "", ""},
	})
	checkChanges(t, "g0b-baseline", []change{
		{"T2 in g0b", func(r *Run) {
			r.Purpose, r.CaseID, r.Variant, r.Outcome, r.OracleSHA256, r.Calibration = "calibration", "T2", "", nil, "", &Calibration{Included: true}
		}, "environment", "T2 does not run in g0b"},
	})
}

// netfilterChanged sets nf_call_iptables on a lab bridge during the run.
func netfilterChanged(r *Run) {
	after := r.Lab.BridgeNetfilter.After
	after.Bridges[0].NFCallIptables, after.OK = 1, false
	r.Lab.BridgeNetfilter.Changed = true
}

// verdict sets the verdict of a formal run.
func verdict(v VerdictValue, cause Cause, reasons ...Reason) func(r *Run) {
	return func(r *Run) { *r.Verdict = Verdict{Value: v, Cause: cause, Reasons: reasons} }
}

func TestBridgeNetfilterChange(t *testing.T) {
	const change_ = "execution/bridge-netfilter-change: nf_call_iptables became 1"
	audio := Reason("content/silence: 400 ms of the tone missing")
	steps := func(fs ...func(r *Run)) func(r *Run) {
		return func(r *Run) {
			for _, f := range fs {
				f(r)
			}
		}
	}
	fail := func(k JudgmentKind, n Reason) func(r *Run) { return func(r *Run) { failing(r, k, n) } }
	checkChanges(t, "lab-formal", []change{
		{"audio fails, FAIL", steps(netfilterChanged, fail("negative-audio", audio), verdict("FAIL", "unknown", audio)), "verdict.value", "want INVALID"},
		{"audio fails, INVALID", steps(netfilterChanged, fail("negative-audio", audio), verdict("INVALID", "environment", change_)), "", ""},
		{"audio fails, INVALID without the reason", steps(netfilterChanged, fail("negative-audio", audio), verdict("INVALID", "environment", audio)), "verdict.reasons", "execution/bridge-netfilter-change"},
		{"sdp fails, FAIL", steps(netfilterChanged, fail("sdp", "content/sdp: wrong relay"), verdict("FAIL", "unknown", "content/sdp: wrong relay", change_)), "", ""},
		{"audio fails in a window, INVALID", steps(netfilterChanged, fail("negative-audio", audio), addWindow, verdict("INVALID", "environment", change_)), "", ""},
		{"audio fails in a window, BLOCKED", steps(netfilterChanged, fail("negative-audio", audio), addWindow, func(r *Run) {
			*r.Verdict = Verdict{Value: "BLOCKED", Cause: "environment", Reasons: []Reason{stealKey}, RerunRequired: true}
		}), "verdict.value", "want INVALID"},
		{"sdp fails, FAIL without the change", steps(netfilterChanged, fail("sdp", "content/sdp: wrong relay"), verdict("FAIL", "unknown", "content/sdp: wrong relay")), "verdict.reasons", "execution/bridge-netfilter-change"},
		{"audio fails, INVALID by the project", steps(netfilterChanged, fail("negative-audio", audio), verdict("INVALID", "project", change_)), "verdict.cause", "environment"},
		{"all hold, INVALID by the project", steps(netfilterChanged, verdict("INVALID", "project", change_)), "verdict.cause", "environment"},
		{"sdp fails, INVALID", steps(netfilterChanged, fail("sdp", "content/sdp: wrong relay"), verdict("INVALID", "environment", change_)), "verdict.value", "want FAIL"},
		{"all hold, PASS", netfilterChanged, "verdict.value", "want INVALID"},
		{"all hold, INVALID", steps(netfilterChanged, verdict("INVALID", "environment", change_)), "", ""},
		{"unchanged, audio fails, FAIL", steps(fail("negative-audio", audio), verdict("FAIL", "unknown", audio)), "", ""},
	})
}

func TestPassNeedsAllHold(t *testing.T) {
	checkChanges(t, "lab-formal", []change{
		{"void under PASS", func(r *Run) {
			r.Judgments[1].Result, r.Judgments[1].Reasons = "void", []Reason{"observation-requirement/coverage: 12 cells"}
		}, "verdict.value", "judgments[1] is void"},
		{"FAIL without a failure", verdict("FAIL", "unknown", "content/sdp: wrong relay"), "verdict.value", "no judgment failed"},
	})
}

func TestRerunRequired(t *testing.T) {
	checkChanges(t, "lab-formal", []change{
		{"PASS", func(r *Run) { r.Verdict.RerunRequired = true }, "verdict.rerunRequired", "only for BLOCKED"},
	})
}

func TestNotCountedBridge(t *testing.T) {
	const change_ = "execution/bridge-netfilter-change: nf_call_iptables became 1"
	content := Reason("content/foreign-source: 10.0.0.9:4000")
	checkChanges(t, "g0b-baseline", []change{
		{"changed, counted", netfilterChanged, "outcome.notCounted", "execution/bridge-netfilter-change"},
		{"changed, not counted", func(r *Run) {
			netfilterChanged(r)
			o := r.Outcome
			o.Holds, o.NotCounted, o.Reasons = false, []Reason{change_}, []Reason{change_}
		}, "", ""},
		{"content failure hidden in notCounted", func(r *Run) {
			failing(r, "packets", content)
			o := r.Outcome
			o.Holds, o.NotCounted = false, []Reason{"maintenance/steal-time: 0.12 at 02:00:31"}
		}, "outcome.notCounted", "must be empty"},
	})
	// G0b calibrates M20 stop-relay too.
	calibrate := func(reason Reason) func(r *Run) {
		return func(r *Run) {
			netfilterChanged(r)
			r.Purpose, r.Outcome, r.OracleSHA256 = "calibration", nil, ""
			r.Calibration = &Calibration{Included: reason == "", ExcludedReason: reason}
		}
	}
	checkChanges(t, "g0b-baseline", []change{
		{"changed, included", calibrate(""), "calibration.excludedReason", "execution/bridge-netfilter-change"},
		{"changed, excluded for it", calibrate(change_), "", ""},
	})
	checkChanges(t, "g0a-calibration", []change{
		{"leak excluded as execution", func(r *Run) {
			r.Judgments = []Judgment{{ID: "packets", Kind: "packets", Result: "fail", Reasons: []Reason{content},
				Evidence: []ID{"bridge"}, EvidenceFrom: &r.Start, EvidenceTo: &r.End}}
			r.Calibration.ExcludedReason = "execution/kernel-taint-added: 512"
		}, "calibration.excludedReason", "leak"},
		{"leak excluded as content", func(r *Run) {
			r.Judgments = []Judgment{{ID: "packets", Kind: "packets", Result: "fail", Reasons: []Reason{content},
				Evidence: []ID{"bridge"}, EvidenceFrom: &r.Start, EvidenceTo: &r.End}}
		}, "", ""},
		{"leak included", func(r *Run) {
			r.Judgments = []Judgment{{ID: "packets", Kind: "packets", Result: "fail", Reasons: []Reason{content},
				Evidence: []ID{"bridge"}, EvidenceFrom: &r.Start, EvidenceTo: &r.End}}
			r.Calibration.Included, r.Calibration.ExcludedReason = true, ""
		}, "calibration.included", "leak"},
	})
}

// addWindow adds a steal-time window that overlaps every judgment with a
// span.
func addWindow(r *Run) {
	from := r.Start.Add(30 * time.Second)
	r.Lab.Maintenance = append(r.Lab.Maintenance, Maintenance{ID: "steal-9", From: from, To: from.Add(time.Second),
		Source: "steal-time", Record: "steal-lab-host", Detail: "steal 0.2 of the lab host"})
	for i := range r.Judgments {
		if r.Judgments[i].EvidenceFrom != nil {
			r.Judgments[i].MaintenanceWindows = append(r.Judgments[i].MaintenanceWindows, "steal-9")
		}
	}
}

// tainted adds a taint bit on worker-a during the run.
func tainted(r *Run) {
	r.Lab.KernelState.After[2].Tainted, r.Lab.KernelState.TaintAdded = 512, true
}

const (
	stealKey = Reason("maintenance/steal-time: steal 0.2 of the lab host")
	taintKey = Reason("execution/kernel-taint-added: 512 on worker-a")
)

func TestFailWithMaintenance(t *testing.T) {
	arrival := Reason("content/arrival: 3 packets after the block")
	all := func(fs ...func(r *Run)) func(r *Run) {
		return func(r *Run) {
			for _, f := range fs {
				f(r)
			}
		}
	}
	fail := func(k JudgmentKind, n Reason) func(r *Run) { return func(r *Run) { failing(r, k, n) } }
	packetsFail := func(r *Run) {
		j := &r.Judgments[1]
		j.Kind, j.Result, j.Reasons, j.MaintenanceSensitive = "packets", "fail", []Reason{"content/foreign-source: x"}, false
	}
	blocked := func(r *Run) {
		*r.Verdict = Verdict{Value: "BLOCKED", Cause: "environment", Reasons: []Reason{stealKey}, RerunRequired: true}
	}
	// This run replaces one blocked by maintenance.
	maintenanceRerun := func(r *Run) { r.Reruns[0].Category = "maintenance" }
	freq := func(in bool) func(r *Run) {
		return func(r *Run) {
			failing(r, "crosstalk", "content/third-tone: 1400 Hz")
			jdg(r).InEventUncertainty = in
			jdg(r).MaintenanceSensitive = in
		}
	}
	checkChanges(t, "lab-formal", []change{
		{"in a window, FAIL", all(fail("negative-arrival", arrival), addWindow, verdict("FAIL", "unknown", arrival)), "verdict.value", "want BLOCKED"},
		{"in a window, BLOCKED", all(fail("negative-arrival", arrival), addWindow, blocked), "", ""},
		{"in a window, BLOCKED without rerun", all(fail("negative-arrival", arrival), addWindow, blocked, func(r *Run) { r.Verdict.RerunRequired = false }), "verdict.rerunRequired", "true"},
		{"blocked again, BLOCKED with rerun", all(fail("negative-arrival", arrival), addWindow, blocked, maintenanceRerun), "verdict.rerunRequired", "want false"},
		{"blocked again, BLOCKED", all(fail("negative-arrival", arrival), addWindow, blocked, maintenanceRerun, func(r *Run) { r.Verdict.RerunRequired = false }), "", ""},
		{"in a window, BLOCKED without the source", all(fail("negative-arrival", arrival), addWindow, blocked, func(r *Run) { r.Verdict.Reasons = []Reason{"maintenance/clock-step: x"} }), "verdict.reasons", "maintenance/steal-time"},
		{"outside windows, BLOCKED", all(fail("negative-arrival", arrival), blocked), "verdict.value", "want FAIL"},
		{"outside windows, FAIL", all(fail("negative-arrival", arrival), verdict("FAIL", "unknown", arrival)), "", ""},
		{"crosstalk outside events, FAIL", all(freq(false), addWindow, verdict("FAIL", "unknown", "content/third-tone: 1400 Hz")), "", ""},
		{"crosstalk in an event, BLOCKED", all(freq(true), addWindow, blocked), "", ""},
		{"and packets, FAIL", all(fail("negative-arrival", arrival), packetsFail, addWindow, verdict("FAIL", "unknown", arrival, stealKey)), "", ""},
		{"and packets, FAIL without the window", all(fail("negative-arrival", arrival), packetsFail, addWindow, verdict("FAIL", "unknown", arrival)), "verdict.reasons", "maintenance/steal-time"},
		{"BLOCKED with rerun, all hold", all(addWindow, blocked), "verdict.value", "want PASS"},
	})
}

func TestTaintKeepsFail(t *testing.T) {
	arrival := Reason("content/arrival: 3 packets after the block")
	checkChanges(t, "lab-formal", []change{
		{"packets fail", func(r *Run) {
			tainted(r)
			failing(r, "packets", "content/foreign-source: x")
			*r.Verdict = Verdict{Value: "FAIL", Cause: "unknown", Reasons: []Reason{"content/foreign-source: x", taintKey}}
		}, "", ""},
		{"packets fail without the taint", func(r *Run) {
			tainted(r)
			failing(r, "packets", "content/foreign-source: x")
			*r.Verdict = Verdict{Value: "FAIL", Cause: "unknown", Reasons: []Reason{"content/foreign-source: x"}}
		}, "verdict.reasons", "execution/kernel-taint-added"},
		{"arrival outside windows", func(r *Run) {
			tainted(r)
			failing(r, "negative-arrival", arrival)
			*r.Verdict = Verdict{Value: "FAIL", Cause: "unknown", Reasons: []Reason{arrival, taintKey}}
		}, "", ""},
		{"arrival in a window, BLOCKED", func(r *Run) {
			tainted(r)
			failing(r, "negative-arrival", arrival)
			addWindow(r)
			*r.Verdict = Verdict{Value: "BLOCKED", Cause: "environment", Reasons: []Reason{stealKey}, RerunRequired: true}
		}, "verdict.value", "want INVALID"},
		{"arrival in a window, INVALID", func(r *Run) {
			tainted(r)
			failing(r, "negative-arrival", arrival)
			addWindow(r)
			*r.Verdict = Verdict{Value: "INVALID", Cause: "environment", Reasons: []Reason{taintKey}}
		}, "", ""},
		{"all hold, PASS", tainted, "verdict.value", "want INVALID"},
		{"all hold, INVALID", func(r *Run) {
			tainted(r)
			*r.Verdict = Verdict{Value: "INVALID", Cause: "environment", Reasons: []Reason{taintKey}}
		}, "", ""},
	})
}

func TestNotCountedHostState(t *testing.T) {
	const change_ = Reason("execution/host-state-change: a nat chain appeared")
	nat := func(r *Run) { r.G0aBridgeNetfilter.Ruleset.After.NatChain = true }
	ct := func(r *Run) { r.G0aBridgeNetfilter.Ruleset.After.CtRules = true }
	content := Reason("content/foreign-source: 10.0.0.9:4000")
	packets := func(r *Run) {
		failing(r, "packets", content)
	}
	checkChanges(t, "g0a-baseline", []change{
		{"changed, counted", nat, "outcome.notCounted", "execution/host-state-change"},
		{"ct rules changed, counted", ct, "outcome.notCounted", "execution/host-state-change"},
		{"changed, not counted", func(r *Run) {
			nat(r)
			r.Outcome.Holds, r.Outcome.NotCounted, r.Outcome.Reasons = false, []Reason{change_}, []Reason{change_}
		}, "", ""},
		{"changed and packets fail, not counted", func(r *Run) {
			nat(r)
			packets(r)
			r.Outcome.Holds, r.Outcome.NotCounted = false, []Reason{change_}
		}, "", ""},
	})
	checkChanges(t, "g0a-calibration", []change{
		{"changed, included", func(r *Run) {
			nat(r)
			r.Calibration.Included, r.Calibration.ExcludedReason = true, ""
		}, "calibration.excludedReason", "execution/host-state-change"},
		{"changed, excluded for it", func(r *Run) { nat(r); r.Calibration.ExcludedReason = change_ }, "", ""},
		{"changed and a leak, excluded for the change", func(r *Run) {
			nat(r)
			r.Judgments = []Judgment{{ID: "packets", Kind: "packets", Result: "fail", Reasons: []Reason{content},
				Evidence: []ID{"bridge"}, EvidenceFrom: &r.Start, EvidenceTo: &r.End}}
			r.Calibration.ExcludedReason = change_
		}, "calibration.excludedReason", "leak"},
	})
}

func TestNotCountedG0b(t *testing.T) {
	arrival := Reason("content/arrival: 3 packets after the stop")
	third := Reason("content/third-tone: 1400 Hz")
	notCounted := func(n ...Reason) func(r *Run) {
		return func(r *Run) { r.Outcome.Holds, r.Outcome.NotCounted = false, n }
	}
	all := func(fs ...func(r *Run)) func(r *Run) {
		return func(r *Run) {
			for _, f := range fs {
				f(r)
			}
		}
	}
	arrivalFails := func(r *Run) { failing(r, "negative-arrival", arrival) }
	crosstalk := func(r *Run) { failing(r, "crosstalk", third) }
	selftest := func(variant Variant) func(r *Run) {
		return func(r *Run) { r.CaseID, r.Variant, r.Outcome.Declared = "selftest", variant, "fail" }
	}
	sdpAndPackets := func(r *Run) {
		failing(r, "sdp", "content/sdp: relay-2 in the offer")
		j := &r.Judgments[1]
		j.Kind, j.Result, j.Reasons, j.MaintenanceSensitive = "packets", "fail", []Reason{"content/foreign-source: x"}, false
		r.Outcome.Reasons = append(r.Outcome.Reasons, j.Reasons...)
	}
	checkChanges(t, "g0b-baseline", []change{
		{"arrival in a window, counted", all(arrivalFails, addWindow), "outcome.notCounted", "maintenance/steal-time"},
		{"arrival in a window, not counted", all(arrivalFails, addWindow, notCounted(stealKey)), "", ""},
		{"crosstalk in a window, not counted", all(crosstalk, addWindow, notCounted(stealKey)), "outcome.notCounted", "must be empty"},
		{"selftest 4a, crosstalk in a window", all(selftest("4a"), crosstalk, addWindow), "", ""},
		{"selftest 1 with a taint, holds", all(selftest("1"), sdpAndPackets, tainted), "outcome.notCounted", "execution/kernel-taint-added"},
		{"selftest 1 with a taint, not counted", all(selftest("1"), sdpAndPackets, tainted, notCounted(taintKey)), "", ""},
		{"calibration left out for maintenance with a leak", all(sdpAndPackets, addWindow, func(r *Run) {
			r.Purpose, r.Outcome, r.OracleSHA256 = "calibration", nil, ""
			r.Calibration = &Calibration{ExcludedReason: stealKey}
		}), "calibration.excludedReason", "leak"},
	})
	// A run that did not start has no judgments for a window to discount.
	checkChanges(t, "g0b-not-started", []change{
		{"window, not started", func(r *Run) {
			r.Lab.Maintenance = []Maintenance{{ID: "boot-1", From: r.Start, To: r.End, Source: "boot-id-change",
				Record: "kernel-before", Detail: "boot ID of ua-1 changed"}}
		}, "", ""},
	})
}
