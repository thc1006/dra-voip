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

func jg(k judge.Kind, r judge.Result, reasons ...string) judge.Judgment {
	return judge.Judgment{Direction: dir, Kind: k, Result: r, Reasons: reasons}
}

// TestCombineClean keeps a clean direction's judgments, in the order of
// the kinds.
func TestCombineClean(t *testing.T) {
	in := []judge.Judgment{jg(judge.Crosstalk, judge.Holds), jg(judge.Timing, judge.Holds), jg(judge.Pass, judge.Holds), jg(judge.NegativeArrival, judge.Holds)}
	got := audioSummary(judge.Combine(in, false))
	want := []string{"pass holds", "negative-arrival holds", "timing holds", "crosstalk holds"}
	if !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// TestCombineVoidKeepsFail keeps a fail next to a void that comes before
// it: a recording of the wrong length does not undo a late packet.
func TestCombineVoidKeepsFail(t *testing.T) {
	in := []judge.Judgment{
		jg(judge.RecordingLength, judge.Void, judge.ToleranceRecordingLength.Reason("x")),
		jg(judge.NegativeArrival, judge.Fail, judge.AcceptanceDDir.Reason("x")),
		jg(judge.OwnFrequency, judge.Fail, judge.Content(judge.OwnFrequency).Reason("x")),
	}
	got := audioSummary(judge.Combine(in, false))
	want := []string{"negative-arrival fail acceptance-limit/d-dir", "recording-length void sample-tolerance/recording-length",
		"own-frequency fail content/own-frequency"}
	if !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// TestAlignVoidNoFrequencyFail voids the checks the recording times when
// no marker was located: the cells cannot be placed, so a tone seen in
// them fails nothing. The network's judgments stand.
func TestAlignVoidNoFrequencyFail(t *testing.T) {
	in := []judge.Judgment{
		jg(judge.Pass, judge.Holds),
		jg(judge.OwnFrequency, judge.Fail, judge.Content(judge.OwnFrequency).Reason("x")),
		jg(judge.NegativeAudio, judge.Fail, judge.AcceptanceQPercent.Reason("x")),
		jg(judge.NegativeArrival, judge.Fail, judge.AcceptanceDDir.Reason("x")),
		jg(judge.Timing, judge.Void, judge.ObservationMarkers.Reason("no marker located")),
	}
	js := judge.Combine(in, false)
	got := audioSummary(js)
	want := []string{"pass void observation-requirement/markers", "negative-arrival fail acceptance-limit/d-dir",
		"negative-audio void observation-requirement/markers", "timing void observation-requirement/markers",
		"own-frequency void observation-requirement/markers"}
	if !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
	if note := "found fail before timing was void: content/own-frequency: x"; !slices.Contains(js[4].Notes, note) {
		t.Errorf("own-frequency notes %q, want %q", js[4].Notes, note)
	}
}

// TestAnchorPauseKeepsNetwork is a 400 ms pause near the injection: the
// WAV anchors are void, and with them the checks placed in the
// recording, but the network's evidence stands.
func TestAnchorPauseKeepsNetwork(t *testing.T) {
	in := []judge.Judgment{
		jg(judge.WAVAnchors, judge.Void, judge.ToleranceAnchorGap.Reason("x")),
		jg(judge.NegativeAudio, judge.Holds),
		jg(judge.NegativeDelivery, judge.Fail, judge.Content(judge.NegativeDelivery).Reason("x")),
	}
	got := audioSummary(judge.Combine(in, false))
	want := []string{"negative-delivery fail content/negative-delivery", "negative-audio void sample-tolerance/anchor-gap",
		"wav-anchors void sample-tolerance/anchor-gap"}
	if !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// TestVoidKeepsOwnReasons leaves a placed check that is already void with
// its own reasons when the WAV anchors are void too.
func TestVoidKeepsOwnReasons(t *testing.T) {
	in := []judge.Judgment{
		jg(judge.WAVAnchors, judge.Void, judge.ToleranceAnchorGap.Reason("x")),
		jg(judge.Pass, judge.Void, judge.ObservationCoverage.Reason("x")),
	}
	js := judge.Combine(in, false)
	want := []string{"pass void observation-requirement/coverage", "wav-anchors void sample-tolerance/anchor-gap"}
	if got := audioSummary(js); !slices.Equal(got, want) || js[0].Notes != nil {
		t.Errorf("%q with pass notes %q, want %q and none", got, js[0].Notes, want)
	}
}

// TestTailBoundVoidsNegativeOnly voids only the negative window on a
// timing void from the derived tail bound, which PASS does not use.
func TestTailBoundVoidsNegativeOnly(t *testing.T) {
	in := []judge.Judgment{
		jg(judge.Timing, judge.Void, judge.DerivationTailBoundExceeded.Reason("x")),
		jg(judge.NegativeAudio, judge.Fail, judge.AcceptanceQPercent.Reason("x")),
		jg(judge.OwnFrequency, judge.Fail, judge.Content(judge.OwnFrequency).Reason("x")),
	}
	got := audioSummary(judge.Combine(in, false))
	want := []string{"negative-audio void derivation/tail-bound-exceeded", "timing void derivation/tail-bound-exceeded",
		"own-frequency fail content/own-frequency"}
	if !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// TestRTPAnchorVoidNoFrequencyFail voids the checks the recording times
// when the sender's packets carry too few markers to anchor it.
func TestRTPAnchorVoidNoFrequencyFail(t *testing.T) {
	in := []judge.Judgment{
		jg(judge.Crosstalk, judge.Fail, judge.Content(judge.Crosstalk).Reason("x")),
		jg(judge.Timing, judge.Void, judge.ObservationRTPAnchor.Reason("two marker packets")),
	}
	got := audioSummary(judge.Combine(in, false))
	want := []string{"timing void observation-requirement/rtp-anchor", "crosstalk void observation-requirement/rtp-anchor"}
	if !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// TestNoRTPDirection is M20's wrong address: with no RTP the direction is
// not aligned, so it has no timing to be void, and its negative check
// covers the whole recording. A tone heard there fails though no marker
// was located, and with nothing heard the direction holds.
func TestNoRTPDirection(t *testing.T) {
	noMarker := jg(judge.Timing, judge.Void, judge.ObservationMarkers.Reason("no marker located"))
	for _, tc := range []struct {
		name string
		in   []judge.Judgment
		want []string
	}{
		{"a tone heard", []judge.Judgment{noMarker, jg(judge.NegativeAudio, judge.Fail, judge.AcceptanceQPercent.Reason("x"))},
			[]string{"negative-audio fail acceptance-limit/q-percent"}},
		{"nothing heard", []judge.Judgment{noMarker, jg(judge.NegativeAudio, judge.Holds), jg(judge.RecordingLength, judge.Holds)},
			[]string{"negative-audio holds", "recording-length holds"}},
		{"void WAV anchors", []judge.Judgment{noMarker, jg(judge.WAVAnchors, judge.Void, judge.ToleranceAnchorGap.Reason("x")),
			jg(judge.NegativeAudio, judge.Holds)},
			[]string{"negative-audio void sample-tolerance/anchor-gap", "wav-anchors void sample-tolerance/anchor-gap"}},
	} {
		if got := audioSummary(judge.Combine(tc.in, true)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
