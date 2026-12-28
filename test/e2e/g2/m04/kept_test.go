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

package m04

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	resourceapi "k8s.io/api/resource/v1"
)

func TestKept(t *testing.T) {
	av := addAt.Add(10 * time.Second)
	// samples are a sample a second from 10 s before the addition to 10 s
	// after av, as call A had them.
	samples := func() []Sample {
		var out []Sample
		for at := addAt.Add(-10 * time.Second); !at.After(av.Add(10 * time.Second)); at = at.Add(time.Second) {
			out = append(out, Sample{At: float64(at.Unix()), Device: "b1", EndpointSHA: "e3b0", ClaimUID: "u1", Epoch: "e1",
				Phase: "Registrable", SetClaimUID: "u1", SetEpoch: "e1", SetMember: "relay-1"})
		}
		return out
	}
	b := []byte(`{"at": 1797768021.5, "device": "b1", "endpointSHA": "e3b0", "phase": "Registrable"}` + "\n")
	if s, err := ReadSamples(b); err != nil || len(s) != 1 || s[0].Device != "b1" || s[0].At != 1797768021.5 {
		t.Errorf("ReadSamples() = %+v, %v; want one sample of b1 at 1797768021.5", s, err)
	}
	for _, tc := range []struct {
		name   string
		change func(s []Sample) []Sample
		want   string // in the error; "" for none
		void   bool
	}{
		{name: "passes", change: func(s []Sample) []Sample { return s }},
		{name: "endpoint.json changed in the step", change: func(s []Sample) []Sample { s[15].EndpointSHA = "9f86"; return s },
			want: "at 12:00:26.000 {At:0 Device:b1 EndpointSHA:9f86"},
		{name: "changed before the margin", change: func(s []Sample) []Sample { s[2].EndpointSHA = "9f86"; return s }},
		{name: "set 1 under another epoch", change: func(s []Sample) []Sample { s[20].SetEpoch = "e2"; return s },
			want: "at 12:00:31.000"},
		{name: "relay-1 Draining", change: func(s []Sample) []Sample {
			for i := range s {
				s[i].Phase = "Draining"
			}
			return s
		}, want: `relay-1 was "Draining"`},
		{name: "a gap", change: func(s []Sample) []Sample { return append(s[:12], s[16:]...) },
			want: "no sample from 12:00:22.000 to 12:00:27.000", void: true},
		{name: "ends before av", change: func(s []Sample) []Sample { return s[:15] },
			want: "the samples do not cover 12:00:16.000 to 12:00:36.000", void: true},
		{name: "a gap and a change", change: func(s []Sample) []Sample { s[20].SetEpoch = "e2"; return append(s[:12], s[16:]...) },
			want: "at 12:00:31.000"},
		{name: "a sample every 1.07 s", change: func(s []Sample) []Sample {
			// As a loaded driver samples: none from the window's start to 1.02 s after it.
			start := float64(addAt.Add(-Margin).Unix()) - 0.05 - 5*1.07
			for i := range s {
				s[i].At = start + 1.07*float64(i)
			}
			return s
		}},
		{name: "endpoint.json absent in every sample", change: func(s []Sample) []Sample {
			for i := range s {
				s[i].EndpointSHA = "absent"
			}
			return s
		}, want: "at 12:00:16.000 call A lacked an item"},
		{name: "set 1 gone in every sample", change: func(s []Sample) []Sample {
			for i := range s {
				s[i].SetClaimUID, s[i].SetEpoch, s[i].SetMember = "", "", ""
			}
			return s
		}, want: "call A lacked an item"},
		{name: "another device", change: func(s []Sample) []Sample {
			for i := range s {
				s[i].Device = "b2"
			}
			return s
		}, want: "call A had device b2 of claim u1, want b1 of u1"},
		{name: "another device later", change: func(s []Sample) []Sample { s[20].Device = "b2"; return s },
			want: "at 12:00:31.000 call A had device b2 of claim u1, want b1 of u1"},
		{name: "another claim", change: func(s []Sample) []Sample {
			for i := range s {
				s[i].ClaimUID = "u2"
			}
			return s
		}, want: "want b1 of u1"},
		{name: "starts after the window", change: func(s []Sample) []Sample { return s[8:] }, want: "the samples do not cover", void: true},
		{name: "no samples", change: func([]Sample) []Sample { return nil }, want: "the samples do not cover", void: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Kept(tc.change(samples()), addAt, av, "b1", "u1")
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) || errors.Is(err, ErrVoid) != tc.void {
				t.Errorf("Kept() = %v, want %q, void %v", err, tc.want, tc.void)
			}
		})
	}
}

func TestGained(t *testing.T) {
	slice := func(names ...string) resourceapi.ResourceSlice {
		var s resourceapi.ResourceSlice
		for _, n := range names {
			s.Spec.Devices = append(s.Spec.Devices, resourceapi.Device{Name: n})
		}
		return s
	}
	// taint gives the first device of s the state taint value.
	taint := func(s resourceapi.ResourceSlice, value string) resourceapi.ResourceSlice {
		s.Spec.Devices[0].Taints = []resourceapi.DeviceTaint{{Key: "dra.voip/state", Value: value, Effect: resourceapi.DeviceTaintEffectNoSchedule}}
		return s
	}
	before := []resourceapi.ResourceSlice{taint(slice("b1"), "Serving")}
	for _, tc := range []struct {
		name  string
		kept  []string // b1 when nil
		after []resourceapi.ResourceSlice
		want  string // in the error; "" for none
	}{
		{name: "passes", after: []resourceapi.ResourceSlice{taint(slice("b1", "b2"), "Serving")}},
		{name: "in two slices", after: []resourceapi.ResourceSlice{taint(slice("b1"), "Serving"), slice("b2")}},
		{name: "old device renamed", after: []resourceapi.ResourceSlice{taint(slice("b1x", "b2"), "Serving")}, want: "device b1 is gone"},
		{name: "two new devices", after: []resourceapi.ResourceSlice{taint(slice("b1", "b2", "b9"), "Serving")}, want: "added devices [b2 b9]"},
		{name: "no new device", after: before, want: "added devices []"},
		{name: "block 1 quarantined", after: []resourceapi.ResourceSlice{taint(slice("b1", "b2"), "Quarantined")},
			want: "device b1 had taints"},
		{name: "block 1's taint gone", after: []resourceapi.ResourceSlice{slice("b1", "b2")}, want: "device b1 had taints"},
		{name: "a second kept device's taint gone", kept: []string{"b1", "w"}, after: []resourceapi.ResourceSlice{taint(slice("b1", "b2"), "Serving"), slice("w")},
			want: "device w had taints"},
	} {
		kept := tc.kept
		if kept == nil {
			kept = []string{"b1"}
		}
		b := before
		if len(kept) > 1 {
			b = append(slices.Clone(before), taint(slice("w"), "Serving"))
		}
		if err := Gained(b, tc.after, "b2", kept...); tc.want == "" && err != nil ||
			tc.want != "" && (err == nil || !strings.Contains(fmt.Sprint(err), tc.want)) {
			t.Errorf("%s: Gained() = %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestUnmoved(t *testing.T) {
	read := func(ua string) string {
		b, err := os.ReadFile("testdata/pass/call-a/" + ua + "/out/pjsua.log")
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	caller, callee := read("ua-a"), read("ua-b")
	// message is a SIP message of call A as testdata's pjsua logs have it.
	message := func(dir, at, start, cseq, sdp string) string {
		return fmt.Sprintf("%s %22s  %s 400 bytes msg:\n%s\r\nCall-ID: a1\r\nCSeq: %s\r\nFrom: <sip:ua-a@10.89.0.221>;tag=f\r\n"+
			"To: <sip:ua-b@10.89.0.222>;tag=t\r\nContent-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s\n--end msg--\n",
			at, "pjsua_core.c", dir, start, cseq, len(sdp), sdp)
	}
	sdp := "v=0\r\no=- 1 2 IN IP4 10.89.0.99\r\ns=-\r\nc=IN IP4 10.89.0.99\r\nt=0 0\r\nm=audio 9999 RTP/AVP 0\r\n"
	// The reviewer's probe: a re-INVITE moves call A to 10.89.0.99:9999.
	reinvite := message("TX", "12:01:00.000", "INVITE sip:ua-b@10.89.0.222 SIP/2.0", "3 INVITE", sdp) +
		message("RX", "12:01:00.100", "SIP/2.0 200 OK", "3 INVITE", sdp)
	torn := "12:01:01.123 "
	update := message("RX", "12:01:00.000", "UPDATE sip:ua-b@10.89.0.222 SIP/2.0", "2 UPDATE", sdp)
	for _, tc := range []struct {
		name, caller, callee, want string
		cut                        bool // the logs are not whole
	}{
		{name: "passes", caller: caller, callee: callee},
		{name: "cut, re-INVITE", caller: caller + reinvite, callee: callee, cut: true, want: "ua-a's log has 2 INVITEs and 2 answers"},
		{name: "cut, UPDATE", caller: caller, callee: callee + update, cut: true, want: "ua-b's log has an UPDATE of call A"},
		{name: "cut, empty callee log", caller: caller, cut: true},
		{name: "cut, empty callee log, re-INVITE", caller: caller + reinvite, cut: true, want: "ua-a's log has 2 INVITEs and 2 answers"},
		{name: "cut, empty caller log", callee: callee, cut: true},
		{name: "cut, unreadable callee log", caller: caller, callee: "no time\n", cut: true},
		{name: "cut, unreadable callee log, re-INVITE", caller: caller + reinvite, callee: "no time\n", cut: true, want: "ua-a's log has 2 INVITEs and 2 answers"},
		{name: "cut inside a prefix", caller: caller + torn, callee: callee + torn, cut: true},
		{name: "cut inside a prefix, re-INVITE", caller: caller + reinvite + torn, callee: callee, cut: true, want: "ua-a's log has 2 INVITEs and 2 answers"},
		{name: "cut inside a prefix, UPDATE", caller: caller, callee: callee + update + torn, cut: true, want: "ua-b's log has an UPDATE of call A"},
		{name: "re-INVITE to 10.89.0.99:9999", caller: caller + reinvite, callee: callee, want: "ua-a's log has 2 INVITEs and 2 answers"},
		{name: "UPDATE", caller: caller, callee: callee + update, want: "ua-b's log has an UPDATE of call A"},
		{name: "empty callee log", caller: caller, want: "callee: callee got no INVITE of the call"},
	} {
		err := Unmoved([]byte(tc.caller), []byte(tc.callee), addAt, !tc.cut)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: Unmoved() = %v, want %q", tc.name, err, tc.want)
		}
	}
}
