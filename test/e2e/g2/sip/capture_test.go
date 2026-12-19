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

package sip

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestCaptureJudges(t *testing.T) {
	// G0b's call from ua-a to ua-b; its judgments read no pjsua output.
	udps, _, err := capture.ReadUDP(filepath.Join("..", "..", "..", "media", "g0b", "testdata", "m01-20261212T125517Z-5ade", "capture", "bridge.pcap"))
	if err != nil {
		t.Fatal(err)
	}
	top := topology.G0b()
	relay, err := top.Relay(top.Sets["ua-a"])
	if err != nil {
		t.Fatal(err)
	}
	d := judge.Direction{CallID: "m01", From: "ua-a", To: "ua-b"}
	js, legs, err := CaptureJudges(udps, "bridge", top, d, 20*time.Second, relay)
	if got := results(js); err != nil || got != "sdp holds, sdp holds, packets holds" || !slices.Contains(js[0].Evidence, "bridge") {
		t.Fatalf("the call: got %s, evidence %v, error %v; want each to hold, from bridge", got, js[0].Evidence, err)
	}
	// ua-a sends one packet straight to ua-b's RTP port.
	direct := udps[len(udps)-1]
	direct.Src, direct.Dst = legs.Caller.RTP, legs.Callee.RTP
	js, _, err = CaptureJudges(append(udps, direct), "bridge", top, d, 20*time.Second, relay)
	if got := results(js); err != nil || got != "sdp holds, sdp holds, packets fail" {
		t.Errorf("a UA to UA datagram: got %s, error %v", got, err)
	}
	if _, _, err := CaptureJudges(udps[:1], "bridge", top, d, 20*time.Second, relay); err == nil {
		t.Error("one datagram: got no error")
	}
}

func results(js []judge.Judgment) string {
	var s string
	for i, j := range js {
		if i > 0 {
			s += ", "
		}
		s += fmt.Sprintf("%s %s", j.Kind, j.Result)
	}
	return s
}
