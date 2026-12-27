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

package judge_test

import (
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/judge"
)

func TestKinds(t *testing.T) {
	want := []judge.Kind{
		"pass", "negative-arrival", "negative-delivery", "negative-audio",
		"injection-preconditions", "recording-length", "log-anchor", "wav-anchors",
		"timing", "sdp", "packets", "no-transcoding", "own-frequency", "crosstalk",
		"sender-evidence", "capture-completeness", "clock", "rtcp", "fork", "path",
	}
	if got := judge.Kinds(); !slices.Equal(got, want) {
		t.Errorf("Kinds() = %q, want %q", got, want)
	}
	consts := []judge.Kind{
		judge.Pass, judge.NegativeArrival, judge.NegativeDelivery, judge.NegativeAudio,
		judge.InjectionPreconditions, judge.RecordingLength, judge.LogAnchor, judge.WAVAnchors,
		judge.Timing, judge.SDP, judge.Packets, judge.NoTranscoding, judge.OwnFrequency, judge.Crosstalk,
		judge.SenderEvidence, judge.CaptureCompleteness, judge.Clock, judge.RTCP, judge.Fork, judge.Path,
	}
	if !slices.Equal(consts, want) {
		t.Errorf("constants = %q, want %q", consts, want)
	}
}

func TestResults(t *testing.T) {
	want := []judge.Result{"holds", "fail", "void", "injection-invalid"}
	if got := judge.Results(); !slices.Equal(got, want) {
		t.Errorf("Results() = %q, want %q", got, want)
	}
	consts := []judge.Result{judge.Holds, judge.Fail, judge.Void, judge.InjectionInvalid}
	if !slices.Equal(consts, want) {
		t.Errorf("constants = %q, want %q", consts, want)
	}
}
