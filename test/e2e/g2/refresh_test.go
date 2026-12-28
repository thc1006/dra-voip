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

package g2

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

var (
	uaA = netip.MustParseAddrPort("10.77.0.21:5060")
	uaB = netip.MustParseAddrPort("10.77.0.22:5060")
	kam = netip.MustParseAddrPort("10.77.0.10:5060")
)

// refreshed is the SIP of an 11 minute call from ua-a to ua-b, which ua-a
// refreshes by UPDATE every 45 s: four datagrams for each request and its
// 200, first to and from ua-a, then to and from ua-b.
func refreshed() []capture.UDP {
	const timer = "Supported: timer\r\nSession-Expires: 90;refresher=uac\r\n"
	sdp := func(ip string, port int) string {
		return fmt.Sprintf("\r\nv=0\r\nc=IN IP4 %s\r\nm=audio %d RTP/AVP 0 101\r\n", ip, port)
	}
	var out []capture.UDP
	start := time.Date(2026, 12, 27, 4, 0, 0, 0, time.UTC)
	add := func(at time.Duration, method string, n int, more string, bodies ...string) {
		req := fmt.Sprintf("%s sip:ua-b@10.77.0.22 SIP/2.0\r\nCSeq: %d %s\r\n%s", method, n, method, more)
		ok := fmt.Sprintf("SIP/2.0 200 OK\r\nCSeq: %d %s\r\n%s", n, method, more)
		if bodies == nil {
			bodies = []string{"\r\n", "\r\n", "\r\n", "\r\n"}
		}
		for i, u := range []capture.UDP{{Src: uaA, Dst: kam}, {Src: kam, Dst: uaB}, {Src: uaB, Dst: kam}, {Src: kam, Dst: uaA}} {
			u.At = start.Add(at + time.Duration(i)*time.Millisecond)
			u.Payload = []byte([]string{req, req, ok, ok}[i] + bodies[i])
			out = append(out, u)
		}
	}
	add(0, "INVITE", 1, timer, sdp("10.77.0.21", 4000), sdp("10.77.0.31", 30002), sdp("10.77.0.22", 4000), sdp("10.77.0.31", 30000))
	for i := range 14 {
		add(time.Duration(i+1)*45*time.Second, "UPDATE", i+2, timer)
	}
	add(11*time.Minute, "BYE", 16, "")
	return out
}

// edit replaces old by repl in datagrams us, each of which must have it.
func edit(us []capture.UDP, old, repl string) {
	for i, u := range us {
		if !strings.Contains(string(u.Payload), old) {
			panic(fmt.Sprintf("no %q in %q", old, u.Payload))
		}
		us[i].Payload = []byte(strings.Replace(string(u.Payload), old, repl, 1))
	}
}

func TestSessionRefresh(t *testing.T) {
	cut := capture.Stats{IncompleteTail: true}
	// The fifth UPDATE's datagrams are 20 to 23, the BYE's 60 to 63.
	refuse := func(us []capture.UDP) []capture.UDP {
		edit(us[23:24], "200 OK", "488 Not Acceptable Here")
		return slices.Delete(us, 21, 23)
	}
	unanswered := func(us []capture.UDP) []capture.UDP { return slices.Delete(us, 21, 24) }
	for _, tc := range []struct {
		name string
		edit func([]capture.UDP) []capture.UDP
		st   capture.Stats
		want runjson.JudgmentResult
		// in is part of the reasons.
		in string
	}{
		{"refreshed", func(us []capture.UDP) []capture.UDP { return us }, capture.Stats{}, "holds", ""},
		{"refreshed, in a cut capture", func(us []capture.UDP) []capture.UDP { return us }, cut, "void", "inside a record"},
		{"a retransmitted UPDATE", func(us []capture.UDP) []capture.UDP { return slices.Insert(us, 21, us[20]) }, capture.Stats{}, "holds", ""},
		{"a refused UPDATE", refuse, capture.Stats{}, "fail", "488 Not Acceptable Here"},
		{"a refused UPDATE in a cut capture", refuse, cut, "fail", "inside a record"},
		{"an UPDATE without a response", unanswered, capture.Stats{}, "fail", "no final response"},
		{"an UPDATE without a response in a cut capture", unanswered, cut, "void", "inside a record"},
		{"Kamailio answers an UPDATE", func(us []capture.UDP) []capture.UDP { return slices.Delete(us, 21, 23) }, capture.Stats{}, "fail", "the other UA did not answer"},
		{"Kamailio changes the interval", func(us []capture.UDP) []capture.UDP {
			edit(us[1:2], "Expires: 90", "Expires: 1800")
			return us
		}, capture.Stats{}, "fail", "1800"},
		{"Kamailio drops the interval of a 2xx", func(us []capture.UDP) []capture.UDP {
			edit(us[23:24], "Session-Expires: 90;refresher=uac\r\n", "")
			return us
		}, capture.Stats{}, "fail", "sent it with [supported"},
		{"the relay's port moves", func(us []capture.UDP) []capture.UDP {
			edit(us[23:24], "\r\n\r\n", "\r\n\r\nc=IN IP4 10.77.0.31\r\nm=audio 30004 RTP/AVP 0 101\r\n")
			return us
		}, capture.Stats{}, "fail", "30004"},
		{"the relay's address moves", func(us []capture.UDP) []capture.UDP {
			edit(us[23:24], "\r\n\r\n", "\r\n\r\nc=IN IP4 10.77.0.32\r\nm=audio 30000 RTP/AVP 0 101\r\n")
			return us
		}, capture.Stats{}, "fail", "10.77.0.32"},
		{"fewer formats", func(us []capture.UDP) []capture.UDP {
			edit(us[23:24], "\r\n\r\n", "\r\n\r\nc=IN IP4 10.77.0.31\r\nm=audio 30000 RTP/AVP 0\r\n")
			return us
		}, capture.Stats{}, "holds", ""},
		{"Kamailio ends the call", func(us []capture.UDP) []capture.UDP { return slices.Delete(us, 60, 61) }, capture.Stats{}, "fail", "Kamailio ended the call"},
		{"Kamailio ends the call, in a cut capture", func(us []capture.UDP) []capture.UDP { return slices.Delete(us, 60, 61) }, cut, "void", ""},
		{"a refresh by re-INVITE", func(us []capture.UDP) []capture.UDP {
			edit(us[20:22], "UPDATE", "INVITE")
			edit(us[20:24], " UPDATE\r\n", " INVITE\r\n")
			return us
		}, capture.Stats{}, "void", "not a refresh by UPDATE"},
		{"two refreshes missing", func(us []capture.UDP) []capture.UDP { return slices.Delete(us, 20, 28) }, capture.Stats{}, "void", "over the interval"},
		{"the last refreshes missing", func(us []capture.UDP) []capture.UDP { return slices.Delete(us, 52, 60) }, capture.Stats{}, "void", "in the last"},
		{"a call of 9 minutes", func(us []capture.UDP) []capture.UDP {
			for i := 60; i < 64; i++ {
				us[i].At = us[i].At.Add(-2 * time.Minute)
			}
			return slices.Delete(us, 52, 60)
		}, capture.Stats{}, "void", "ended the call after 8m59"},
		{"no BYE", func(us []capture.UDP) []capture.UDP { return us[:60] }, capture.Stats{}, "void", "no BYE"},
		{"no timers", func(us []capture.UDP) []capture.UDP {
			edit(us[:4], "Supported: timer\r\nSession-Expires: 90;refresher=uac\r\n", "")
			return us
		}, capture.Stats{}, "void", "no session interval"},
		{"no 2xx to the INVITE", func(us []capture.UDP) []capture.UDP { return us[:2] }, capture.Stats{}, "fail", "no final response"},
		{"no SIP", func([]capture.UDP) []capture.UDP { return nil }, capture.Stats{}, "void", "no INVITE"},
	} {
		hops, err := hopsOf(tc.edit(refreshed()), topology.G0b(), kam)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if o := sessionRefresh(hops, tc.st, nil); o.Result != tc.want || !strings.Contains(fmt.Sprint(o.Reasons), tc.in) {
			t.Errorf("%s: %s, want %s with %q: %v", tc.name, o.Result, tc.want, tc.in, o.Reasons)
		}
	}
}

func TestFailOrVoid(t *testing.T) {
	for _, tc := range []struct {
		fails, voids []string
		fail, void   bool
	}{{nil, nil, false, false}, {[]string{"moved"}, nil, true, false}, {nil, []string{"cut"}, false, true}, {[]string{"moved"}, []string{"cut"}, true, false}} {
		fail, void := failOrVoid(g1.NewObservation(refresh, tc.fails, tc.voids))
		if (fail != nil) != tc.fail || (void != nil) != tc.void {
			t.Errorf("fails %q, voids %q: fail %v, void %v; want %t, %t", tc.fails, tc.voids, fail, void, tc.fail, tc.void)
		}
	}
}

// A run without the call's own files does not fail for them.
func TestRefreshedUnread(t *testing.T) {
	fail, void := Refreshed(passing().write(t))
	if fail != nil || void == nil || !strings.Contains(void.Error(), "call.json") || !strings.Contains(void.Error(), "run.json") {
		t.Errorf("Refreshed() = %v, %v; want call.json and run.json in void alone", fail, void)
	}
	formal, err := os.ReadFile("../../media/runjson/testdata/lab-formal.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ run, want string }{
		{"garbled", "invalid character"},
		{string(formal), "m15-session-refresh void"}, // there is no capture
	} {
		dir := passing().write(t)
		if err := os.WriteFile(filepath.Join(dir, "call/run.json"), []byte(tc.run), 0o644); err != nil {
			t.Fatal(err)
		}
		if fail, void := Refreshed(dir); fail != nil || void == nil || !strings.Contains(void.Error(), tc.want) {
			t.Errorf("Refreshed() with run.json %.9q = %v, %v; want %q in void alone", tc.run, fail, void, tc.want)
		}
	}
}

// A lab call without session timers shows nothing of refreshes, nor does a
// run whose capture is missing or lost packets.
func TestCallRefresh(t *testing.T) {
	pcap := filepath.Join("..", "..", "media", "g0b", "testdata", "m01-20261212T125517Z-5ade", "capture", "bridge.pcap")
	b, err := os.ReadFile(pcap)
	_, st, rerr := capture.ReadUDP(pcap)
	if err := errors.Join(err, rerr); err != nil {
		t.Fatal(err)
	}
	call := writeFiles(t, map[string]any{"topology.json": topology.G0b(), "capture/bridge.pcap": string(b)})
	for _, tc := range []struct {
		name, dir, in string
		frames        int
	}{
		{"M01's call", call, "no session interval", st.Frames},
		{"M01's call with a frame lost", call, "frames", st.Frames + 1},
		{"no capture", t.TempDir(), "bridge.pcap", 0},
	} {
		if o := callRefresh(tc.dir, m15Run(runjson.Verdict{}, tc.frames)); o.Result != "void" || !strings.Contains(fmt.Sprint(o.Reasons), tc.in) {
			t.Errorf("%s: %s, want void with %q: %v", tc.name, o.Result, tc.in, o.Reasons)
		}
	}
}
