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

package g0a

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
)

// connectOnCapture has d's connect return, as WaitConnect does, only once
// the capture holds a datagram: the fake tcpdump's call reaches bridge.pcap
// through a pipe, and the later calls read the capture at once.
func connectOnCapture(d *deps) {
	connect := d.waitConnect
	d.waitConnect = func(ctx context.Context, pcap string, callee netip.AddrPort, ended <-chan struct{}, wait time.Duration) (time.Time, error) {
		end := time.After(10 * time.Second)
		for {
			if udps, _, err := capture.ReadUDP(pcap); err == nil && len(udps) > 0 {
				return connect(ctx, pcap, callee, ended, wait)
			}
			select {
			case <-end:
				return time.Time{}, errors.New("no datagram in the capture after 10s")
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
}

func TestRunReuse(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1764806400, 0)}
	f := m01Host(t)
	d, log := portBlockDeps(t, f, clk)
	connectOnCapture(&d)
	dir := runDir(t)
	reads := 0
	done := func(udps []capture.UDP) bool {
		reads++
		return len(udps) == 0
	}
	later := Call{"ua-c", "ua-d", 5 * time.Second}
	s, err := runReuse(t.Context(), d, dir, "r1", m01, later, []string{"strict-source"}, []string{"strict-source", "endpoint-learning-off"}, 3, "/bin/nftclock", done)
	if err != nil {
		t.Fatal(err)
	}
	c := f.calls()
	place := "exec dravoip-g0a-ua-c sh -c printf 'm\\n%s\\n' \"$1\" > /run/pjsua/stdin sh sip:ua-d@10.77.10.24"
	callsInOrder(t, c, run("ua-b "), "nft start run -i --rm --pull=never --name dravoip-g0a-nft-helper", run("ua-a "),
		"connected", "sleep 22s", run("ua-d "), run("ua-c "), "sleep 8s", place)
	argvHas(t, c, "nft start ", "--network container:dravoip-g0a-ua-b")
	argvHas(t, c, run("ua-b "), "--duration=70 ", "--auto-answer=200")
	argvHas(t, c, run("ua-a "), "--duration=20 ", " sip:ua-b@10.77.10.22")
	argvHas(t, c, run("ua-d "), "--duration=42 ", "--auto-answer=200")
	argvHas(t, c, run("ua-c "), "--duration=5 ", " sip:ua-d@10.77.10.24")
	n := 0
	for _, call := range c {
		if call == place {
			n++
		}
	}
	if n != 2 || reads != 3 {
		t.Errorf("placed %d calls after the first, read the capture %d times; want 2 and 3", n, reads)
	}
	for _, ua := range []string{"ua-a", "ua-b", "ua-c", "ua-d"} {
		callsInOrder(t, c, place, "wait dravoip-g0a-"+ua)
	}
	b, _ := os.ReadFile(log)
	rule := `add rule inet dravoip in ip daddr 10.77.10.22 udp dport 5060 @th,64,32 0x42594520 counter drop comment "dravoip:bye-drop"`
	if !strings.Contains(string(b), "inject bye-drop "+rule+"\n") {
		t.Errorf("nftclock got:\n%s\nwant the inject of %s", b, rule)
	}
	if in := s.Call.Injections; len(in) != 1 || in[0].Kind != "sip-drop" || in[0].Rule != rule {
		t.Errorf("injections %+v, want the BYE drop", in)
	}
	want := "\"replace-origin strict-source\"\n#!define G0_ANSWER_FLAGS \"replace-origin strict-source endpoint-learning-off\"\n"
	if b, err := os.ReadFile(filepath.Join(dir, "kamailio/g0-variant.cfg")); err != nil || !strings.Contains(string(b), want) {
		t.Errorf("g0-variant.cfg %q, %v; want the offer and answer flags", b, err)
	}

	// done ends the calls at its first yes.
	reads = 0
	f = m01Host(t)
	d, _ = portBlockDeps(t, f, clk)
	connectOnCapture(&d)
	if _, err := runReuse(t.Context(), d, runDir(t), "r1", m01, later, nil, nil, 3, "/bin/nftclock", func([]capture.UDP) bool { reads++; return true }); err != nil {
		t.Fatal(err)
	}
	for _, call := range f.calls() {
		if call == place || reads != 1 {
			t.Fatalf("placed a call after done, or read the capture %d times", reads)
		}
	}
}
