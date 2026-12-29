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

package sipua

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// readTestdata reads the script name in testdata, if any, with each
// trigger file made in dir.
func readTestdata(t *testing.T, dir, name string) []Step {
	t.Helper()
	if name == "" {
		return nil
	}
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	steps, err := ReadScript(f)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	for i, s := range steps {
		if s.File == "" {
			continue
		}
		steps[i].File = filepath.Join(dir, filepath.Base(s.File))
		if err := os.WriteFile(steps[i].File, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return steps
}

// outside488 refuses with 488 each re-INVITE that offers PCMA or video, as
// Kamailio does one outside its profile.
func outside488(m Msg) string {
	if strings.Contains(m.Body, "PCMA") || strings.Contains(m.Body, "m=video") {
		return "488 Not Acceptable Here"
	}
	return ""
}

// TestScripts runs the scripts in testdata that the cases M06, M08,
// M09-MVP, M13 and NG13 to NG15 give the UAs, across the fake proxy, with
// every trigger file there from the start.
func TestScripts(t *testing.T) {
	for _, tc := range []struct {
		name           string
		caller, callee string // the callee only answers without a script
		refuse         func(Msg) string
		callerResults  []string
		calleeResults  []string
		offers         []string      // in the SDP of each re-INVITE
		late           time.Duration // from each re-INVITE to its refusal, at least
		answered       int           // the re-INVITEs that the callee answers with 200
	}{
		{
			name: "m13 refuse", caller: "m13-ua-a.json", callee: "m13-refuse-ua-b.json", refuse: func(Msg) string { return "" },
			callerResults: []string{"SIP/2.0 200 OK", "SIP/2.0 488 Not Acceptable Here", "SIP/2.0 491 Request Pending", "SIP/2.0 200 OK"},
			calleeResults: []string{"SIP/2.0 488 Not Acceptable Here", "SIP/2.0 491 Request Pending"},
			offers:        []string{"a=sendonly", "a=sendonly"},
		},
		{
			name: "m13 slow-refusal", caller: "m13-ua-a.json", callee: "m13-slow-refusal-ua-b.json", refuse: func(Msg) string { return "" },
			callerResults: []string{"SIP/2.0 200 OK", "SIP/2.0 488 Not Acceptable Here", "SIP/2.0 491 Request Pending", "SIP/2.0 200 OK"},
			calleeResults: []string{"SIP/2.0 488 Not Acceptable Here", "SIP/2.0 491 Request Pending"},
			offers:        []string{"a=sendonly", "a=sendonly"},
			late:          2 * time.Second,
		},
		{
			name: "ng15 killed", caller: "ng15-killed-ua-a.json", callee: "ng15-killed-ua-b.json", refuse: func(Msg) string { return "" },
			callerResults: []string{"SIP/2.0 200 OK", "SIP/2.0 488 Not Acceptable Here", "SIP/2.0 200 OK"},
			calleeResults: []string{"SIP/2.0 488 Not Acceptable Here"},
			offers:        []string{"a=sendonly"},
			late:          2 * time.Second,
		},
		{
			name: "ng15 late", caller: "ng15-late-ua-a.json", callee: "m13-refuse-ua-b.json", refuse: func(Msg) string { return "" },
			callerResults: []string{"SIP/2.0 200 OK", "SIP/2.0 488 Not Acceptable Here", "SIP/2.0 491 Request Pending", "SIP/2.0 200 OK"},
			calleeResults: []string{"SIP/2.0 488 Not Acceptable Here", "SIP/2.0 491 Request Pending"},
			offers:        []string{"a=sendonly", "a=sendonly"},
		},
		{
			name: "ng15 past-drain", caller: "ng15-past-drain-ua-a.json", callee: "ng15-killed-ua-b.json", refuse: func(Msg) string { return "" },
			callerResults: []string{"SIP/2.0 200 OK", "SIP/2.0 488 Not Acceptable Here", "SIP/2.0 200 OK"},
			calleeResults: []string{"SIP/2.0 488 Not Acceptable Here"},
			offers:        []string{"a=sendonly"},
			late:          2 * time.Second,
		},
		{
			name: "ng13 refused", caller: "ng13-refused-ua-a.json", refuse: reinvites488,
			callerResults: []string{"SIP/2.0 200 OK", "SIP/2.0 488 Not Acceptable Here", "SIP/2.0 488 Not Acceptable Here", "SIP/2.0 200 OK"},
			offers:        []string{"RTP/AVP 8\r\na=rtpmap:8 PCMA/8000\r\n", "m=video 4002 RTP/AVP 96\r\n"},
		},
		{
			name: "bystander", caller: "bystander-ua-a.json", refuse: func(Msg) string { return "" },
			callerResults: []string{"SIP/2.0 200 OK", "SIP/2.0 200 OK"},
		},
		{
			name: "ng14 cancel", caller: "ng14-cancel-ua-a.json", callee: "ng14-cancel-ua-b.json", refuse: func(Msg) string { return "" },
			callerResults: []string{"SIP/2.0 200 OK", "SIP/2.0 487 Request Terminated", "SIP/2.0 487 Request Terminated", "SIP/2.0 200 OK"},
			calleeResults: []string{"canceled", "canceled"},
			offers:        []string{"a=sendonly", "a=sendonly"},
		},
		{
			name: "m06 long", caller: "m06-long-ua-a.json", refuse: func(Msg) string { return "" },
			callerResults: []string{"SIP/2.0 200 OK", "SIP/2.0 200 OK"},
		},
		{
			name: "m09", caller: "m09-ua-a.json", refuse: outside488,
			callerResults: []string{"SIP/2.0 200 OK", "SIP/2.0 200 OK", "SIP/2.0 200 OK", "SIP/2.0 488 Not Acceptable Here", "SIP/2.0 488 Not Acceptable Here", "SIP/2.0 200 OK"},
			offers:        []string{"a=sendonly", "a=sendrecv", "RTP/AVP 8\r\na=rtpmap:8 PCMA/8000\r\n", "m=video 4002 RTP/AVP 96\r\n"},
			answered:      2,
		},
		{
			name: "m06 hold", caller: "m06-hold-ua-a.json", refuse: func(Msg) string { return "" },
			callerResults: []string{"SIP/2.0 200 OK", "SIP/2.0 200 OK", "SIP/2.0 200 OK", "SIP/2.0 200 OK"},
			offers:        []string{"a=sendonly", "a=sendrecv"},
			answered:      2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			triggers := t.TempDir()
			c := startCall(t, readTestdata(t, triggers, tc.caller), readTestdata(t, triggers, tc.callee), tc.refuse)
			if errA, errB := c.wait(t); errA != nil || errB != nil {
				t.Fatalf("run = %v at the caller, %v at the callee; want nil", errA, errB)
			}
			for _, ua := range []struct {
				out  string
				want []string
			}{{c.outA, tc.callerResults}, {c.outB, tc.calleeResults}} {
				var got []string
				for _, s := range steps(t, ua.out) {
					got = append(got, s.Result)
				}
				if !slices.Equal(got, ua.want) {
					t.Errorf("results in %s %q, want %q", ua.out, got, ua.want)
				}
			}
			for _, s := range steps(t, c.outA)[1 : 1+len(tc.offers)] {
				if d := s.End.Sub(s.Start); d < tc.late {
					t.Errorf("step %s refused after %v, want at least %v", s.ID, d, tc.late)
				}
			}

			// Each INVITE offers the first one's address and port, with the
			// next version; copies are left out.
			var first sipmsg.SDP
			var offers []string
			for _, m := range c.proxy.seen() {
				n, _ := strconv.Atoi(cseqNum(m))
				if !strings.HasPrefix(m.Start, "INVITE ") || n != len(offers)+1 {
					continue
				}
				s, _ := sipmsg.ParseSDP([]byte(m.Body))
				if n == 1 {
					first = s
				}
				if s.Audio == nil || first.Audio == nil || s.ConnAddr != first.ConnAddr || s.Audio.Port != first.Audio.Port || s.Version != uint64(n) {
					t.Fatalf("INVITE %d offers\n%s\nwant version %d at the first offer's address and port", n, m.Body, n)
				}
				offers = append(offers, m.Body)
			}
			if len(offers) != len(tc.offers)+1 {
				t.Fatalf("%d re-INVITEs, want %d", len(offers)-1, len(tc.offers))
			}
			for i, want := range tc.offers {
				if !strings.Contains(offers[i+1], want) {
					t.Errorf("re-INVITE %d offers\n%s\nwant %q in it", i+1, offers[i+1], want)
				}
			}
			// The callee gets only the re-INVITEs it answers.
			reached := map[string]bool{}
			for _, l := range fileLines(t, filepath.Join(c.outB, "sip.log")) {
				if _, m, ok := strings.Cut(l, " recv INVITE "); ok && !strings.HasSuffix(m, "(1 INVITE)") {
					reached[m[strings.LastIndex(m, "("):]] = true
				}
			}
			if want := len(tc.calleeResults) + tc.answered; len(reached) != want {
				t.Errorf("re-INVITEs at the callee %v, want %d", reached, want)
			}
			for _, m := range c.proxy.seen() {
				if m.Get("session-expires") != "" || m.Get("min-se") != "" || strings.Contains(m.Get("supported")+m.Get("require"), "timer") {
					t.Errorf("%s asks for a session timer", m.Summary())
				}
			}
		})
	}
}

// TestM09Scripts creates the triggers of M09's scripts one by one, as the
// driver does: ua-b accepts the change to PCMA and only then starts to
// refuse.
func TestM09Scripts(t *testing.T) {
	ok := "SIP/2.0 200 OK"
	for _, tc := range []struct {
		variant, callee              string
		triggers                     []string // refuse is ua-b's
		callerResults, calleeResults []string
		offers                       []string // the payload type of each re-INVITE
	}{
		{"change", "", []string{"reinvite-1", "reinvite-2", "bye"}, []string{ok, ok, ok, ok}, nil, []string{"8", "0"}},
		{"refused", "m09-refused-ua-b.json", []string{"reinvite-1", "refuse", "reinvite-2", "reinvite-3", "reinvite-4", "bye"},
			[]string{ok, ok, "SIP/2.0 488 Not Acceptable Here", "SIP/2.0 491 Request Pending", "SIP/2.0 487 Request Terminated", ok},
			[]string{"SIP/2.0 488 Not Acceptable Here", "SIP/2.0 491 Request Pending", "canceled"}, []string{"8", "0", "0", "0"}},
		{"restart", "m09-restart-ua-b.json", []string{"reinvite-1", "refuse", "reinvite-2", "bye"},
			[]string{ok, ok, "SIP/2.0 488 Not Acceptable Here", ok}, []string{"SIP/2.0 488 Not Acceptable Here"}, []string{"8", "0"}},
	} {
		t.Run(tc.variant, func(t *testing.T) {
			dir := t.TempDir()
			caller, callee := readTestdata(t, dir, "m09-"+tc.variant+"-ua-a.json"), readTestdata(t, dir, tc.callee)
			for _, tr := range tc.triggers {
				if err := os.Remove(filepath.Join(dir, "m09-"+tc.variant+"-"+tr)); err != nil {
					t.Fatal(err)
				}
			}
			c := startCall(t, caller, callee, func(Msg) string { return "" })
			done := 1 // the call step
			for _, tr := range tc.triggers {
				waitFor(t, "the step before "+tr, func() bool { return len(steps(t, c.outA)) == done })
				if tr != "refuse" {
					done++
				}
				if err := os.WriteFile(filepath.Join(dir, "m09-"+tc.variant+"-"+tr), nil, 0o644); err != nil {
					t.Fatal(err)
				}
				if tr == "refuse" {
					time.Sleep(3 * fileWait) //nolint:forbidigo // no record shows that ua-b's step has begun
				}
			}
			if errA, errB := c.wait(t); errA != nil || errB != nil {
				t.Fatalf("run = %v at the caller, %v at the callee; want nil", errA, errB)
			}
			for _, ua := range []struct {
				out  string
				want []string
			}{{c.outA, tc.callerResults}, {c.outB, tc.calleeResults}} {
				var got []string
				for _, s := range steps(t, ua.out) {
					got = append(got, s.Result)
				}
				if !slices.Equal(got, ua.want) {
					t.Errorf("results in %s %q, want %q", ua.out, got, ua.want)
				}
			}
			var offers []string
			for _, m := range c.proxy.seen() {
				if n, _ := strconv.Atoi(cseqNum(m)); strings.HasPrefix(m.Start, "INVITE ") && n == len(offers)+2 {
					_, pt, _ := strings.Cut(m.Body, " RTP/AVP ")
					pt, _, _ = strings.Cut(pt, "\r\n")
					offers = append(offers, pt)
				}
			}
			if !slices.Equal(offers, tc.offers) {
				t.Errorf("the re-INVITEs offer %q, want %q", offers, tc.offers)
			}
		})
	}
}

// NG15's race has the callee send a re-INVITE of its own once it refused
// the caller's first, and the caller answers it.
func TestNG15RaceScripts(t *testing.T) {
	triggers := t.TempDir()
	caller, callee := readTestdata(t, triggers, "ng15-late-ua-a.json"), readTestdata(t, triggers, "ng15-race-ua-b.json")
	second := caller[2].File
	if err := os.Remove(second); err != nil {
		t.Fatal(err)
	}
	c := startCall(t, caller, callee, func(Msg) string { return "" })
	// As in the lab, the caller's second re-INVITE does not cross the callee's.
	waitFor(t, "the callee's re-INVITE", func() bool { return len(steps(t, c.outB)) == 2 })
	if err := os.WriteFile(second, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if errA, errB := c.wait(t); errA != nil || errB != nil {
		t.Fatalf("run = %v at the caller, %v at the callee; want nil", errA, errB)
	}
	for out, want := range map[string][]string{
		c.outA: {"SIP/2.0 200 OK", "SIP/2.0 488 Not Acceptable Here", "SIP/2.0 491 Request Pending", "SIP/2.0 200 OK"},
		c.outB: {"SIP/2.0 488 Not Acceptable Here", "SIP/2.0 200 OK", "SIP/2.0 491 Request Pending"},
	} {
		var got []string
		for _, s := range steps(t, out) {
			got = append(got, s.Result)
		}
		if !slices.Equal(got, want) {
			t.Errorf("results in %s %q, want %q", out, got, want)
		}
	}
}

// TestM05Scripts runs the scripts in testdata of each call of the case
// M05 across the fake proxy, with every trigger file there from the
// start. A caller whose script has no bye step is stopped after its
// invite step.
func TestM05Scripts(t *testing.T) {
	ok := "SIP/2.0 200 OK"
	for _, tc := range []struct {
		call                         string
		callerResults, calleeResults []string
		offers                       []string // in the SDP of each re-INVITE
	}{
		{"c1", []string{ok, ok, ok, ok}, nil, []string{"a=sendonly", "a=sendrecv"}},
		{"c2", []string{ok, ok}, []string{ok}, nil},
		{"c3", []string{ok}, nil, nil},
		{"c4", []string{ok}, nil, nil},
		{"c5", []string{ok, ok}, nil, nil},
		{"n1", []string{ok}, nil, nil},
	} {
		t.Run(tc.call, func(t *testing.T) {
			triggers, callee := t.TempDir(), ""
			if tc.calleeResults != nil {
				callee = "m05-" + tc.call + "-ua-b.json"
			}
			c := startCall(t, readTestdata(t, triggers, "m05-"+tc.call+"-ua-a.json"), readTestdata(t, triggers, callee), func(Msg) string { return "" })
			if len(tc.callerResults) == 1 {
				waitFor(t, "the invite step's record", func() bool {
					b, err := os.ReadFile(filepath.Join(c.outA, "steps.jsonl"))
					return err == nil && len(b) > 0
				})
				c.stopCaller()
			}
			if errA, errB := c.wait(t); errA != nil || errB != nil {
				t.Fatalf("run = %v at the caller, %v at the callee; want nil", errA, errB)
			}
			for _, ua := range []struct {
				out  string
				want []string
			}{{c.outA, tc.callerResults}, {c.outB, tc.calleeResults}} {
				var got []string
				for _, s := range steps(t, ua.out) {
					got = append(got, s.Result)
				}
				if !slices.Equal(got, ua.want) {
					t.Errorf("results in %s %q, want %q", ua.out, got, ua.want)
				}
			}
			var offers []string
			for _, m := range c.proxy.seen() {
				if n, _ := strconv.Atoi(cseqNum(m)); strings.HasPrefix(m.Start, "INVITE ") && n == len(offers)+2 {
					offers = append(offers, m.Body)
				}
			}
			if len(offers) != len(tc.offers) {
				t.Fatalf("%d re-INVITEs, want %d", len(offers), len(tc.offers))
			}
			for i, want := range tc.offers {
				if !strings.Contains(offers[i], want) {
					t.Errorf("re-INVITE %d offers\n%s\nwant %q in it", i+1, offers[i], want)
				}
			}
		})
	}
}

// TestM08Scripts runs the scripts in testdata of each call of the case
// M08 that ends before its answer across the fake proxy. The proxy gives
// the 408 that Kamailio gives when the callee stays silent.
func TestM08Scripts(t *testing.T) {
	for _, tc := range []struct{ call, callee, callerResult, calleeResult string }{
		{"ringing", "ring", "SIP/2.0 487 Request Terminated", "canceled"},
		{"early", "ring", "SIP/2.0 487 Request Terminated", "canceled"},
		{"busy", "busy", "SIP/2.0 486 Busy Here", "SIP/2.0 486 Busy Here"},
		{"timeout", "timeout", "SIP/2.0 408 Request Timeout", "silent"},
	} {
		t.Run(tc.call, func(t *testing.T) {
			caller := readTestdata(t, t.TempDir(), "m08-"+tc.call+"-ua-a.json")
			callee := readTestdata(t, t.TempDir(), "m08-"+tc.callee+"-ua-b.json")
			refuse := func(Msg) string { return "" }
			if tc.call == "timeout" {
				// Past tm's 30 s; the test need not wait for it.
				if callee[0].Delay <= 30*time.Second {
					t.Errorf("silent for %v, want more than 30 s", callee[0].Delay)
				}
				callee[0].Delay = 100 * time.Millisecond
				refuse = func(m Msg) string {
					if strings.HasPrefix(m.Start, "INVITE ") {
						return "408 Request Timeout"
					}
					return ""
				}
			}
			c := startCall(t, caller, callee, refuse)
			errA, errB := c.wait(t)
			a, b := steps(t, c.outA), steps(t, c.outB)
			if errA != nil || errB != nil || len(a) != 1 || len(b) != 1 || a[0].Result != tc.callerResult || b[0].Result != tc.calleeResult {
				t.Errorf("run = %v at the caller, %v at the callee, steps %+v and %+v; want %q and %q", errA, errB, a, b, tc.callerResult, tc.calleeResult)
			}
		})
	}
}

// The gate holds the rollbacks of calls with the prefix ng15h- only.
func TestNG15CallIDs(t *testing.T) {
	for script, held := range map[string]bool{"late": true, "past-drain": true, "killed": false} {
		if id := readTestdata(t, t.TempDir(), "ng15-"+script+"-ua-a.json")[0].CallID; strings.HasPrefix(id, "ng15h-") != held {
			t.Errorf("ng15-%s: Call-ID %q, want prefix ng15h- %v", script, id, held)
		}
	}
}

// TestM14Scripts runs the scripts in testdata of each variant of the case
// M14 across the fake proxy, with every trigger file there from the start.
func TestM14Scripts(t *testing.T) {
	const ok, terminated = "SIP/2.0 200 OK", "SIP/2.0 487 Request Terminated"
	for _, tc := range []struct {
		variant, callee              string
		callerResults, calleeResults []string
		order                        []string // of the first 200 to an INVITE and the first CANCEL at the proxy
	}{
		{"retransmit", "m14-answer", []string{ok, ok}, []string{ok}, []string{ok}},
		{"cancel-in-offer", "m08-ring", []string{terminated}, []string{"canceled"}, []string{"CANCEL"}},
		{"crossing-cancel-first", "m14-cross", []string{ok, ok}, []string{ok}, []string{"CANCEL", ok}},
		{"crossing-200-first", "m14-answer", []string{ok, ok}, []string{ok}, []string{ok, "CANCEL"}},
		{"reinvite-cancel", "m14-reinvite-cancel", []string{ok, terminated, ok}, []string{"canceled"}, []string{ok, "CANCEL"}},
	} {
		t.Run(tc.variant, func(t *testing.T) {
			triggers := t.TempDir()
			caller := readTestdata(t, triggers, "m14-"+tc.variant+"-ua-a.json")
			// The gate holds the offers of these Call-IDs only.
			held := tc.variant == "retransmit" || tc.variant == "cancel-in-offer"
			if got := strings.HasPrefix(caller[0].CallID, "m14h-"); got != held {
				t.Errorf("Call-ID %q, want prefix m14h- %v", caller[0].CallID, held)
			}
			c := startCall(t, caller, readTestdata(t, triggers, tc.callee+"-ua-b.json"), func(Msg) string { return "" })
			if errA, errB := c.wait(t); errA != nil || errB != nil {
				t.Fatalf("run = %v at the caller, %v at the callee; want nil", errA, errB)
			}
			for _, ua := range []struct {
				out  string
				want []string
			}{{c.outA, tc.callerResults}, {c.outB, tc.calleeResults}} {
				var got []string
				for _, s := range steps(t, ua.out) {
					got = append(got, s.Result)
				}
				if !slices.Equal(got, ua.want) {
					t.Errorf("results in %s %q, want %q", ua.out, got, ua.want)
				}
			}
			var order []string
			for _, m := range c.proxy.seen() {
				s := m.Start
				if strings.HasPrefix(s, "CANCEL ") {
					s = "CANCEL"
				}
				if (s == "CANCEL" || s == ok && cseqMethod(m) == "INVITE") && !slices.Contains(order, s) {
					order = append(order, s)
				}
			}
			if !slices.Equal(order, tc.order) {
				t.Errorf("the proxy got %q, want %q", order, tc.order)
			}
		})
	}
}

// TestNG11EarlyScripts runs the scripts of NG11's early variant across the
// fake proxy: ua-b rings until ua-a is stopped and cancels its INVITE.
func TestNG11EarlyScripts(t *testing.T) {
	triggers := t.TempDir()
	callee := readTestdata(t, triggers, "ng11-early-ua-b.json")
	if err := os.Remove(callee[0].File); err != nil {
		t.Fatal(err)
	}
	c := startCall(t, readTestdata(t, triggers, "ng11-early-ua-a.json"), callee, func(Msg) string { return "" })
	received := func(m string) func() bool {
		return func() bool {
			b, err := os.ReadFile(filepath.Join(c.outA, "sip.log"))
			return err == nil && strings.Contains(string(b), " recv "+m)
		}
	}
	waitFor(t, "ua-b's 180", received("SIP/2.0 180 Ringing"))
	c.stopCaller()
	if errA, errB := c.wait(t); errA == nil || errB == nil {
		t.Errorf("run = %v at the caller, %v at the callee; want both to miss their step", errA, errB)
	}
	if !received("SIP/2.0 487 Request Terminated")() {
		t.Error("ua-a got no 487 for its CANCEL")
	}
}
