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
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
)

var m01 = Call{"ua-a", "ua-b", 20 * time.Second}

// pjsuaCommon is the shared pjsua argument list, in order, for the given
// address and duration.
func pjsuaCommon(ip, duration string) []string {
	return []string{
		"--null-audio", "--clock-rate=8000", "--play-file=/in/tone.wav", "--auto-play",
		"--rec-file=/run/pjsua/rec.wav", "--auto-rec", "--no-vad", "--dis-codec=*", "--add-codec=PCMU",
		"--use-timer=0", "--bound-addr=" + ip, "--ip-addr=" + ip, "--rtp-port=4000",
		"--duration=" + duration, "--outbound=sip:10.77.10.5;lr", "--jb-max-size=500", "--ptime=20",
		"--no-tcp", "--log-file=/run/pjsua/pjsua.log", "--log-level=5",
	}
}

func TestCallerArgs(t *testing.T) {
	got, err := CallerArgs(topology.G0a(), m01)
	if err != nil {
		t.Fatal(err)
	}
	want := append(pjsuaCommon("10.77.10.21", "20"), "--id=sip:ua-a@10.77.10.21", "sip:ua-b@10.77.10.22")
	if !slices.Equal(got, want) {
		t.Errorf("CallerArgs\n got %q\nwant %q", got, want)
	}
}

// A UA with credentials registers at the registrar and calls through it.
func TestRegistrarArgs(t *testing.T) {
	g := topology.G0a()
	g.Registrar, g.Realm = netip.MustParseAddr("10.77.10.40"), "voip.test"
	g.UAs[0].Auth = &topology.Auth{User: "alice", Password: "test-password-a"}
	g.UAs[1].Auth = &topology.Auth{User: "bob", Password: "test-password-b"}
	got, err := CallerArgs(g, m01)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--outbound=sip:10.77.10.40;lr", "--id=sip:alice@voip.test", "--registrar=sip:10.77.10.40",
		"--realm=voip.test", "--username=alice", "--password=***"}
	missing := slices.DeleteFunc(want, func(a string) bool { return slices.Contains(got, a) })
	if len(missing) > 0 || got[len(got)-1] != "sip:bob@voip.test" || slices.Contains(got, "--outbound=sip:10.77.10.5;lr") {
		t.Errorf("CallerArgs %q: missing %q, or the call is not to sip:bob@voip.test through the registrar", got, missing)
	}
	for name, change := range map[string]func(*topology.Topology){
		"realm":    func(g *topology.Topology) { g.Realm = "" },
		"login":    func(g *topology.Topology) { g.UAs[1].Auth = nil },
		"user":     func(g *topology.Topology) { g.UAs[1].Auth = &topology.Auth{Password: "test-password-b"} },
		"password": func(g *topology.Topology) { g.UAs[1].Auth = &topology.Auth{User: "bob"} },
	} {
		bad := g
		bad.UAs = slices.Clone(g.UAs)
		change(&bad)
		if _, err := CalleeArgs(bad, m01); err == nil || !strings.Contains(err.Error(), "has no SIP user and password") {
			t.Errorf("CalleeArgs without a %s: %v, want an error", name, err)
		}
	}
	if _, _, err := ForkArgs(g, m01, Fork{To: "ua-d"}); err == nil || !strings.Contains(err.Error(), "ua-d has no SIP user and password") {
		t.Errorf("ForkArgs to ua-d, which has no login: %v, want an error", err)
	}
}

func TestCalleeArgs(t *testing.T) {
	got, err := CalleeArgs(topology.G0a(), m01)
	if err != nil {
		t.Fatal(err)
	}
	want := append(pjsuaCommon("10.77.10.22", "30"), "--id=sip:ua-b@10.77.10.22", "--auto-answer=200")
	if !slices.Equal(got, want) {
		t.Errorf("CalleeArgs\n got %q\nwant %q", got, want)
	}
}

func TestForkArgs(t *testing.T) {
	calleeBase := append(pjsuaCommon("10.77.10.22", "30"), "--id=sip:ua-b@10.77.10.22")
	toBase := append(pjsuaCommon("10.77.10.24", "30"), "--id=sip:ua-d@10.77.10.24")
	for _, tc := range []struct {
		toAnswers        bool
		calleeEnd, toEnd string
	}{
		{false, "--auto-answer=200", "--auto-answer=180"},
		{true, "--auto-answer=180", "--auto-answer=200"},
	} {
		callee, to, err := ForkArgs(topology.G0a(), m01, Fork{To: "ua-d", ToAnswers: tc.toAnswers})
		if err != nil {
			t.Fatal(err)
		}
		if want := append(slices.Clone(calleeBase), tc.calleeEnd); !slices.Equal(callee, want) {
			t.Errorf("ToAnswers %v: callee\n got %q\nwant %q", tc.toAnswers, callee, want)
		}
		if want := append(slices.Clone(toBase), tc.toEnd); !slices.Equal(to, want) {
			t.Errorf("ToAnswers %v: ua-d\n got %q\nwant %q", tc.toAnswers, to, want)
		}
	}
}

func TestForkArgsRefuses(t *testing.T) {
	sameTone := topology.G0a()
	d := slices.IndexFunc(sameTone.UAs, func(u topology.UA) bool { return u.Name == "ua-d" })
	sameTone.UAs[d].Tone = 1
	noTone, lowTone := topology.G0a(), topology.G0a()
	noTone.UAs[d].Tone, lowTone.UAs[d].Tone = len(tone.Frequencies), -1
	for name, tc := range map[string]struct {
		g  topology.Topology
		to string
	}{
		"caller":          {topology.G0a(), "ua-a"},
		"callee":          {topology.G0a(), "ua-b"},
		"unknown":         {topology.G0a(), "ua-x"},
		"callee tone":     {sameTone, "ua-d"},
		"tone past table": {noTone, "ua-d"},
		"negative tone":   {lowTone, "ua-d"},
	} {
		if _, _, err := ForkArgs(tc.g, m01, Fork{To: tc.to}); err == nil {
			t.Errorf("%s: ForkArgs accepted a fork to %s", name, tc.to)
		}
	}
}

func TestRelayArgs(t *testing.T) {
	r, err := topology.G0a().Relay(1)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"rtpengine", "--config-file=none", "--foreground", "--log-stderr", "--table=-1",
		"--interface=10.77.10.11!10.77.10.11", "--port-min=20000", "--port-max=20255",
		"--listen-ng=10.77.10.11:25001",
	}
	if got := RelayArgs(r); !slices.Equal(got, want) {
		t.Errorf("RelayArgs\n got %q\nwant %q", got, want)
	}
}

func TestRelayArgsWrongAddress(t *testing.T) {
	g := topology.G0a()
	r, err := g.Relay(1)
	if err != nil {
		t.Fatal(err)
	}
	want := RelayArgs(r)
	want[slices.Index(want, "--interface=10.77.10.11!10.77.10.11")] = "--interface=10.77.10.11!192.0.2.1"
	if got := AdvertisingRelayArgs(r, WrongAdvertisedIP); !slices.Equal(got, want) {
		t.Errorf("AdvertisingRelayArgs\n got %q\nwant %q", got, want)
	}
	// Unreachable from the internal network, and no other relay's address.
	if !netip.MustParsePrefix("192.0.2.0/24").Contains(WrongAdvertisedIP) || g.Subnet.Contains(WrongAdvertisedIP) {
		t.Errorf("WrongAdvertisedIP %v is not a TEST-NET-1 address outside %v", WrongAdvertisedIP, g.Subnet)
	}
}

func TestKamailioArgs(t *testing.T) {
	if got, want := KamailioArgs(false), []string{"-f", "/cfg/g0.cfg"}; !slices.Equal(got, want) {
		t.Errorf("KamailioArgs(false) = %q, want %q", got, want)
	}
	if got, want := KamailioArgs(true), []string{"-c", "-f", "/cfg/g0.cfg"}; !slices.Equal(got, want) {
		t.Errorf("KamailioArgs(true) = %q, want %q", got, want)
	}
}

func TestCallLimits(t *testing.T) {
	for _, c := range []Call{
		{"ua-a", "ua-b", 20500 * time.Millisecond},
		{"ua-a", "ua-b", 4 * time.Second},
		{"ua-a", "ua-b", 31 * time.Minute},
		{"ua-x", "ua-b", 20 * time.Second},
		{"ua-a", "ua-x", 20 * time.Second},
		{"ua-a", "ua-a", 20 * time.Second},
	} {
		if _, err := CallerArgs(topology.G0a(), c); err == nil {
			t.Errorf("CallerArgs accepted %+v", c)
		}
		if _, err := CalleeArgs(topology.G0a(), c); err == nil {
			t.Errorf("CalleeArgs accepted %+v", c)
		}
	}
	for _, d := range []time.Duration{5 * time.Second, 30 * time.Minute} {
		if _, err := CallerArgs(topology.G0a(), Call{"ua-a", "ua-b", d}); err != nil {
			t.Errorf("%v: %v", d, err)
		}
	}
}

func TestCallSIPPort(t *testing.T) {
	// pjsua's arguments and URIs carry no port, so pjsua uses 5060.
	g := topology.G0a()
	g.SIPPort = 5070
	if _, err := CallerArgs(g, m01); err == nil || !strings.Contains(err.Error(), "5070") {
		t.Errorf("CallerArgs with SIP port 5070: %v, want an error", err)
	}
}

func TestCallTones(t *testing.T) {
	// ua-b given ua-a's tone, then tones that do not exist.
	for _, tone := range []int{0, -1, 4} {
		g := topology.G0a()
		g.UAs[slices.IndexFunc(g.UAs, func(u topology.UA) bool { return u.Name == "ua-b" })].Tone = tone
		if _, err := CallerArgs(g, m01); err == nil {
			t.Errorf("CallerArgs accepted ua-b with tone %d", tone)
		}
	}
}

// TestImageCalleeArgs keeps the arguments the pjsua image's build checks
// its jitter buffer options with those of a G0a callee.
func TestImageCalleeArgs(t *testing.T) {
	b, err := os.ReadFile("../../../images/pjsua/g0a-callee-args.txt")
	if err != nil {
		t.Fatal(err)
	}
	args, err := CalleeArgs(topology.G0a(), m01)
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Join(args, "\n") + "\n"; string(b) != want {
		t.Errorf("images/pjsua/g0a-callee-args.txt\n got %q\nwant %q", b, want)
	}
}
