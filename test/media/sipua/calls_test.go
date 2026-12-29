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
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/playfile"
)

func TestReadCalls(t *testing.T) {
	const invite = `[{"id": "call", "action": "invite", "to": "sip:b@x"}]`
	if got, err := ReadCalls(strings.NewReader(`{"held-1": ` + invite + `, "new": ` + invite + `}`)); err != nil || len(got) != 2 || got["new"][0].To != "sip:b@x" {
		t.Errorf("ReadCalls = %+v, %v; want held-1 and new", got, err)
	}
	if got, err := ReadCalls(strings.NewReader(`{}`)); err != nil || len(got) != 0 {
		t.Errorf("ReadCalls({}) = %+v, %v; want no call", got, err)
	}
	for _, s := range []string{
		`[]`,
		`{"a": []}`,
		`{"a": [{"id": "x", "action": "none"}]}`,
		`{"a": [{"id": "end", "action": "bye"}]}`,
		`{"a": [{"id": "call", "action": "invite", "to": "sip:b@x", "callid": "1"}]}`,
		`{"../a": ` + invite + `}`,
		`{"a@b": ` + invite + `}`,
	} {
		if got, err := ReadCalls(strings.NewReader(s)); err == nil {
			t.Errorf("ReadCalls(%s) = %+v, want an error", s, got)
		}
	}
}

// Two UAs have three calls at a time on one SIP socket each: one that the
// caller ends, one that the proxy refuses and one that runs until the
// callee is stopped.
func TestCalls(t *testing.T) {
	sipA, sipB := listen(t), listen(t)
	uas := map[string]*net.UDPAddr{"ua-a": sipA.LocalAddr().(*net.UDPAddr), "ua-b": sipB.LocalAddr().(*net.UDPAddr)}
	proxy := newFakeProxy(t, uas, func(m Msg) string {
		if strings.HasPrefix(m.Get("call-id"), "refused@") && strings.HasPrefix(m.Start, "INVITE ") {
			return "503 Media Relay Timeout"
		}
		return ""
	})
	call := Step{ID: "call", Action: "invite", To: "sip:ua-b@127.0.0.1"}
	outA, outB := t.TempDir(), t.TempDir()
	ua := func(user string, freq float64, scripts map[string][]Step) Calls {
		return Calls{Call{User: user, Proxy: proxy.addr().AddrPort(), Play: playfile.Spec{UA: user, Freq: freq, Amplitude: 8192, Seconds: 60}}, scripts}
	}
	doneA, doneB := make(chan error, 1), make(chan error, 1)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go func() { doneB <- ua("ua-b", 1031, nil).run(ctx, sipB, outB) }()
	go func() {
		doneA <- ua("ua-a", 643, map[string][]Step{
			"held":    {call},
			"refused": {call},
			"short":   {call, {ID: "end", Action: "bye", Delay: 300 * time.Millisecond}},
		}).run(t.Context(), sipA, outA)
	}()
	waitFor(t, "the end of the short call", func() bool {
		_, err := os.Stat(filepath.Join(outB, "short", "exit-status"))
		return err == nil && lineCount(t, filepath.Join(outA, "short", "steps.jsonl")) == 2
	})
	waitFor(t, "media of the held call", func() bool { return lineCount(t, filepath.Join(outB, "held", "rtp-in.tsv")) > 1 })
	// A message of no call goes into the UA's own log.
	stray := UA{listen(t), &strings.Builder{}}
	if err := stray.Send(Msg{Start: "BYE sip:ua-b@127.0.0.1 SIP/2.0", Hdrs: [][2]string{{"call-id", "none"}, {"cseq", "7 BYE"}}}, uas["ua-b"]); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the stray message in sip.log", func() bool { return lineCount(t, filepath.Join(outB, "sip.log")) == 1 })
	stop()
	if err := <-doneB; err != nil {
		t.Errorf("run = %v at the callee, want nil", err)
	}
	if err := <-doneA; err == nil || err.Error() != "call refused: 0 of 1 steps met" {
		t.Errorf("run = %v at the caller, want only the refused call's step not met", err)
	}
	if s := steps(t, filepath.Join(outA, "refused")); len(s) != 1 || s[0].Result != "SIP/2.0 503 Media Relay Timeout" || !strings.HasPrefix(s[0].CallID, "refused@") {
		t.Errorf("steps of the refused call %+v, want one 503 of Call-ID refused@", s)
	}
	if s := steps(t, outA); len(s) != 4 {
		t.Errorf("steps of all calls %+v, want 4", s)
	}
	if _, err := os.Stat(filepath.Join(outB, "refused")); !os.IsNotExist(err) {
		t.Errorf("the callee has files of the refused call: %v", err)
	}
	// Each call has the exit status that a UA of its own would have.
	for dir, want := range map[string]string{outA + "/held": "0\n", outA + "/short": "0\n", outA + "/refused": "1\n", outB + "/held": "0\n", outB + "/short": "0\n"} {
		if b, err := os.ReadFile(filepath.Join(dir, "exit-status")); err != nil || string(b) != want {
			t.Errorf("%s/exit-status = %q, %v; want %q", dir, b, err, want)
		}
	}
	cut := errors.Join(errors.New("0 of 1 steps met"), fmt.Errorf("%w: rtp-in.tsv", ErrLog))
	if code := ExitCode(fmt.Errorf("call held: %w", cut)); code != 3 {
		t.Errorf("exit status %d of a call whose log lacks a line, want 3", code)
	}
	// Each call's first frame has the markers of the UA and the call.
	first := map[string]string{}
	for _, f := range []string{outA + "/held", outA + "/short", outB + "/held", outB + "/short"} {
		b, err := os.ReadFile(filepath.Join(f, "rtp-out.tsv"))
		if err != nil {
			t.Fatal(err)
		}
		line, _, _ := strings.Cut(string(b), "\n")
		sum := line[strings.LastIndex(line, "\t")+1:]
		if other := first[sum]; other != "" {
			t.Errorf("%s and %s sent the same first frame", other, f)
		}
		first[sum] = f
	}
}
