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

package judge

import "strings"

// Key is the "<category>/<item>" of a reason. Every void, ineffective
// injection and run not started names both.
type Key string

// Keys of the reasons the analyzer writes. The categories are those of
// run.json.
const (
	DerivationWAVStructure      Key = "derivation/wav-structure"
	DerivationNoAnchor          Key = "derivation/no-anchor"
	DerivationMidBatchReads     Key = "derivation/mid-batch-reads"
	DerivationTailBoundExceeded Key = "derivation/tail-bound-exceeded"
	// DerivationCleanMatch stops the suite: a clean call did not match frame
	// for frame.
	DerivationCleanMatch Key = "derivation/clean-match"
	// DerivationDeclaredResult: a baseline run reached its premises but not
	// the result its item declares, so the oracle or the analyzer is wrong.
	DerivationDeclaredResult Key = "derivation/declared-result"

	ToleranceRecordingLength   Key = "sample-tolerance/recording-length"
	ToleranceW0Causal          Key = "sample-tolerance/w0-causal"
	ToleranceAnchorGap         Key = "sample-tolerance/anchor-gap"
	TolerancePreCut            Key = "sample-tolerance/pre-cut"
	ToleranceSendErrorInterval Key = "sample-tolerance/send-error-interval"

	ObservationDisconnectLog       Key = "observation-requirement/disconnect-log"
	ObservationW0Log               Key = "observation-requirement/w0-log"
	ObservationRTPAnchor           Key = "observation-requirement/rtp-anchor"
	ObservationMarkers             Key = "observation-requirement/markers"
	ObservationCoverage            Key = "observation-requirement/coverage"
	ObservationUncertainPackets    Key = "observation-requirement/uncertain-packets"
	ObservationCaptureReady        Key = "observation-requirement/capture-ready"
	ObservationCaptureContinuity   Key = "observation-requirement/capture-continuity"
	ObservationCaptureStop         Key = "observation-requirement/capture-stop"
	ObservationCaptureDrops        Key = "observation-requirement/capture-drops"
	ObservationCaptureMarkers      Key = "observation-requirement/capture-markers"
	ObservationInjectionEvent      Key = "observation-requirement/injection-event"
	ObservationPreInjectionCells   Key = "observation-requirement/pre-injection-cells"
	ObservationNegativeWindowCells Key = "observation-requirement/negative-window-cells"
	ObservationUnaffectedPass      Key = "observation-requirement/unaffected-pass"
	ObservationNFTCounter          Key = "observation-requirement/nft-counter"
	ObservationFinishedAt          Key = "observation-requirement/finished-at"
	ObservationSenderCells         Key = "observation-requirement/sender-cells"
	ObservationSenderEvidence      Key = "observation-requirement/sender-evidence"
	ObservationNGQuery             Key = "observation-requirement/ng-query"
	// ObservationPlayoutOrder: the receiver's playout may have stepped back,
	// which every frame placement assumes it does not.
	ObservationPlayoutOrder Key = "observation-requirement/playout-order"
	// ObservationRTCPAttr: an SDP has no a=rtcp, and port+1 is not assumed.
	ObservationRTCPAttr Key = "observation-requirement/rtcp-attr"
	// ObservationInput: an input the analysis needs is missing or does not
	// read, so what it would show is not measured. No item declares it.
	ObservationInput Key = "observation-requirement/input"
	// ObservationMonitorReady: a G0b run's monitors did not start.
	ObservationMonitorReady Key = "observation-requirement/monitor-ready"

	LimitGap              Key = "declared-limit/gap"
	LimitPreInjectionSpan Key = "declared-limit/pre-injection-span"
	LimitPreInjectionGap  Key = "declared-limit/pre-injection-gap"
	LimitInjectionWidth   Key = "declared-limit/injection-width"

	AcceptancePPercent Key = "acceptance-limit/p-percent"
	AcceptanceQPercent Key = "acceptance-limit/q-percent"
	AcceptanceDDir     Key = "acceptance-limit/d-dir"

	// RTCP violations, one key each. ContentRTCPMissing is a leg of M01
	// without RTCP; the others are about RTCP seen in any run.
	ContentRTCPMux      Key = "content/rtcp-mux"
	ContentRTCPEndpoint Key = "content/rtcp-endpoint"
	ContentRTCPHeader   Key = "content/rtcp-header"
	ContentRTCPSSRC     Key = "content/rtcp-ssrc"
	ContentRTCPMissing  Key = "content/rtcp-missing"

	// ExecutionPremise: an item declared void or injection-invalid did not
	// reach its premises.
	ExecutionPremise         Key = "execution/premise"
	ExecutionHostStateChange Key = "execution/host-state-change"
	// ExecutionUAFrameLoss: in a calibration run, a UA logged a lost frame
	// on a direction no injection cut, or, with discard NONE, an empty or
	// prefetching jitter buffer after playback start.
	ExecutionUAFrameLoss Key = "execution/ua-frame-loss"
	// ExecutionRecorderOverrun: in a calibration run, a recording less its
	// extra frame ran a bridge frame or more past its disconnect with no
	// lost or empty frame.
	ExecutionRecorderOverrun Key = "execution/recorder-overrun"
	// ExecutionNotJudged: no analyzer has judged the run yet.
	ExecutionNotJudged Key = "execution/not-judged"
	// ExecutionNotStarted: a G0b run stopped at a step before its call.
	ExecutionNotStarted Key = "execution/not-started"

	PreconditionKernelModule  Key = "precondition/kernel-module"
	PreconditionHostState     Key = "precondition/host-state"
	PreconditionImageID       Key = "precondition/image-id"
	PreconditionBuildRecord   Key = "precondition/build-record"
	PreconditionOraclePjmedia Key = "precondition/oracle-pjmedia"
	// PreconditionHostLoad: a G0a calibration or baseline run started over
	// its suite's load gate.
	PreconditionHostLoad Key = "precondition/host-load"
	// PreconditionNetem: a G0b run did not start under its netem gate: a
	// ua tap's root was not noqueue, or the netem calibration did not hold.
	PreconditionNetem Key = "precondition/netem"
)

// Keys returns every key above.
func Keys() []Key {
	return []Key{
		DerivationWAVStructure, DerivationNoAnchor, DerivationMidBatchReads,
		DerivationTailBoundExceeded, DerivationCleanMatch, DerivationDeclaredResult,
		ToleranceRecordingLength, ToleranceW0Causal, ToleranceAnchorGap, TolerancePreCut,
		ToleranceSendErrorInterval,
		ObservationDisconnectLog, ObservationW0Log, ObservationRTPAnchor, ObservationMarkers,
		ObservationCoverage, ObservationUncertainPackets, ObservationCaptureReady,
		ObservationCaptureContinuity, ObservationCaptureStop, ObservationCaptureDrops,
		ObservationCaptureMarkers, ObservationInjectionEvent, ObservationPreInjectionCells,
		ObservationNegativeWindowCells, ObservationUnaffectedPass, ObservationNFTCounter,
		ObservationFinishedAt, ObservationSenderCells, ObservationSenderEvidence,
		ObservationNGQuery, ObservationPlayoutOrder, ObservationRTCPAttr, ObservationInput, ObservationMonitorReady,
		LimitGap, LimitPreInjectionSpan, LimitPreInjectionGap, LimitInjectionWidth,
		AcceptancePPercent, AcceptanceQPercent, AcceptanceDDir,
		ContentRTCPMux, ContentRTCPEndpoint, ContentRTCPHeader, ContentRTCPSSRC, ContentRTCPMissing,
		ExecutionPremise, ExecutionHostStateChange, ExecutionUAFrameLoss, ExecutionRecorderOverrun, ExecutionNotJudged, ExecutionNotStarted,
		PreconditionKernelModule, PreconditionHostState, PreconditionImageID,
		PreconditionBuildRecord, PreconditionOraclePjmedia, PreconditionHostLoad, PreconditionNetem,
	}
}

// Content is the key of a definite violation of kind k. RTCP has five
// keys of its own, which tell the violations apart, so Content(RTCP) is
// empty.
func Content(k Kind) Key {
	if k == RTCP {
		return ""
	}
	return Key("content/" + string(k))
}

// Category returns the part of k before the slash.
func (k Key) Category() string {
	c, _, _ := strings.Cut(string(k), "/")
	return c
}

// Item returns the part of k after the slash.
func (k Key) Item() string {
	_, i, _ := strings.Cut(string(k), "/")
	return i
}

// Reason returns the reason with key k and text.
func (k Key) Reason(text string) string { return string(k) + ": " + text }

// KeyOf returns the key of reason, without its text.
func KeyOf(reason string) Key {
	k, _, _ := strings.Cut(reason, ":")
	return Key(k)
}
