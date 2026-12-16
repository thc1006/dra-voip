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
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

func TestDryRun(t *testing.T) {
	bye := `iifname "lm-cp" ip daddr 10.77.0.22 udp dport 5060 @th,64,32 0x42594520`
	media := `iifname "lm-ua-2" ip saddr 10.77.0.22 udp sport 4000-4001`
	steps := []Step{
		{ID: "bye-b", Kind: "sip-drop", Match: bye, Off: 95 * time.Second},
		{ID: "media-b", Kind: "port-block", Match: media, On: 20 * time.Second, Off: 95 * time.Second},
		{ID: "elsewhere", Kind: "port-block", Match: `iifname "eth0" ip saddr 10.77.0.22`, On: 30 * time.Second},
	}
	var log strings.Builder
	ins, err := DryRun(t.Context(), t.TempDir(), steps, &log)
	if err != nil {
		t.Fatal(err)
	}
	const pre = "rule bridge dravoip_lab pre "
	want := "+0s inject bye-b add " + pre + bye + ` counter drop comment "dravoip:bye-b"` + "\n" +
		"+20s inject media-b add " + pre + media + ` counter drop comment "dravoip:media-b"` + "\n" +
		"+1m35s list list table bridge dravoip_lab\n" +
		"+1m35s inject bye-b-off replace " + pre + "handle 1 " + bye + ` counter comment "dravoip:bye-b"` + "\n" +
		"+1m35s list list table bridge dravoip_lab\n" +
		"+1m35s inject media-b-off replace " + pre + "handle 2 " + media + ` counter comment "dravoip:media-b"` + "\n"
	if log.String() != want {
		t.Errorf("log\n%s\nwant\n%s", log.String(), want)
	}
	var got []string
	for _, in := range ins {
		got = append(got, fmt.Sprintf("%s %t %v", in.ID, in.Observed, in.NFTCounter))
	}
	if g := strings.Join(got, ", "); g != "bye-b true &{0 0}, media-b true &{0 0}, elsewhere false <nil>, bye-b-off true <nil>, media-b-off true <nil>" {
		t.Errorf("records %s", g)
	}
	if r := ins[2].NotObservedReason; !strings.Contains(r, "a lab tap") {
		t.Errorf("the drop on eth0 was not refused by the lab table's check: %q", r)
	}
}

// A drop without a release is still held at the end, and the dry run
// reads its count as a run on the lab does.
func TestDryRunCountsHeld(t *testing.T) {
	media := `iifname "lm-ua-2" ip saddr 10.77.0.22 udp sport 4000-4001`
	ins, err := DryRun(t.Context(), t.TempDir(), []Step{{ID: "media-b", Kind: "port-block", Match: media, On: 20 * time.Second}}, io.Discard)
	if err != nil || len(ins) != 1 || ins[0].NFTCounter == nil {
		t.Errorf("DryRun = %+v, %v; want media-b with its count", ins, err)
	}
}

// A cut of a tap drops what comes from it in the lab table's chain pre and
// what goes to it in chain post, the lab table's out chain.
func TestDryRunCut(t *testing.T) {
	steps := []Step{
		{ID: "cut-worker-a", Kind: "port-block", Match: `iifname "lg-worker-a"`, On: time.Second, Off: 2 * time.Second},
		{ID: "cut-worker-a-in", Kind: "port-block", Match: `oifname "lg-worker-a"`, On: time.Second, Off: 2 * time.Second},
	}
	var log strings.Builder
	ins, err := DryRun(t.Context(), t.TempDir(), steps, &log)
	for _, want := range []string{
		`inject cut-worker-a add rule bridge dravoip_lab pre iifname "lg-worker-a" counter drop comment "dravoip:cut-worker-a"`,
		`inject cut-worker-a-in add rule bridge dravoip_lab post oifname "lg-worker-a" counter drop comment "dravoip:cut-worker-a-in"`,
	} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("log lacks %s:\n%s", want, log.String())
		}
	}
	if err != nil || len(ins) != 4 || !ins[0].Observed || !ins[1].Observed {
		t.Errorf("DryRun = %+v, %v; want both drops taken and released", ins, err)
	}
}
