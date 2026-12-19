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
	"regexp"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/judge"
)

// categories are the reason categories of run.json.
var categories = []string{
	"derivation", "environment-assumption", "sample-tolerance", "acceptance-limit",
	"observation-requirement", "declared-limit", "precondition",
	"execution", "maintenance", "content",
}

var item = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

func TestKeys(t *testing.T) {
	want := []judge.Key{
		"derivation/wav-structure", "derivation/no-anchor", "derivation/mid-batch-reads",
		"derivation/tail-bound-exceeded", "derivation/clean-match", "derivation/declared-result",
		"sample-tolerance/recording-length", "sample-tolerance/w0-causal",
		"sample-tolerance/anchor-gap", "sample-tolerance/pre-cut",
		"sample-tolerance/send-error-interval",
		"observation-requirement/disconnect-log", "observation-requirement/w0-log",
		"observation-requirement/rtp-anchor", "observation-requirement/markers",
		"observation-requirement/coverage", "observation-requirement/uncertain-packets",
		"observation-requirement/capture-ready", "observation-requirement/capture-continuity",
		"observation-requirement/capture-stop", "observation-requirement/capture-drops",
		"observation-requirement/capture-markers", "observation-requirement/injection-event",
		"observation-requirement/pre-injection-cells", "observation-requirement/negative-window-cells",
		"observation-requirement/unaffected-pass", "observation-requirement/nft-counter", "observation-requirement/playout-order",
		"observation-requirement/finished-at", "observation-requirement/sender-cells",
		"observation-requirement/sender-evidence", "observation-requirement/ng-query",
		"observation-requirement/rtcp-attr", "observation-requirement/input", "observation-requirement/monitor-ready",
		"declared-limit/gap", "declared-limit/pre-injection-span",
		"declared-limit/pre-injection-gap", "declared-limit/injection-width",
		"acceptance-limit/p-percent", "acceptance-limit/q-percent", "acceptance-limit/d-dir",
		"content/rtcp-mux", "content/rtcp-endpoint", "content/rtcp-header",
		"content/rtcp-ssrc", "content/rtcp-missing",
		"execution/premise", "execution/host-state-change", "execution/ua-frame-loss", "execution/recorder-overrun", "execution/not-judged", "execution/not-started",
		"precondition/kernel-module", "precondition/host-state", "precondition/host-load", "precondition/netem", "precondition/image-id",
		"precondition/build-record", "precondition/oracle-pjmedia",
	}
	got := judge.Keys()
	if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
		t.Errorf("Keys() = %q, want %q", got, want)
	}
	seen := map[judge.Key]bool{}
	for _, k := range got {
		if seen[k] {
			t.Errorf("%s is listed twice", k)
		}
		seen[k] = true
		if !slices.Contains(categories, k.Category()) {
			t.Errorf("%s: category %q is not one of %q", k, k.Category(), categories)
		}
		if !item.MatchString(k.Item()) || string(k) != k.Category()+"/"+k.Item() {
			t.Errorf("%s: item %q", k, k.Item())
		}
	}
}

func TestRTCPContentKeys(t *testing.T) {
	// Each RTCP violation has a key of its own, so a reason tells which.
	keys := []judge.Key{judge.ContentRTCPMux, judge.ContentRTCPEndpoint,
		judge.ContentRTCPHeader, judge.ContentRTCPSSRC, judge.ContentRTCPMissing}
	if n := len(slices.Compact(slices.Sorted(slices.Values(keys)))); n != 5 {
		t.Errorf("%d distinct keys in %q, want 5", n, keys)
	}
	for _, k := range keys {
		if k.Category() != "content" {
			t.Errorf("%s: category %q, want content", k, k.Category())
		}
	}
}

func TestReason(t *testing.T) {
	r := judge.DerivationWAVStructure.Reason("data size 100 in a file of 90 bytes")
	if r != "derivation/wav-structure: data size 100 in a file of 90 bytes" {
		t.Errorf("Reason = %q", r)
	}
	if k := judge.KeyOf(r); k != judge.DerivationWAVStructure {
		t.Errorf("KeyOf(%q) = %q", r, k)
	}
	if k := judge.Content(judge.SDP); k != "content/sdp" {
		t.Errorf("Content(sdp) = %q", k)
	}
	if k := judge.Content(judge.RTCP); k != "" {
		t.Errorf("Content(rtcp) = %q, want none: RTCP uses its own keys", k)
	}
}
