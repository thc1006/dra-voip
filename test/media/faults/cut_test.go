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

package faults

import (
	"io"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestCutUA(t *testing.T) {
	want := []string{
		`bye-to-ua-b sip-drop iifname "lm-cp" ip daddr 10.77.0.22 udp dport 5060 @th,64,32 0x42594520`,
		`bye-from-ua-b sip-drop iifname "lm-ua-2" ip daddr 10.77.0.10 udp dport 5060 @th,64,32 0x42594520`,
		`media-ua-b port-block iifname "lm-ua-2" ip saddr 10.77.0.22 udp sport 4000-4001`,
	}
	for media, want := range map[bool][]string{false: want[:2], true: want} {
		steps, err := CutUA(topology.G0b(), lab.G0b(), "ua-b", media, time.Minute)
		if err != nil || len(steps) != len(want) {
			t.Fatalf("CutUA(media %v) = %+v, %v; want %q", media, steps, err, want)
		}
		for i, s := range steps {
			if got := s.ID + " " + string(s.Kind) + " " + s.Match; got != want[i] || s.On != 0 || s.Off != time.Minute {
				t.Errorf("CutUA(media %v) step %d = %+v, want %q from 0 to 1m", media, i, s, want[i])
			}
		}
		// The lab table's checks take each step.
		if _, err := DryRun(t.Context(), t.TempDir(), steps, io.Discard); err != nil {
			t.Errorf("DryRun of CutUA(media %v): %v", media, err)
		}
	}
	if _, err := CutUA(topology.G0b(), lab.G0b(), "ua-x", true, time.Minute); err == nil {
		t.Error("CutUA() of a UA the lab does not have = nil error")
	}
}
